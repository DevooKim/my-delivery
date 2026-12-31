package coupang

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/DevooKim/my-delivery/internal/browser"
)

// fakeChrome은 Chrome의 원격 디버깅 서버를 흉내 낸다. 주문 화면은 answers를 차례로 돌려준다.
type fakeChrome struct {
	*httptest.Server
	answers        []string
	opened, closed []string
}

func newBrowser(t *testing.T) *fakeChrome {
	b := &fakeChrome{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /json/version", func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "localhost" {
			http.Error(w, "Host header is specified and is not an IP address or localhost.", 500)
			return
		}
		fmt.Fprint(w, `{"Browser":"Chrome","webSocketDebuggerUrl":"ws://localhost/devtools/browser/B"}`)
	})
	mux.Handle("/devtools/browser/B", websocket.Handler(func(ws *websocket.Conn) {
		for {
			var in struct {
				ID                int
				Method, SessionID string
				Params            struct {
					URL, TargetID, Expression string
					Background                bool
				}
			}
			if websocket.JSON.Receive(ws, &in) != nil {
				return
			}
			websocket.Message.Send(ws, `{"method":"Target.targetInfoChanged","params":{}}`) // 묻지 않은 소식도 섞여 온다
			result := "{}"
			switch in.Method {
			case "Target.createTarget":
				if !in.Params.Background {
					t.Error("사람이 보고 있는 탭을 가린다")
				}
				b.opened = append(b.opened, in.Params.URL)
				result = fmt.Sprintf(`{"targetId":"T%d"}`, len(b.opened))
			case "Target.attachToTarget":
				result = fmt.Sprintf(`{"sessionId":"S-%s"}`, in.Params.TargetID)
			case "Target.closeTarget":
				b.closed = append(b.closed, in.Params.TargetID)
			case "Runtime.evaluate":
				if want := fmt.Sprintf("S-T%d", len(b.opened)); in.SessionID != want || !strings.HasSuffix(in.Params.Expression, `("1000000000001")`) {
					t.Errorf("%s에서 …%s", in.SessionID, in.Params.Expression[max(0, len(in.Params.Expression)-40):])
				}
				answer := b.answers[0]
				if len(b.answers) > 1 { // 마지막 답은 되풀이한다
					b.answers = b.answers[1:]
				}
				if answer == "멈춤" {
					continue
				}
				if answer == "이동 중" {
					fmt.Fprintf(ws, `{"id":%d,"error":{"code":-32000,"message":"Execution context was destroyed."}}`, in.ID)
					continue
				}
				result = fmt.Sprintf(`{"result":{"type":"object","value":%s}}`, answer)
			}
			fmt.Fprintf(ws, `{"id":%d,"result":%s}`, in.ID, result)
		}
	}))
	b.Server = httptest.NewServer(mux)
	t.Cleanup(b.Close)
	return b
}

const order = "1000000000001"

func TestOrder(t *testing.T) {
	b := newBrowser(t)
	ms := func(s string) int64 { at, _ := time.Parse(time.RFC3339, s); return at.UnixMilli() }
	b.answers = []string{"이동 중", "null", fmt.Sprintf(`{"boxes":[
		{"invoice":"10000000000001","courier":"로켓배송","message":"오늘 15~23시 도착 예정","promise":%d,"delivered":0,
		 "events":[{"processAt":%d,"location":"송파1","activity":"Out for delivery","activityCode":"510"},{"processAt":%d,"location":"송파1","activity":"캠프도착"}]},
		{"invoice":"500000000001","courier":"CJ 대한통운","message":"12/30(수) 도착","promise":0,"delivered":%d,"events":[]},
		{"invoice":"","courier":"로켓배송","message":"","promise":0,"delivered":0,"events":[]}]}`,
		ms("2026-12-31T23:59:59+09:00"), ms("2026-12-31T14:30:00+09:00"), ms("2026-12-31T11:59:00+09:00"), ms("2026-12-30T10:00:00+09:00"))}
	c := &Client{URL: b.URL}
	boxes, err := c.Order(context.Background(), order)
	if err != nil || len(boxes) != 3 {
		t.Fatalf("%+v %v", boxes, err)
	}
	if e := boxes[0].Events; len(e) != 2 || e[0].Text != "캠프도착" || e[1].Code != "OUT_FOR_DELIVERY" || e[1].Place != "송파1" || e[1].At.Format("15:04") != "14:30" {
		t.Errorf("오래된 것부터: %+v", e)
	}
	if boxes[0].Promise.Format("2006-01-02 15:04") != "2026-12-31 23:59" || !boxes[1].Promise.IsZero() {
		t.Errorf("약속: %v %v", boxes[0].Promise, boxes[1].Promise)
	}
	if e := boxes[1].Events; len(e) != 1 || e[0].Code != "DELIVERED" {
		t.Errorf("기록에 없는 배송 완료: %+v", e)
	}
	c.Order(context.Background(), order)
	if len(b.opened) != 1 || !strings.Contains(b.opened[0], order) || len(b.closed) != 1 {
		t.Errorf("방금 본 주문을 다시 열었거나 탭을 닫지 않았다: %v %v", b.opened, b.closed)
	}
}

func TestOrderFailures(t *testing.T) {
	b := newBrowser(t)
	c := &Client{URL: b.URL}
	b.answers = []string{`{"stuck":true}`}
	for _, id := range []string{order, "1000000000002"} { // 막혔으면 다른 주문도 열어 보지 않는다
		if _, err := c.Order(context.Background(), id); !errors.Is(err, browser.ErrStuck) {
			t.Errorf("%s: %v", id, err)
		}
	}
	if len(b.opened) != 1 {
		t.Errorf("%d번 열었다", len(b.opened))
	}

	c = &Client{URL: b.URL}
	b.answers = []string{`{"error":"mc.coupang.com 주문 없음"}`}
	if _, err := c.Order(context.Background(), order); err == nil || !strings.Contains(err.Error(), "주문 없음") {
		t.Errorf("읽을 수 없는 화면: %v", err)
	}

	for _, answer := range []string{"null", "멈춤"} { // 화면이 끝내 열리지 않거나, 확인 창이 떠서 답하지 않는다
		b.answers, b.opened, b.closed = []string{answer}, nil, nil
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		if _, err := (&Client{URL: b.URL}).Order(ctx, order); !errors.Is(err, browser.ErrStuck) || len(b.closed) != 1 {
			t.Errorf("%s: %v, 닫은 탭 %v", answer, err, b.closed)
		}
		cancel()
	}

	b.Close()
	if _, err := (&Client{URL: b.URL}).Order(context.Background(), order); err == nil || errors.Is(err, browser.ErrStuck) {
		t.Errorf("꺼진 브라우저: %v", err)
	}
}
