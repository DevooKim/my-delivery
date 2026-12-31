package app

import (
	"bufio"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DevooKim/my-delivery/internal/aliexpress"
	"github.com/DevooKim/my-delivery/internal/browser"
	"github.com/DevooKim/my-delivery/internal/coupang"
	"github.com/DevooKim/my-delivery/internal/mail"
	"github.com/DevooKim/my-delivery/internal/push"
	"github.com/DevooKim/my-delivery/internal/store"
	"github.com/DevooKim/my-delivery/internal/track"
	"github.com/DevooKim/my-delivery/web"
)

type world struct {
	*App
	file   string
	events []string // 조회 서버가 돌려줄 기록. 비어 있으면 없는 송장
	asked  int
	sent   atomic.Int32
	gone   bool
	device push.Subscription
}

func newWorld(t *testing.T) *world {
	w := &world{file: filepath.Join(t.TempDir(), "state.json")}
	tracker := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		w.asked++
		if len(w.events) == 0 {
			fmt.Fprint(rw, `{"errors":[{"message":"Internal error","extensions":{"code":"INTERNAL"}}],"data":{"track":null}}`)
			return
		}
		fmt.Fprintf(rw, `{"data":{"track":{"events":{"edges":[%s]}}}}`, strings.Join(w.events, ","))
	}))
	t.Cleanup(tracker.Close)
	pushes := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		if w.gone {
			rw.WriteHeader(http.StatusGone)
			return
		}
		w.sent.Add(1)
		rw.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(pushes.Close)

	st, err := store.Open(w.file)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := push.NewKey()
	phone, _ := ecdh.P256().GenerateKey(rand.Reader)
	b64 := base64.RawURLEncoding.EncodeToString
	w.device = push.Subscription{Endpoint: pushes.URL + "/me", P256dh: b64(phone.PublicKey().Bytes()), Auth: b64(make([]byte, 16))}
	w.App = &App{
		Store:  st,
		Track:  &track.Client{URL: tracker.URL},
		Push:   &push.Client{Key: key, Subject: "https://example.com", HTTP: pushes.Client()},
		Static: fstest.MapFS{"index.html": {Data: []byte("홈")}},
	}
	st.Update(func(s *store.State) { s.Devices = append(s.Devices, w.device) })
	return w
}

func (w *world) happen(code, place, text string) {
	w.events = append(w.events, fmt.Sprintf(`{"node":{"time":%q,"description":%q,"status":{"code":%q},"location":{"name":%q}}}`,
		time.Now().Add(time.Duration(len(w.events))*time.Second).Format(time.RFC3339), text, code, place))
}

func (w *world) get(number string) (d store.Delivery) {
	w.Store.View(func(s *store.State) {
		if found := s.Find(number); found != nil {
			d = *found
		}
	})
	return d
}

func parcel(number string, at time.Time) mail.Parcel {
	return mail.Parcel{Carrier: "kr.cjlogistics", Courier: "CJ대한통운", Number: number, Item: "세라믹 드리퍼 02", Shop: "29CM", Subject: "발송 안내", At: at}
}

func TestDeliveryIsToldOncePerChange(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	told := func(what string, want int32) {
		t.Helper()
		if got := w.sent.Swap(0); got != want {
			t.Errorf("%s: 알림 %d번, 기대 %d번", what, got, want)
		}
	}

	w.register(ctx, parcel("500000000001", time.Now()))
	told("새 메일, 아직 조회되지 않는 송장", 1)
	w.register(ctx, parcel("500000000001", time.Now()))
	told("같은 송장이 든 다른 메일", 0)
	w.refresh(ctx)
	told("조회 실패", 0)

	w.happen("AT_PICKUP", "성남분당", "")
	w.refresh(ctx)
	told("집화", 1)
	w.refresh(ctx)
	told("변화 없음", 0)
	w.happen("OUT_FOR_DELIVERY", "서울마포", "배송할 예정입니다.(13∼15시)")
	w.refresh(ctx)
	told("배달 출발", 1)
	w.happen("ATTEMPT_FAIL", "서울마포", "고객부재")
	w.refresh(ctx)
	told("배달 실패", 1)
	w.refresh(ctx)
	told("배달 실패 그대로", 0)
	w.happen("DELIVERED", "서울마포", "")
	w.refresh(ctx)
	told("배달 완료", 1)
	asked := w.asked
	w.refresh(ctx)
	if w.asked != asked {
		t.Error("받은 배송을 계속 조회한다")
	}

	again, err := store.Open(w.file) // 서버를 다시 켠 뒤
	if err != nil {
		t.Fatal(err)
	}
	again.View(func(s *store.State) {
		if d := s.Find("500000000001"); d == nil || d.Stage != store.Delivered || d.Steps[store.PickedUp].Place != "성남분당" || len(s.Devices) != 1 {
			t.Errorf("저장된 상태: %+v", s)
		}
	})
}

func TestCoupangFollowsPromise(t *testing.T) {
	day := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, store.KST) }
	for _, c := range []struct {
		by, now time.Time
		want    int
	}{
		{day(31, 7, 0), day(30, 23, 59), store.Registered},
		{day(31, 7, 0), day(31, 0, 0), store.OutForDelivery},
		{day(31, 7, 0), day(31, 7, 0), store.Delivered},
		{day(31, 23, 59), day(31, 23, 0), store.OutForDelivery}, // 시각 없이 날짜만 약속함
	} {
		d := &store.Delivery{By: c.by}
		if promised(d, c.now); d.Stage != c.want || !d.Guess || d.Due != "2026-12-31" || (d.Steps[store.Delivered] != nil) != (c.want == store.Delivered) {
			t.Errorf("약속 %v, 지금 %v: %+v, 기대 단계 %d", c.by, c.now, d, c.want)
		}
	}

	w := newWorld(t)
	p := parcel("1000000000001", time.Now())
	p.Carrier, p.By, p.Slot = "", time.Now().Add(time.Hour).In(store.KST), "20시 전"
	w.register(context.Background(), p)
	w.refresh(context.Background())
	if d := w.get(p.Number); d.Due != p.By.Format(time.DateOnly) || d.Slot != "20시 전" {
		t.Errorf("등록: %+v", d)
	}
	if w.asked != 0 || w.sent.Load() != 0 {
		t.Errorf("조회 %d번, 알림 %d번. 짐작한 단계로는 둘 다 하지 않는다", w.asked, w.sent.Load())
	}
}

func TestCoupangOrderPage(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	w := newWorld(t)
	var boxes []coupang.Box
	var problem error
	w.Coupang = func(_ context.Context, order string) ([]coupang.Box, error) {
		if order != "1000000000001" {
			t.Errorf("주문번호 %s", order)
		}
		return boxes, problem
	}
	stuck := func() bool { return strings.Contains(string(w.snapshot()), `"stuck":["쿠팡"]`) }
	endOfDay := time.Date(now.In(store.KST).Year(), now.In(store.KST).Month(), now.In(store.KST).Day(), 23, 59, 0, 0, store.KST)
	for _, number := range []string{"1000000000001", "1000000000001-2"} {
		p := parcel(number, now)
		p.Carrier, p.Courier, p.By, p.Slot = "", "쿠팡 로켓배송", endOfDay.AddDate(0, 0, 1), "7시 전"
		w.register(ctx, p)
	}

	problem = browser.ErrStuck
	w.refresh(ctx)
	if d := w.get("1000000000001"); !d.Guess || d.Stage != store.Registered || !stuck() {
		t.Errorf("로그인이 풀림: %+v %s", d, w.snapshot())
	}

	// 첫 묶음은 쿠팡이, 둘째 묶음은 CJ대한통운이 배달한다
	problem = nil
	boxes = []coupang.Box{
		{Invoice: "10000000000001", Courier: "로켓배송", Message: "내일(금) 새벽 7시 전 도착 보장", Promise: endOfDay.AddDate(0, 0, 1),
			Events: []track.Event{{Code: "IN_TRANSIT", Place: "송파1", At: now}}},
		{Invoice: "500000000001", Courier: "CJ 대한통운"},
	}
	w.happen("AT_PICKUP", "성남분당", "")
	w.refresh(ctx)
	if d := w.get("1000000000001"); d.Guess || d.Stage != store.InTransit || d.Slot != "7시 전" || d.Steps[2].Place != "송파1" || d.Due != endOfDay.AddDate(0, 0, 1).Format(time.DateOnly) {
		t.Errorf("로켓배송: %+v", d)
	}
	if d := w.get("1000000000001-2"); d.Number != "500000000001" || d.Carrier != "kr.cjlogistics" || d.Courier != "CJ대한통운" || d.Stage != store.PickedUp || d.Slot != "" {
		t.Errorf("일반 택배로 넘김: %+v", d)
	}
	if stuck() {
		t.Error("로그인했는데 안내가 남아 있다")
	}
	w.register(ctx, mail.Parcel{Number: "1000000000001-2", By: endOfDay, At: now})
	w.Store.View(func(s *store.State) {
		if len(s.Deliveries) != 2 {
			t.Errorf("같은 주문 메일로 다시 등록했다: %d건", len(s.Deliveries))
		}
	})
	if got := w.sent.Swap(0); got != 2 {
		t.Errorf("알림 %d번, 기대 2번", got)
	}

	// 다시 막히면 본 데서부터 약속으로 짐작한다
	boxes, problem = nil, browser.ErrStuck
	w.refresh(ctx)
	if d := w.get("1000000000001"); !d.Guess || d.Stage != store.InTransit || w.sent.Load() != 0 {
		t.Errorf("다시 막힘: %+v", d)
	}
}

func TestLateCoupangIsChecked(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	w := newWorld(t)
	problem := errors.New("화면이 열리지 않는다")
	w.Coupang = func(context.Context, string) ([]coupang.Box, error) {
		if problem != nil {
			return nil, problem
		}
		return []coupang.Box{{Courier: "로켓배송", Events: []track.Event{{Code: "OUT_FOR_DELIVERY", Place: "송파1", At: now}}}}, nil
	}
	for number, by := range map[string]time.Time{"1000000000001": now.Add(-time.Hour), "1000000000002": now.Add(-72 * time.Hour)} {
		p := parcel(number, by.Add(-20*time.Hour))
		p.Carrier, p.By = "", by
		w.register(ctx, p)
		if d := w.get(number); !d.Guess || d.Stage != store.Delivered {
			t.Errorf("약속한 때가 지남: %+v", d)
		}
	}
	problem = nil
	w.refresh(ctx)
	if d := w.get("1000000000001"); d.Guess || d.Stage != store.OutForDelivery || d.Steps[store.Delivered] != nil {
		t.Errorf("도착했다고 짐작했지만 아직 배달 중: %+v", d)
	}
	if d := w.get("1000000000002"); !d.Guess {
		t.Errorf("오래된 주문을 다시 열었다: %+v", d)
	}
}

func TestWaybillMailFillsWaitingOrder(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	w := newWorld(t)
	order := mail.Parcel{Courier: "AliExpress", Number: "1120000000000001", Item: "조명", Shop: "AliExpress", Subject: "배송업체 수거 완료", At: now.Add(-2 * time.Hour)}
	w.register(ctx, order)
	w.register(ctx, mail.Parcel{Carrier: "cn.cainiao.global", Courier: "알리 국제배송", Number: "990000000001", Order: order.Number, Item: "조명", Shop: "AliExpress", Subject: "도착국 도착", At: now})
	w.register(ctx, order)
	w.Store.View(func(s *store.State) {
		if len(s.Deliveries) != 1 {
			t.Fatalf("%d건으로 나뉘었다", len(s.Deliveries))
		}
		if d := s.Deliveries[0]; d.Number != "990000000001" || d.Order != order.Number || d.Carrier == "" || !d.Steps[0].At.Equal(order.At) {
			t.Errorf("%+v", d)
		}
	})
	if got := w.sent.Load(); got != 1 {
		t.Errorf("송장을 찾은 것만 알려야 하는데 %d번 알렸다", got)
	}
	// 같은 주문이 상자 둘로 나뉘어 오면 둘째는 따로 보여 준다
	w.register(ctx, mail.Parcel{Carrier: "cn.cainiao.global", Courier: "알리 국제배송", Number: "990000000002", Order: order.Number, Item: "조명", Shop: "AliExpress", Subject: "도착국 도착", At: now})
	if w.get("990000000002").Number == "" || w.get("990000000001").Number == "" {
		t.Error("둘째 상자가 첫 상자를 덮었다")
	}
}

// 알리는 메일마다 상품 이름을 다른 길이로 자르고, 이름을 못 읽은 메일도 있다. 메일이 어떤 순서로 와도 가장 온전한 이름이 남는다
func TestFullestItemNameWins(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	const long, short, none = "접이식 책상 조명, 침실용", "접이식 책상", "AliExpress 상품"
	order := func(item string) mail.Parcel {
		return mail.Parcel{Courier: "AliExpress", Number: "1120000000000001", Item: item, Shop: "AliExpress", At: now}
	}
	waybill := func(item string) mail.Parcel {
		return mail.Parcel{Carrier: "cn.cainiao.global", Courier: "알리 국제배송", Number: "990000000001", Order: "1120000000000001", Item: item, Shop: "AliExpress", At: now}
	}
	for _, c := range []struct {
		name  string
		mails []mail.Parcel
		want  string
	}{
		{"나중 메일이 짧음", []mail.Parcel{order(long), waybill(short)}, long},
		{"지난 메일을 거꾸로 읽음", []mail.Parcel{waybill(short), order(long)}, long},
		{"이름을 나중에 앎", []mail.Parcel{order(none), order(long)}, long},
		{"송장 메일에서 이름을 앎", []mail.Parcel{order(none), waybill(short)}, short},
		{"송장 메일에 이름이 없음", []mail.Parcel{order(long), waybill(none)}, long},
		{"주문 전체의 이름은 상자의 이름이 아님", []mail.Parcel{order(short + " 외 2개"), waybill(short)}, short},
		{"상자가 먼저 등록됨", []mail.Parcel{waybill(short), order(short + " 외 2개")}, short},
	} {
		w := newWorld(t)
		for _, p := range c.mails {
			w.register(ctx, p)
		}
		if d := w.get("1120000000000001"); d.Item != c.want {
			t.Errorf("%s: %q, 기대 %q", c.name, d.Item, c.want)
		}
	}
	w := newWorld(t)
	w.Store.Update(func(s *store.State) {
		s.Deliveries = append(s.Deliveries, &store.Delivery{Number: "990000000001", Carrier: "cn.cainiao.global", Item: "접이식", Shop: "직접 추가", Steps: [5]*store.Step{{At: now}}})
	})
	if w.register(ctx, waybill(long)); w.get("990000000001").Item != "접이식" {
		t.Error("사람이 지은 이름을 바꿨다")
	}
}

func TestOldMailIsQuiet(t *testing.T) {
	w := newWorld(t)
	w.register(context.Background(), parcel("500000000001", time.Now().Add(-48*time.Hour)))
	if w.sent.Load() != 0 || w.get("500000000001").Item == "" {
		t.Error("처음 연결할 때 읽은 지난 메일은 알리지 않고 등록만 해야 한다")
	}
	w.register(context.Background(), parcel("500000000002", time.Now().Add(-40*24*time.Hour)))
	w.refresh(context.Background())
	if w.get("500000000002").Item != "" || w.get("500000000001").Item == "" {
		t.Error("한 달 동안 소식이 없는 배송만 지워야 한다")
	}
}

func TestGoneDeviceIsForgotten(t *testing.T) {
	w := newWorld(t)
	w.gone = true
	w.notify(context.Background(), message{Title: "제목"})
	w.Store.View(func(s *store.State) {
		if len(s.Devices) != 0 {
			t.Error("사라진 기기가 남아 있다")
		}
	})
}

func TestNews(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, store.KST)
	at := func(place string) *store.Step { return &store.Step{At: now, Place: place} }
	for _, c := range []struct {
		d           store.Delivery
		title, body string
	}{
		{store.Delivery{Stage: 1, Steps: [5]*store.Step{1: at("성남분당")}, Due: "2026-12-31"}, "택배사가 상품을 가져갔어요", "드리퍼 · 내일 도착 예정"},
		{store.Delivery{Stage: 2, Steps: [5]*store.Step{2: at("옥천HUB")}, Due: "2026-12-29"}, "배송지로 이동 중이에요", "드리퍼 · 옥천HUB"},
		{store.Delivery{Stage: 3, Steps: [5]*store.Step{3: at("서울마포")}, Slot: "13~15시"}, "오늘 13~15시에 도착해요", "드리퍼 · 배달 출발"},
		{store.Delivery{Stage: 3, Steps: [5]*store.Step{3: at("송파1")}, Due: "2026-12-31", Slot: "7시 전"}, "내일 7시 전에 도착해요", "드리퍼 · 배달 출발"}, // 쿠팡 새벽배송
		{store.Delivery{Stage: 3, Steps: [5]*store.Step{3: {At: now.AddDate(0, 0, -1)}}, Slot: "13~15시"}, "배달을 시작했어요", "드리퍼"},
		{store.Delivery{Stage: 3, Steps: [5]*store.Step{3: at("서울마포")}, Alert: "배달하지 못했어요", Note: "고객부재"}, "배달하지 못했어요", "드리퍼 · 고객부재"},
		{store.Delivery{Depot: true, Steps: [5]*store.Step{at("배대지")}}, "배대지에 도착했어요", "드리퍼 · 한국 송장번호를 넣어 주세요"},
		{store.Delivery{Stage: 4, Steps: [5]*store.Step{4: at("서울마포")}}, "도착했어요", "드리퍼 · 12:00"},
		{store.Delivery{Stage: 4, Steps: [5]*store.Step{4: at("문 앞")}}, "문 앞에 도착했어요", "드리퍼 · 12:00"},
	} {
		c.d.Item = "드리퍼"
		if m := news(&c.d, now); m.Title != c.title || m.Body != c.body {
			t.Errorf("%q %q, 기대 %q %q", m.Title, m.Body, c.title, c.body)
		}
	}
}

func TestHTTP(t *testing.T) {
	w := newWorld(t)
	srv := httptest.NewServer(w.Handler())
	defer srv.Close()

	res, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	lines := bufio.NewScanner(res.Body)
	next := func() (got struct{ Deliveries []store.Delivery }) {
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				json.Unmarshal([]byte(data), &got)
				return got
			}
		}
		t.Fatal("연결이 끊겼다")
		return got
	}
	if got := next(); len(got.Deliveries) != 0 {
		t.Errorf("처음: %+v", got)
	}
	w.register(context.Background(), parcel("500000000001", time.Now()))
	if got := next(); len(got.Deliveries) != 1 || got.Deliveries[0].Number != "500000000001" {
		t.Errorf("등록 뒤: %+v", got)
	}

	post := func(site, body string) int {
		req, _ := http.NewRequest("POST", srv.URL+"/api/push", strings.NewReader(body))
		req.Header.Set("Sec-Fetch-Site", site)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	good := fmt.Sprintf(`{"endpoint":"https://push.example/2","expirationTime":null,"keys":{"p256dh":%q,"auth":%q}}`, w.device.P256dh, w.device.Auth)
	for _, c := range []struct {
		site, body string
		want       int
	}{
		{"same-origin", good, 204}, {"same-origin", good, 204}, // 앱을 열 때마다 다시 보낸다
		{"cross-site", good, 403},
		{"same-origin", `{"endpoint":"http://push.example/3"}`, 400}, {"same-origin", `엉뚱한 글`, 400},
	} {
		if got := post(c.site, c.body); got != c.want {
			t.Errorf("%s %.40s: %d, 기대 %d", c.site, c.body, got, c.want)
		}
	}
	w.Store.View(func(s *store.State) {
		if len(s.Devices) != 2 {
			t.Errorf("등록된 기기 %d대, 기대 2대", len(s.Devices))
		}
	})
}

func TestAddByHand(t *testing.T) {
	w := newWorld(t)
	srv := httptest.NewServer(w.Handler())
	defer srv.Close()
	call := func(method, path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		reply, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(reply)
	}
	add := func(body string, want int, contains string) {
		t.Helper()
		if code, reply := call("POST", "/api/deliveries", body); code != want || !strings.Contains(reply, contains) {
			t.Errorf("%s: %d %s, 기대 %d %s", body, code, reply, want, contains)
		}
	}

	// 아직 조회되지 않는 번호는 택배사를 골라야 등록된다
	add(`{"text":"내일 와요"}`, 422, "송장번호를 찾지 못했어요")
	add(`{"text":"5000 0000 0001"}`, 422, "택배사를 골라 주세요")
	add(`{"text":"5000 0000 0001","carrier":"없는 택배사"}`, 422, "모르는 택배사")
	add(`{"text":"5000 0000 0001","carrier":"kr.cjlogistics","item":" 양말 "}`, 200, `"500000000001"`)
	add(`{"text":"[한진택배] 송장번호 500000000001"}`, 422, "이미 있는")
	if d := w.get("500000000001"); d.Item != "양말" || d.Courier != "CJ대한통운" || d.Shop != "직접 추가" {
		t.Errorf("%+v", d)
	}

	// 조회되는 번호는 택배사를 몰라도 된다
	w.happen("AT_PICKUP", "성남분당", "")
	add(`{"text":"500000000003"}`, 200, "500000000003")
	if d := w.get("500000000003"); d.Stage != store.PickedUp || d.Item != "CJ대한통운 배송" {
		t.Errorf("%+v", d)
	}

	// 주문만 아는 배송에 송장번호를 채운다
	w.register(context.Background(), mail.Parcel{Courier: "29CM", Number: "ORD20261231-0000001", Item: "린넨 셔츠", Shop: "29CM", Subject: "주문 완료", At: time.Now()})
	if w.sent.Load() != 0 {
		t.Error("직접 넣은 것이나 주문만 아는 것을 알렸다")
	}
	w.refresh(context.Background())
	w.sent.Store(0) // 처음 넣은 양말은 그사이 집화됐다
	if d := w.get("ORD20261231-0000001"); d.Stage != store.Registered || d.Guess || d.Due != "" {
		t.Errorf("송장 대기: %+v", d)
	}
	add(`{"text":"한진택배 400000000005","order":"ORD20261231-0000001"}`, 200, "400000000005")
	if d := w.get("400000000005"); d.Item != "린넨 셔츠" || d.Order != "ORD20261231-0000001" || d.Carrier != "kr.hanjin" || d.Stage != store.PickedUp {
		t.Errorf("%+v", d)
	}
	add(`{"text":"한진택배 400000000006","order":"없는 주문"}`, 422, "주문을 찾지 못했어요")
	if w.sent.Load() != 0 {
		t.Error("송장번호를 채운 것을 알렸다")
	}

	if code, _ := call("DELETE", "/api/deliveries/500000000001", ""); code != 204 || w.get("500000000001").Number != "" {
		t.Errorf("지우기: %d", code)
	}
	w.Store.View(func(s *store.State) {
		if len(s.Deliveries) != 2 {
			t.Errorf("%d건 남음", len(s.Deliveries))
		}
	})
}

func TestOverseasNeedsKey(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	shipped := mail.Parcel{Carrier: track.Overseas, Courier: "Royal Mail", Number: "HW000000001GB", Item: "장난감", Shop: "Toy Shop", Subject: "on the way", At: time.Now()}
	w.register(ctx, shipped)
	if w.get(shipped.Number).Number != "" || strings.Contains(string(w.snapshot()), track.Overseas) {
		t.Error("조회할 수 없는 해외 택배를 올리거나 고르게 했다")
	}
	if _, problem := w.identify(ctx, "HW000000001GB", ""); !strings.Contains(problem, "아직 조회할 수 없어요") {
		t.Errorf("키가 없음: %q", problem)
	}

	status, reply := 403, `{"errors":[{"code":"quota_limit_reached","message":"No more quota left."}],"data":null}`
	w.Track.Ship24 = &track.Ship24{Key: "key", HTTP: &http.Client{Transport: roundTrip(func() (int, string) { return status, reply })}}
	if _, problem := w.identify(ctx, "HW000000001GB", ""); !strings.Contains(problem, "다음 달") {
		t.Errorf("건수를 다 씀: %q", problem)
	}
	status, reply = 400, `{"errors":[{"code":"validation_error","message":"invalid"}],"data":null}`
	if _, problem := w.identify(ctx, "HW000000001GB", ""); !strings.Contains(problem, "번호를 확인해 주세요") {
		t.Errorf("모르는 번호: %q", problem)
	}
	status, reply = 201, fmt.Sprintf(`{"data":{"trackings":[{"events":[{"occurrenceDatetime":%q,"location":"Midlands","statusMilestone":"in_transit"}]}]}}`, time.Now().UTC().Format(time.RFC3339))
	if p, problem := w.identify(ctx, "HW000000001GB", ""); problem != "" || p.Courier != "Royal Mail" {
		t.Errorf("%+v %q", p, problem)
	}
	if p, problem := w.identify(ctx, "5000 0000 0001", track.Overseas); problem != "" || p.Courier != "해외 택배" {
		t.Errorf("사람이 해외 택배를 고름: %+v %q", p, problem)
	}
	w.register(ctx, shipped)
	if d := w.get(shipped.Number); d.Stage != store.InTransit || d.Courier != "Royal Mail" || !strings.Contains(string(w.snapshot()), "해외 택배") {
		t.Errorf("%+v", d)
	}
}

// 해외 배송이 배대지에 닿으면 끝난 것이 아니라 한국 송장번호를 기다린다
func TestForwardedParcelContinuesInKorea(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	arrived := func() (int, string) {
		return 201, fmt.Sprintf(`{"data":{"trackings":[{"shipment":{"destinationCountryCode":"GB"},"events":[{"status":"Delivered","occurrenceDatetime":%q,"location":"Slough","statusMilestone":"delivered"}]}]}}`, now.UTC().Format(time.RFC3339))
	}
	moving := func() (int, string) { return 201, `{"data":{"trackings":[{"events":[]}]}}` }
	shipped := mail.Parcel{Carrier: track.Overseas, Courier: "Royal Mail", Number: "HW000000001GB", Item: "장난감", Shop: "Toy Shop", Subject: "on the way", At: now.Add(-20 * 24 * time.Hour)}
	korean := mail.Parcel{Carrier: "kr.epost", Courier: "우체국택배", Number: "6000000000000", Item: "지니집 상품", Shop: mail.Forwarder, Subject: "국내 배송 안내", At: now}
	start := func(reply func() (int, string)) *world {
		w := newWorld(t)
		w.Track.Ship24 = &track.Ship24{Key: "key", HTTP: &http.Client{Transport: roundTrip(reply)}}
		w.register(ctx, shipped)
		return w
	}
	continued := func(w *world, how string) {
		t.Helper()
		w.register(ctx, shipped) // 같은 메일을 다시 읽어도 늘지 않는다
		w.Store.View(func(s *store.State) {
			if len(s.Deliveries) != 1 {
				t.Fatalf("%s: %d건으로 나뉘었다", how, len(s.Deliveries))
			}
			if d := s.Deliveries[0]; d.Number != "6000000000000" || d.Order != shipped.Number || !d.Depot || d.Item != "장난감" || d.Shop != "Toy Shop" || d.Carrier != "kr.epost" {
				t.Errorf("%s: %+v", how, d)
			}
		})
	}
	byHand := func(w *world) *httptest.ResponseRecorder {
		rw := httptest.NewRecorder()
		w.Handler().ServeHTTP(rw, httptest.NewRequest("POST", "/api/deliveries", strings.NewReader(`{"text":"우체국택배 6000000000000","order":"HW000000001GB"}`)))
		return rw
	}

	reply := moving
	w := start(func() (int, string) { return reply() })
	w.sent.Store(0)
	reply = arrived
	w.refresh(ctx)
	w.refresh(ctx)
	if d := w.get(shipped.Number); d.Stage != store.Registered || d.Carrier != "" || !d.Depot || d.Steps[store.Delivered] != nil || w.sent.Load() != 1 {
		t.Errorf("배대지 도착: %+v, 알림 %d번", d, w.sent.Load())
	}
	if rw := byHand(w); rw.Code != 200 {
		t.Fatalf("한국 송장 넣기: %d %s", rw.Code, rw.Body)
	}
	continued(w, "사람이 넣음")

	w = start(arrived)
	w.register(ctx, korean)
	continued(w, "배대지 메일")

	w = start(moving)
	byHand(w)
	continued(w, "배대지에 닿았다는 기록이 없음")

	// 해외 배송이 둘이면 배대지 메일이 어느 것의 송장인지 알 수 없다
	w = start(arrived)
	other := shipped
	other.Number = "HW000000002GB"
	w.register(ctx, other)
	w.register(ctx, korean)
	if d := w.get(korean.Number); d.Depot || d.Shop != mail.Forwarder || w.get(other.Number).Carrier != "" {
		t.Errorf("엉뚱한 배송에 이었다: %+v", d)
	}
}

type roundTrip func() (int, string)

func (f roundTrip) RoundTrip(*http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	status, reply := f()
	w.WriteHeader(status)
	w.WriteString(reply)
	return w.Result(), nil
}

func TestBrokenStateIsNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	os.WriteFile(path, []byte(`{"deliveries": [`), 0o600)
	if _, err := store.Open(path); err == nil {
		t.Error("깨진 파일을 빈 상태로 여겼다")
	}
}

// 화면이 부르는 스크립트의 이름이 바뀌면 목업이 조용히 진짜 배송을 보여 주게 된다
func TestMockupNeverTouchesServer(t *testing.T) {
	w := newWorld(t)
	w.Static = web.Static
	rw := httptest.NewRecorder()
	w.Handler().ServeHTTP(rw, httptest.NewRequest("GET", "/mockup", nil))
	if !strings.Contains(rw.Body.String(), `<script src="/mockup.js"></script><script src="/app.js">`) {
		t.Errorf("%d: 가짜 서버가 app.js보다 먼저 들어가지 않았다", rw.Code)
	}
}

// 알리는 여러 주문을 한 상자에 담고도 메일에는 그중 하나만 적는다. 나머지는 로그인한 화면에서만 같은 송장번호로 나온다
func TestAliExpressOrdersInOneBox(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	w := newWorld(t)
	order := func(n, item string) mail.Parcel {
		return mail.Parcel{Courier: "AliExpress", Number: "112000000000000" + n, Item: item, Shop: "AliExpress", Subject: "발송 완료", At: now}
	}
	for _, p := range []mail.Parcel{order("1", "조명"), order("2", "책상 외 1개"), order("3", "의자"), order("4", "양말"),
		{Carrier: "cn.cainiao.global", Courier: "알리 국제배송", Number: "990000000001", Order: "1120000000000001", Item: "조명", Shop: "AliExpress", At: now}} {
		w.register(ctx, p)
	}
	w.sent.Store(0)

	asked, problem := 0, browser.ErrStuck
	orders := map[string]aliexpress.Order{}
	w.AliExpress = func(_ context.Context, ids []string) (map[string]aliexpress.Order, error) {
		if asked++; len(ids) != 4 {
			t.Errorf("물어본 주문 %v", ids)
		}
		return orders, problem
	}
	w.refresh(ctx)
	if !strings.Contains(string(w.snapshot()), `"stuck":["AliExpress"]`) || w.get("1120000000000002").Carrier != "" {
		t.Errorf("로그인이 풀림: %s", w.snapshot())
	}

	problem = errors.New("연결이 끊김")
	w.refresh(ctx)
	if !strings.Contains(string(w.snapshot()), `"stuck":["AliExpress"]`) {
		t.Error("읽지 못했는데 로그인 안내를 지웠다")
	}

	problem = nil
	orders = map[string]aliexpress.Order{
		"1120000000000001": {Waybill: "990000000001", Eta: "2027-01-06", Ride: "plane"},
		"1120000000000002": {Waybill: "990000000001", Eta: "2027-01-06", Ride: "plane"},
		"1120000000000003": {Waybill: "990000000001", Eta: "2027-01-06"},
		"1120000000000004": {Waybill: "990000000002", Eta: "2027-01-15"},
	}
	w.happen("IN_TRANSIT", "", "Outbound in sorting center")
	w.refresh(ctx)
	w.Store.View(func(s *store.State) {
		if len(s.Deliveries) != 2 {
			t.Fatalf("상자 %d개, 기대 2개", len(s.Deliveries))
		}
	})
	box := w.get("990000000001")
	if box.Item != "조명 외 3개" || strings.Join(box.Items, "|") != "조명|책상 외 1개|의자" || len(box.With) != 2 || box.Due != "2027-01-06" || box.Ride != "plane" || box.Stage != store.InTransit {
		t.Errorf("한 상자: %+v", box)
	}
	if d := w.get("1120000000000004"); d.Number != "990000000002" || d.Carrier != "cn.cainiao.global" || d.Item != "양말" || d.Due != "2027-01-15" || d.Items != nil {
		t.Errorf("따로 오는 주문: %+v", d)
	}
	if strings.Contains(string(w.snapshot()), `"stuck":["`) || w.sent.Load() != 2 {
		t.Errorf("로그인 안내가 남았거나, 알림 %d번(기대 2번)", w.sent.Load())
	}
	// 합쳐진 주문의 메일이 다시 와도 되살아나지 않는다
	w.register(ctx, order("3", "의자"))
	if d := w.get("1120000000000003"); d.Number != "990000000001" || d.Item != "조명 외 3개" {
		t.Errorf("%+v", d)
	}
	if w.refresh(ctx); asked != 3 {
		t.Errorf("알리 화면을 %d번 열었다. 잘 읽은 뒤에는 한 시간에 한 번만 연다", asked)
	}
}

func TestSameWaybillJoinsOrders(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	order := func(n, item string) mail.Parcel {
		return mail.Parcel{Courier: "AliExpress", Number: "112000000000000" + n, Item: item, Shop: "AliExpress", At: now}
	}
	waybill := func(n, item string) mail.Parcel {
		return mail.Parcel{Carrier: "cn.cainiao.global", Courier: "알리 국제배송", Number: "990000000001", Order: "112000000000000" + n, Item: item, Shop: "AliExpress", At: now}
	}
	joined := func(w *world, how string) {
		t.Helper()
		if d := w.get("1120000000000002"); d.Number != "990000000001" || d.Item != "조명 외 1개" || len(d.With) != 1 {
			t.Errorf("%s: %+v", how, d)
		}
		w.Store.View(func(s *store.State) {
			if len(s.Deliveries) != 1 {
				t.Errorf("%s: %d건", how, len(s.Deliveries))
			}
		})
	}
	w := newWorld(t)
	for _, p := range []mail.Parcel{order("1", "조명"), order("2", "책상"), waybill("1", "조명"), waybill("2", "책상"), waybill("2", "책상")} {
		w.register(ctx, p)
	}
	joined(w, "주문마다 송장 메일이 옴")

	w = newWorld(t)
	for _, p := range []mail.Parcel{order("1", "조명"), order("2", "책상"), waybill("1", "조명")} {
		w.register(ctx, p)
	}
	post := func(body string) *httptest.ResponseRecorder {
		rw := httptest.NewRecorder()
		w.Handler().ServeHTTP(rw, httptest.NewRequest("POST", "/api/deliveries", strings.NewReader(body)))
		return rw
	}
	if rw := post(`{"text":"990000000001","carrier":"cn.cainiao.global","order":"1120000000000002"}`); rw.Code != 200 || !strings.Contains(rw.Body.String(), "990000000001") {
		t.Fatalf("%d %s", rw.Code, rw.Body)
	}
	joined(w, "사람이 같은 번호를 넣음")
	if rw := post(`{"text":"990000000001","carrier":"cn.cainiao.global"}`); rw.Code != 422 {
		t.Errorf("주문 없이 같은 번호: %d %s", rw.Code, rw.Body)
	}
}

// 조회하는 몇 초 사이에 다른 주문이 합쳐져도 그 주문을 잃지 않는다
func TestJoinSurvivesLookup(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	w := newWorld(t)
	w.register(ctx, mail.Parcel{Carrier: "cn.cainiao.global", Courier: "알리 국제배송", Number: "990000000001", Order: "1120000000000001", Item: "조명", Shop: "AliExpress", At: now})
	w.register(ctx, mail.Parcel{Courier: "AliExpress", Number: "1120000000000002", Item: "책상", Shop: "AliExpress", At: now})
	slow := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		w.Store.Update(func(s *store.State) {
			if of := s.Find("1120000000000002"); of.Carrier == "" {
				join(s, s.Find("990000000001"), of)
			}
		})
		fmt.Fprintf(rw, `{"data":{"track":{"events":{"edges":[{"node":{"time":%q,"description":"","status":{"code":"IN_TRANSIT"},"location":null}}]}}}}`, now.Format(time.RFC3339))
	}))
	defer slow.Close()
	w.Track.URL = slow.URL
	w.refresh(ctx)
	if d := w.get("1120000000000002"); d.Number != "990000000001" || d.Item != "조명 외 1개" || d.Stage != store.InTransit {
		t.Errorf("%+v", d)
	}
}
