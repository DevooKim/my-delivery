// Package coupang은 사람이 로그인해 둔 브라우저로 쿠팡 주문 화면을 읽는다. 쿠팡은 브라우저가 아닌 접속을 막는다.
package coupang

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DevooKim/my-delivery/internal/browser"
	"github.com/DevooKim/my-delivery/internal/store"
	"github.com/DevooKim/my-delivery/internal/track"
)

const (
	every = 30 * time.Minute // 같은 주문 화면을 다시 여는 간격
	retry = 10 * time.Minute // 막혔을 때 다시 확인하는 간격
)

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
		return nil, browser.ErrStuck
	}
	boxes, err := c.read(ctx, id)
	if errors.Is(err, browser.ErrStuck) {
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

func (c *Client) read(ctx context.Context, id string) ([]Box, error) {
	var page page
	err := browser.Read(ctx, c.URL, "https://mc.coupang.com/ssr/desktop/order/"+id, fmt.Sprintf("%s(%q)", strings.TrimSpace(script), id), &page)
	if err != nil {
		return nil, err
	}
	return page.boxes()
}

// page는 order.js가 주는 값이다.
type page struct {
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
