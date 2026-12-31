// Package aliexpress는 로그인해 둔 브라우저로 알리의 배송 조회 화면을 읽는다.
// 알리는 여러 주문을 한 상자에 담아 보내도 메일에는 그중 하나만 적어서, 나머지 주문의 송장번호는 화면에만 있다.
package aliexpress

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/DevooKim/my-delivery/internal/browser"
	"github.com/DevooKim/my-delivery/internal/store"
)

// Order는 주문 하나의 배송 정보다. 모르는 것은 비어 있다.
type Order struct {
	Waybill string // 한 상자에 담긴 주문들은 같다
	Eta     string // 도착 예정일의 마지막 날. 2006-01-02
	Ride    string // 한국까지 ship이나 plane으로 온다
}

//go:embed orders.js
var script string

var (
	air = regexp.MustCompile(`(?i)공항|항공|airport|airline`)
	sea = regexp.MustCompile(`항구|항만|선박|해상`)
)

// Orders는 주문번호마다 배송 정보를 준다. chrome은 원격 디버깅 주소다.
func Orders(ctx context.Context, chrome string, ids []string) (map[string]Order, error) {
	list, _ := json.Marshal(ids)
	var page page
	err := browser.Read(ctx, chrome, "https://www.aliexpress.com/p/tracking/index.html?tradeOrderId="+ids[0], fmt.Sprintf("%s(%s)", strings.TrimSpace(script), list), &page)
	if err != nil {
		return nil, err
	}
	return page.orders()
}

// page는 orders.js가 주는 값이다.
type page struct {
	Error  string
	Orders map[string]struct {
		Waybill, Events string
		Eta             int64
	}
}

func (p page) orders() (map[string]Order, error) {
	if p.Error != "" {
		return nil, errors.New("배송 조회를 읽지 못함: " + p.Error)
	}
	orders := map[string]Order{}
	for id, o := range p.Orders {
		order := Order{Waybill: o.Waybill}
		if o.Eta != 0 {
			order.Eta = time.UnixMilli(o.Eta).In(store.KST).Format(time.DateOnly)
		}
		switch {
		case air.MatchString(o.Events):
			order.Ride = "plane"
		case sea.MatchString(o.Events):
			order.Ride = "ship"
		}
		orders[id] = order
	}
	return orders, nil
}
