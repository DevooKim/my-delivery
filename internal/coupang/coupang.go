// Package coupang은 사람이 로그인해 둔 브라우저로 쿠팡 주문 화면을 읽는다. 쿠팡은 브라우저가 아닌 접속을 막는다.
package coupang

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/DevooKim/my-delivery/internal/store"
	"github.com/DevooKim/my-delivery/internal/track"
)

const (
	every = 30 * time.Minute // 같은 주문 화면을 다시 여는 간격
	retry = 10 * time.Minute // 막혔을 때 다시 확인하는 간격
)

// ErrStuck은 로그인이 풀렸거나 쿠팡이 막아서 사람이 브라우저를 봐야 한다는 뜻이다.
var ErrStuck = errors.New("쿠팡 브라우저에 로그인이 풀렸거나 쿠팡이 막았다")

// Box는 한 주문에서 함께 오는 묶음이다. 순서는 주문 화면과 같다.
type Box struct {
	Invoice string // 아직 보내지 않았으면 비어 있다
	Courier string // 로켓배송, CJ 대한통운
	Message string // 오늘 15~23시 도착 예정
	Promise time.Time
	Events  []track.Event
}

// Client는 Chrome의 원격 디버깅 주소로 브라우저를 부린다.
type Client struct {
	URL string // http://browser:9223

	mu    sync.Mutex
	seen  map[string]visit
	stuck time.Time
}

type visit struct {
	at    time.Time
	boxes []Box
	err   error
}

// Order는 주문에 든 묶음을 준다. 방금 본 주문은 화면을 열지 않고 지난 결과를 준다.
func (c *Client) Order(ctx context.Context, id string) ([]Box, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok := c.seen[id]; ok && time.Since(v.at) < every {
		return v.boxes, v.err
	}
	if time.Since(c.stuck) < retry {
		return nil, ErrStuck
	}
	boxes, err := c.read(ctx, id)
	if errors.Is(err, ErrStuck) {
		c.stuck = time.Now()
		return nil, err
	}
	if c.seen == nil {
		c.seen = map[string]visit{}
	}
	c.seen[id] = visit{time.Now(), boxes, err}
	return boxes, err
}

//go:embed order.js
var script string

// read는 새 탭에서 주문 화면을 열어 order.js의 결과를 받고 탭을 닫는다.
func (c *Client) read(ctx context.Context, id string) ([]Box, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	browser, err := url.Parse(c.URL)
	if err != nil {
		return nil, err
	}
	var tab struct{ ID string }
	call := func(ctx context.Context, method, path string) error {
		req, err := http.NewRequestWithContext(ctx, method, c.URL+path, nil)
		if err != nil {
			return err
		}
		req.Host = "localhost" // Chrome은 IP나 localhost가 아닌 이름으로 부르면 거절한다
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if method == http.MethodPut {
			return json.NewDecoder(res.Body).Decode(&tab)
		}
		return nil
	}
	if err := call(ctx, http.MethodPut, "/json/new?"+url.QueryEscape("https://mc.coupang.com/ssr/desktop/order/"+id)); err != nil {
		return nil, err
	}
	defer call(context.WithoutCancel(ctx), http.MethodGet, "/json/close/"+tab.ID)

	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", browser.Host)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	config, err := websocket.NewConfig("ws://localhost/devtools/page/"+tab.ID, "http://localhost")
	if err != nil {
		return nil, err
	}
	ws, err := websocket.NewClient(config, conn)
	if err != nil {
		return nil, err
	}
	for try := 1; ; try++ {
		page, err := evaluate(ws, try, fmt.Sprintf("%s(%q)", strings.TrimSpace(script), id))
		if err != nil {
			return nil, err
		}
		if page != nil {
			return page.boxes()
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("쿠팡 화면이 열리지 않는다")
		case <-time.After(time.Second):
		}
	}
}

// evaluate는 화면이 아직 열리는 중이면 nil을 준다. 이동하는 사이에 부르면 Chrome이 오류를 주는데, 그것도 같은 뜻이다.
func evaluate(ws *websocket.Conn, id int, js string) (*page, error) {
	err := websocket.JSON.Send(ws, map[string]any{"id": id, "method": "Runtime.evaluate",
		"params": map[string]any{"expression": js, "awaitPromise": true, "returnByValue": true}})
	if err != nil {
		return nil, err
	}
	for {
		var reply struct {
			ID     int
			Result struct{ Result struct{ Value *page } }
		}
		if err := websocket.JSON.Receive(ws, &reply); err != nil {
			return nil, err
		}
		if reply.ID == id {
			return reply.Result.Result.Value, nil
		}
	}
}

// page는 order.js가 주는 값이다.
type page struct {
	Stuck bool
	Error string
	Boxes []struct {
		Invoice, Courier, Message string
		Promise, Delivered        int64
		Events                    []struct {
			ProcessAt                        int64
			Location, Activity, ActivityCode string
		}
	}
}

func (p *page) boxes() (boxes []Box, err error) {
	if p.Stuck {
		return nil, ErrStuck
	}
	if p.Error != "" {
		return nil, fmt.Errorf("쿠팡 주문을 읽지 못함: %s", p.Error)
	}
	at := func(ms int64) time.Time {
		if ms == 0 {
			return time.Time{}
		}
		return time.UnixMilli(ms).In(store.KST)
	}
	for _, b := range p.Boxes {
		box := Box{Invoice: b.Invoice, Courier: b.Courier, Message: b.Message, Promise: at(b.Promise)}
		done := false
		for _, e := range b.Events {
			code := "IN_TRANSIT" // 집하, 캠프도착처럼 중간에 남는 기록
			switch {
			case e.Activity == "배송출발" || e.ActivityCode == "510":
				code = "OUT_FOR_DELIVERY"
			case e.Activity == "배송완료":
				code, done = "DELIVERED", true
			}
			box.Events = append(box.Events, track.Event{Code: code, Name: e.Activity, Text: e.Activity, Place: e.Location, At: at(e.ProcessAt)})
		}
		if b.Delivered != 0 && !done {
			box.Events = append(box.Events, track.Event{Code: "DELIVERED", At: at(b.Delivered)})
		}
		slices.SortStableFunc(box.Events, func(a, b track.Event) int { return cmp.Compare(a.At.Unix(), b.At.Unix()) }) // 화면은 최근 것부터 준다
		boxes = append(boxes, box)
	}
	return boxes, nil
}
