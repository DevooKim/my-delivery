package track

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DevooKim/my-delivery/internal/store"
)

func at(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, store.KST)
	if err != nil {
		panic(err)
	}
	return t
}

func delivery(carrier, mailed string) *store.Delivery {
	return &store.Delivery{Carrier: carrier, Steps: [5]*store.Step{{At: at(mailed), Place: "29CM 메일"}}}
}

func TestApply(t *testing.T) {
	d := delivery("kr.cjlogistics", "2026-12-29 14:20")
	events := []Event{
		// 같은 송장번호를 예전에 쓴 다른 사람의 배송
		{Code: "AT_PICKUP", At: at("2021-06-02 21:00"), Place: "문래"},
		{Code: "DELIVERED", At: at("2021-06-04 19:34"), Place: "고객"},
		{Code: "AT_PICKUP", At: at("2026-12-29 17:40"), Place: "성남분당"},
		{Code: "IN_TRANSIT", At: at("2026-12-29 21:10"), Place: "성남분당"},
		{Code: "IN_TRANSIT", At: at("2026-12-30 01:12"), Place: "곤지암Hub"},
	}
	Apply(d, events)
	if d.Stage != store.InTransit || d.Steps[1].Place != "성남분당" || d.Steps[2].Place != "곤지암Hub" || d.Due != "2026-12-30" {
		t.Fatalf("이동 중: %+v %+v", d, d.Steps[2])
	}

	events = append(events, Event{Code: "OUT_FOR_DELIVERY", At: at("2026-12-30 10:24"), Place: "서울마포", Text: "고객님의 상품을 배송할 예정입니다.(13∼15시)(배송담당:홍길동 010-0000-0000)"})
	Apply(d, events)
	if d.Stage != store.OutForDelivery || d.Slot != "13~15시" || d.Due != "" {
		t.Fatalf("배달 출발: %+v", d)
	}

	events = append(events, Event{Code: "ATTEMPT_FAIL", At: at("2026-12-30 14:00"), Text: "고객부재"})
	Apply(d, events)
	if d.Alert != "배달하지 못했어요" || d.Note != "고객부재" || !d.Steps[3].At.Equal(at("2026-12-30 10:24")) {
		t.Fatalf("배달 실패: %+v %+v", d, d.Steps[3])
	}

	events = append(events,
		Event{Code: "OUT_FOR_DELIVERY", At: at("2026-12-31 09:30"), Place: "서울마포", Text: "배송출발"},
		Event{Code: "DELIVERED", At: at("2026-12-31 15:08"), Place: "고객", Text: "문 앞 - 물품을 받으셨습니다."})
	Apply(d, events)
	if d.Stage != store.Delivered || d.Alert != "" || d.Steps[4].Place != "문 앞" || !d.Steps[3].At.Equal(at("2026-12-31 09:30")) {
		t.Fatalf("배달 완료: %+v %+v", d, d.Steps[4])
	}

	Apply(d, nil) // 택배사가 오래된 기록을 지운 뒤
	if d.Stage != store.Delivered || d.Steps[4] == nil {
		t.Fatalf("받은 기록이 사라졌다: %+v", d)
	}
}

func TestDueSkipsSunday(t *testing.T) {
	for carrier, want := range map[string]string{"kr.cjlogistics": "2027-01-03", "kr.logen": "2027-01-04"} {
		d := delivery(carrier, "2027-01-02 12:00") // 토요일
		Apply(d, []Event{{Code: "IN_TRANSIT", Name: "집하완료", At: at("2027-01-02 18:00")}})
		if d.Stage != store.PickedUp || d.Due != want {
			t.Errorf("%s: 단계 %d, 예정일 %s, 기대 %s", carrier, d.Stage, d.Due, want)
		}
	}
}

// 실제 조회 결과의 짜임새. 한진은 집화를 접수로, 운송장 출력은 다른 이름으로 준다.
func TestHanjinPickup(t *testing.T) {
	d := delivery("kr.hanjin", "2026-12-29 14:00")
	events := []Event{{Code: "UNKNOWN", Name: "", Text: "배송 진행상황"}, {Code: "INFORMATION_RECEIVED", Name: "운송장등록", At: at("2026-12-29 14:10")}}
	Apply(d, events)
	if d.Stage != store.Registered {
		t.Fatalf("아직 가져가지 않았다: %+v", d)
	}
	Apply(d, append(events, Event{Code: "INFORMATION_RECEIVED", Name: "접수", Place: "고척(집)", At: at("2026-12-29 15:26")}))
	if d.Stage != store.PickedUp || d.Steps[1].Place != "고척(집)" || d.Due != "2026-12-30" {
		t.Errorf("집화: %+v", d)
	}
}

func TestOverseasHasNoDue(t *testing.T) {
	d := delivery("cn.cainiao.global", "2026-12-22 10:00")
	Apply(d, []Event{{Code: "IN_TRANSIT", Text: "Leaving from departure country/region", At: at("2026-12-21 16:07")}})
	if d.Stage != store.InTransit || d.Due != "" {
		t.Errorf("국제배송: %+v", d)
	}
}

func TestCainiaoCodesTheTrackerDoesNotKnow(t *testing.T) {
	d := delivery("cn.cainiao.global", "2026-12-31 22:00")
	var events []Event
	for _, c := range []struct {
		name string
		want int
	}{{"GWMS_ACCEPT", store.Registered}, {"PU_PICKUP_SUCCESS", store.PickedUp}, {"SC_INBOUND_SUCCESS", store.InTransit}} {
		events = append(events, Event{Code: "UNKNOWN", Name: c.name, At: at("2026-12-31 18:33")})
		if Apply(d, events); d.Stage != c.want {
			t.Errorf("%s: 단계 %d, 기대 %d", c.name, d.Stage, c.want)
		}
	}
}

func TestSlot(t *testing.T) {
	for text, want := range map[string]string{
		"배송할 예정입니다.(20~22시)":    "20~22시",
		"배송출발 (15시~17시)":        "15~17시",
		"배송예정 14:00 - 16:00":    "14~16시",
		"오늘 15~23시 도착 예정":       "15~23시",
		"담당 010-1234-5678":      "",
		"배송출발 2026-12-31 13:13": "",
	} {
		if got := Slot(text); got != want {
			t.Errorf("%q: %q, 기대 %q", text, got, want)
		}
	}
}

func TestEvents(t *testing.T) {
	reply := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Variables map[string]string }
		json.NewDecoder(r.Body).Decode(&in)
		if in.Variables["carrier"] != "kr.cjlogistics" || in.Variables["number"] != "500000000001" || r.Header.Get("Authorization") != "TRACKQL-API-KEY id:secret" {
			t.Errorf("요청: %v %v", in.Variables, r.Header)
		}
		w.Write([]byte(reply))
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL, Key: "id:secret"}

	reply = `{"data":{"track":{"events":{"edges":[{"node":{"time":"2026-12-29T17:40:00.000+09:00","description":" 인수 ","status":{"code":"AT_PICKUP","name":null},"location":{"name":"성남분당"}}},{"node":{"time":null,"description":null,"status":{"code":"UNKNOWN","name":"-"},"location":null}}]}}}}`
	events, err := c.Events(context.Background(), "kr.cjlogistics", "500000000001")
	if err != nil || len(events) != 2 || !events[0].At.Equal(at("2026-12-29 17:40")) || events[0].Place != "성남분당" || events[0].Text != "인수" {
		t.Fatalf("%+v %v", events, err)
	}
	for _, reply = range []string{`{"errors":[{"message":"Internal error","extensions":{"code":"INTERNAL"}}],"data":{"track":null}}`, `{"data":{"track":null}}`, `<html>502`} {
		if _, err := c.Events(context.Background(), "kr.cjlogistics", "500000000001"); err == nil {
			t.Errorf("오류를 놓쳤다: %s", reply)
		}
	}
}
