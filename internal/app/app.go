// Package app은 메일, 배송 조회, 알림을 잇는다.
package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DevooKim/my-delivery/internal/aliexpress"
	"github.com/DevooKim/my-delivery/internal/browser"
	"github.com/DevooKim/my-delivery/internal/coupang"
	"github.com/DevooKim/my-delivery/internal/mail"
	"github.com/DevooKim/my-delivery/internal/push"
	"github.com/DevooKim/my-delivery/internal/store"
	"github.com/DevooKim/my-delivery/internal/track"
)

const (
	every  = 10 * time.Minute    // 배송 중인 송장을 다시 조회하는 간격
	ali    = time.Hour           // 알리 화면을 다시 여는 간격
	keep   = 30 * 24 * time.Hour // 이 동안 소식이 없으면 목록에서 지운다
	unsent = 14 * 24 * time.Hour // 주문만 알고 송장번호를 넣지 않은 배송은 이만큼만 둔다
)

type App struct {
	Store  *store.Store
	Track  *track.Client
	Push   *push.Client
	Static fs.FS

	// 로그인해 둔 브라우저로 주문 화면을 읽는다. 브라우저가 없으면 nil이다
	Coupang    func(ctx context.Context, order string) ([]coupang.Box, error)
	AliExpress func(ctx context.Context, orders []string) (map[string]aliexpress.Order, error)
	BrowserURL string // 그 브라우저를 사람이 여는 주소

	mu    sync.Mutex
	boxes []*mailbox
	stuck []string // 사람이 다시 로그인해야 하는 쇼핑몰

	aliRead time.Time // 알리 화면을 마지막으로 잘 읽은 때. refresh만 쓴다
}

// mailbox는 화면에 보일 메일 계정의 상태다.
type mailbox struct {
	Name    string    `json:"name"`
	Checked time.Time `json:"checked,omitzero"` // 마지막으로 잘 확인한 때
	Error   string    `json:"error"`
}

// Watch는 Gmail을 지켜보며 새 송장을 등록한다. ctx가 끝나면 멈춘다.
func (a *App) Watch(ctx context.Context, credentials string) {
	box := &mailbox{Name: "Gmail"}
	a.mu.Lock()
	a.boxes = append(a.boxes, box)
	a.mu.Unlock()
	g := mail.Gmail{
		File: credentials,
		Load: func() (at string) {
			a.Store.View(func(s *store.State) { at = s.Gmail })
			return at
		},
		Save: func(at string) {
			a.Store.Update(func(s *store.State) { s.Gmail = at })
		},
		Found: func(p mail.Parcel) { a.register(ctx, p) },
		Checked: func(err error) {
			a.mu.Lock()
			switch {
			case err == nil:
				box.Checked, box.Error = time.Now(), ""
			case mail.Refused(err):
				box.Error = "Google 인증이 끊겼어요. 다시 승인해 주세요."
			default:
				box.Error = "메일 서버에 연결하지 못했어요. 1분마다 다시 시도할게요."
			}
			a.mu.Unlock()
			a.Store.Wake()
		},
	}
	g.Run(ctx)
}

// Refresh는 배송 중인 송장을 10분마다 다시 조회한다.
func (a *App) Refresh(ctx context.Context) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		a.refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// register는 처음 보는 송장을 등록한다. 방금 온 메일일 때만 알린다.
func (a *App) register(ctx context.Context, p mail.Parcel) {
	if p.Carrier == track.Overseas && a.Track.Ship24 == nil {
		return // 영영 "출발 전"으로 남을 배송은 올리지 않는다
	}
	known, rename, joined := false, false, false
	look := func(s *store.State) (d, of *store.Delivery) {
		if p.Order != "" {
			of = s.Find(p.Order)
		}
		if d = s.Find(p.Number); d != nil {
			known, rename = true, d.Shop == p.Shop && fuller(p.Item, d.Item, d.Shop)
			joined = of != nil && of != d && waiting(of)
		}
		return d, of
	}
	a.Store.View(func(s *store.State) { look(s) })
	if rename || joined {
		a.Store.Update(func(s *store.State) {
			d, of := look(s)
			if rename {
				d.Item = p.Item
			}
			if joined {
				join(s, d, of)
			}
		})
	}
	if known {
		return
	}
	d := &store.Delivery{
		Number: p.Number, Order: p.Order, Carrier: p.Carrier, Courier: p.Courier,
		Item: p.Item, Shop: p.Shop, Subject: p.Subject,
		Steps: [5]*store.Step{{At: p.At, Place: p.Shop + " 메일"}},
	}
	if d.Carrier == "" {
		d.Order, d.By, d.Slot = p.Number, p.By, p.Slot
	}
	a.lookup(ctx, d) // 조회가 안 돼도 등록은 한다
	a.Store.Update(func(s *store.State) {
		if known = s.Find(d.Number) != nil; known {
			return
		}
		if of := s.Find(p.Order); p.Order != "" && of != nil && of.Carrier == "" { // 송장번호를 기다리던 주문이다
			d.Steps[0] = of.Steps[0]
			if fuller(of.Item, d.Item, d.Shop) {
				d.Item = of.Item
			}
			*of = *d
		} else if of := forwarded(s); p.Shop == mail.Forwarder && of != nil {
			resume(d, of)
			*of = *d
		} else {
			s.Deliveries = append(s.Deliveries, d)
		}
	})
	if !known && d.Carrier != "" && time.Since(p.At) < time.Hour {
		a.notify(ctx, message{Title: "새 배송을 등록했어요", Body: p.Shop + " 메일에서 송장을 찾았어요", URL: "/", Tag: d.Number})
	}
}

// fuller는 name이 than보다 온전한 상품 이름인지 본다. 알리는 메일마다 이름을 다른 길이로 자른다.
// "외 2개"가 붙은 이름은 주문 전체의 것이라 그중 한 상자의 이름을 대신하지 못한다.
func fuller(name, than, shop string) bool {
	if than == shop+" 상품" {
		return name != than
	}
	return len(name) > len(than) && strings.HasPrefix(name, than) && !strings.Contains(name, " 외 ")
}

// waiting은 한국에서 조회할 송장번호를 아직 모르는 배송인지 본다. 쿠팡이 직접 배달하면 송장번호가 필요 없다.
func waiting(d *store.Delivery) bool {
	return d.Carrier == "" && d.By.IsZero() || d.Carrier == track.Overseas
}

// join은 송장번호가 같은 주문 of를 box와 한 배송으로 합친다. 쇼핑몰이나 배대지가 여러 주문을 한 상자에 담아 보낸 것이다.
func join(s *store.State, box, of *store.Delivery) {
	if box.Items == nil {
		box.Items = []string{box.Item}
	}
	box.Items, box.With = append(box.Items, of.Item), append(box.With, cmp.Or(of.Order, of.Number))
	more := len(box.Items) - 1
	for _, item := range box.Items { // 주문 하나에도 "외 2개"가 붙어 있을 수 있다
		if m := others.FindStringSubmatch(item); m != nil {
			n, _ := strconv.Atoi(m[1])
			more += n
		}
	}
	box.Item = fmt.Sprintf("%s 외 %d개", others.ReplaceAllString(box.Items[0], ""), more)
	s.Deliveries = slices.DeleteFunc(s.Deliveries, func(d *store.Delivery) bool { return d == of })
}

var others = regexp.MustCompile(` 외 (\d+)개$`)

// forwarded는 배대지가 한국으로 보낸 해외 배송을 찾는다. 후보가 둘이면 어느 것인지 알 수 없어 nil이다.
func forwarded(s *store.State) (found *store.Delivery) {
	for _, d := range s.Deliveries {
		if d.Carrier == track.Overseas || d.Depot && d.Carrier == "" {
			if found != nil {
				return nil
			}
			found = d
		}
	}
	return found
}

// resume은 새 송장 d가 of의 상품과 주문을 이어받게 한다.
func resume(d, of *store.Delivery) {
	d.Order, d.Item, d.Shop, d.Subject, d.Depot, d.Steps[0] = of.Order, of.Item, of.Shop, of.Subject, of.Depot, of.Steps[0]
	d.Items, d.With = of.Items, of.With
	if of.Carrier == track.Overseas { // 배대지에 닿았다는 기록보다 한국 송장이 먼저 나왔다
		d.Order, d.Depot = of.Number, true
	}
}

// coupang은 주문 화면에서 본 대로 d를 고친다. 일반 택배로 온다면 송장번호를 채워 조회 서버에 맡길 수 있게 한다.
func (a *App) coupang(ctx context.Context, d *store.Delivery) {
	order, part, _ := strings.Cut(d.Order, "-")
	nth, _ := strconv.Atoi(part)
	var boxes []coupang.Box
	if a.Coupang != nil {
		var err error
		boxes, err = a.Coupang(ctx, order)
		a.seen("쿠팡", err)
	}
	if nth = max(nth-1, 0); nth >= len(boxes) {
		promised(d, time.Now())
		return
	}
	box := boxes[nth]
	if d.Guess {
		d.Guess, d.Stage, d.Steps[store.Delivered] = false, store.Registered, nil
	}
	if id, name := mail.Courier(box.Courier, box.Invoice); id != "" {
		d.Number, d.Carrier, d.Courier, d.Due, d.Slot = box.Invoice, id, name, "", ""
		return
	}
	slot := cmp.Or(track.Slot(box.Message), d.Slot)
	track.Apply(d, box.Events)
	if !box.Promise.IsZero() {
		d.By = box.Promise
	}
	d.Due, d.Slot, d.Checked = d.By.In(store.KST).Format(time.DateOnly), slot, time.Now()
}

// seen은 쇼핑몰 화면을 읽은 결과를 기억한다. 로그인이 풀린 동안 같은 말을 되풀이해 적지 않는다.
func (a *App) seen(shop string, err error) {
	stuck := errors.Is(err, browser.ErrStuck)
	a.mu.Lock()
	i := slices.Index(a.stuck, shop)
	if stuck && i < 0 {
		a.stuck = append(a.stuck, shop)
	} else if err == nil && i >= 0 { // 다른 오류로는 다시 로그인했는지 알 수 없다
		a.stuck = slices.Delete(a.stuck, i, i+1)
	}
	a.mu.Unlock()
	if err != nil && !(stuck && i >= 0) {
		log.Printf("%s: %v", shop, err)
	}
}

// aliexpress는 알리 주문의 송장번호와 도착 예정일을 채운다. 송장번호가 같은 주문은 한 배송으로 합친다.
func (a *App) aliexpress(ctx context.Context) {
	if a.AliExpress == nil || time.Since(a.aliRead) < ali {
		return
	}
	var ids []string
	a.Store.View(func(s *store.State) {
		for _, d := range s.Deliveries {
			if d.Shop == "AliExpress" && d.Order != "" && d.Stage < store.Delivered {
				ids = append(ids, d.Order)
			}
		}
	})
	var orders map[string]aliexpress.Order
	var err error
	if len(ids) > 0 {
		orders, err = a.AliExpress(ctx, ids)
	}
	a.seen("AliExpress", err) // 볼 주문이 없으면 로그인하라고 하지 않는다
	if err != nil || len(ids) == 0 {
		return
	}
	a.aliRead = time.Now()
	a.Store.Update(func(s *store.State) {
		for _, id := range ids {
			d, o := s.Find(id), orders[id]
			if d == nil {
				continue
			}
			if o.Waybill != "" && waiting(d) {
				if box := s.Find(o.Waybill); box != nil {
					join(s, box, d)
					d = box
				} else {
					d.Number, d.Carrier, d.Courier = o.Waybill, "cn.cainiao.global", "알리 국제배송"
				}
			}
			d.Eta, d.Ride = cmp.Or(o.Eta, d.Eta), cmp.Or(o.Ride, d.Ride)
		}
	})
}

// promised는 주문 화면을 볼 수 없을 때 도착 약속으로 단계를 짐작한다. 약속한 날에는 배달 중, 약속한 때가 지나면 도착이다.
func promised(d *store.Delivery, now time.Time) {
	d.Guess, d.Due = true, d.By.In(store.KST).Format(time.DateOnly)
	if !now.Before(d.By) {
		d.Stage, d.Steps[store.Delivered] = store.Delivered, &store.Step{At: d.By}
	} else if now.In(store.KST).Format(time.DateOnly) == d.Due {
		d.Stage = max(d.Stage, store.OutForDelivery)
	}
}

// lookup은 조회에 성공했을 때만 d를 고친다.
func (a *App) lookup(ctx context.Context, d *store.Delivery) bool {
	if d.Carrier == "" {
		if !d.By.IsZero() {
			a.coupang(ctx, d)
		}
		if d.Carrier == "" {
			return true
		}
	}
	events, err := a.Track.Events(ctx, d.Carrier, d.Number)
	if err != nil {
		if d.Stage > store.Registered { // 막 뽑은 송장은 조회되지 않는 것이 정상이다
			log.Printf("%s %s 조회 실패: %v", d.Courier, d.Number, err)
		}
		return false
	}
	track.Apply(d, events)
	d.Checked = time.Now()
	return true
}

func (a *App) refresh(ctx context.Context) {
	a.aliexpress(ctx)
	var active []store.Delivery
	expired := false
	old := func(d *store.Delivery) bool {
		if d.Carrier == "" && d.By.IsZero() && !d.Depot {
			return time.Since(d.Last()) > unsent
		}
		return time.Since(d.Last()) > keep
	}
	a.Store.View(func(s *store.State) {
		expired = slices.ContainsFunc(s.Deliveries, old)
		for _, d := range s.Deliveries {
			late := d.Guess && time.Since(d.By) < 48*time.Hour // 도착했다고 짐작했을 뿐이니 늦게 오는지 더 본다
			if (d.Stage < store.Delivered || late) && !old(d) {
				active = append(active, *d)
			}
		}
	})
	if expired {
		a.Store.Update(func(s *store.State) { s.Deliveries = slices.DeleteFunc(s.Deliveries, old) })
	}
	if !slices.ContainsFunc(active, func(d store.Delivery) bool { return d.Carrier == "" && !d.By.IsZero() }) {
		a.seen("쿠팡", nil) // 볼 주문이 없으면 로그인하라고 하지 않는다
	}
	for _, d := range active {
		was := d
		if !a.lookup(ctx, &d) && d.Number == was.Number {
			continue
		}
		a.Store.Update(func(s *store.State) {
			// 조회하는 사이에 사람이 송장번호를 채웠으면 그대로 둔다. 다른 주문이 합쳐졌으면 그 상품을 남긴다
			if saved := s.Find(was.Number); saved != nil && saved.Number == was.Number {
				d.Item, d.Items, d.With = saved.Item, saved.Items, saved.With
				*saved = d
			}
		})
		if !d.Guess && (d.Stage > was.Stage || d.Depot != was.Depot || d.Alert != "" && (d.Alert != was.Alert || d.Note != was.Note)) {
			a.notify(ctx, news(&d, time.Now()))
		}
	}
}

// message는 서비스워커(sw.js)가 받아 알림으로 띄운다. 같은 Tag의 알림은 새것이 앞의 것을 대신한다.
type message struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
	Tag   string `json:"tag"`
}

// news는 바뀐 단계를 알리는 말을 만든다.
func news(d *store.Delivery, now time.Time) message {
	m := message{URL: "/#" + d.Number, Tag: d.Number}
	at, place := now, ""
	if s := d.Steps[d.Stage]; s != nil {
		at, place = s.At.In(store.KST), s.Place
	}
	day, arrival := "", ""
	for i, name := range []string{"오늘", "내일", "모레"} {
		if d.Due == now.In(store.KST).AddDate(0, 0, i).Format(time.DateOnly) {
			day, arrival = name, name+" 도착 예정"
		}
	}
	if d.Due == "" && at.Format(time.DateOnly) == now.In(store.KST).Format(time.DateOnly) {
		day = "오늘" // 택배사는 도착하는 날 배달을 시작한다. 쿠팡은 전날 밤에 떠나기도 한다
	}
	switch {
	case d.Alert != "":
		m.Title, m.Body = d.Alert, dots(d.Item, d.Note)
	case d.Depot && d.Carrier == "":
		m.Title, m.Body = "배대지에 도착했어요", dots(d.Item, "한국 송장번호를 넣어 주세요")
	case d.Stage == store.PickedUp:
		m.Title, m.Body = "택배사가 상품을 가져갔어요", dots(d.Item, arrival)
	case d.Stage == store.InTransit:
		m.Title, m.Body = "배송지로 이동 중이에요", dots(d.Item, place, arrival)
	case d.Stage == store.OutForDelivery:
		m.Title, m.Body = "배달을 시작했어요", d.Item
		if day != "" {
			m.Title, m.Body = day+" 도착해요", dots(d.Item, "배달 출발")
			if d.Slot != "" {
				m.Title = day + " " + d.Slot + "에 도착해요"
			}
		}
	default:
		m.Title, m.Body = "도착했어요", dots(d.Item, at.Format("15:04"))
		if track.AtDoor(place) {
			m.Title = place + "에 도착했어요"
		}
	}
	return m
}

func dots(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " · ")
}

func (a *App) notify(ctx context.Context, m message) {
	payload, _ := json.Marshal(m)
	var devices []push.Subscription
	a.Store.View(func(s *store.State) { devices = slices.Clone(s.Devices) })
	for _, device := range devices {
		err := a.Push.Send(ctx, device, payload, 12*time.Hour)
		if errors.Is(err, push.ErrGone) { // 앱을 지웠거나 알림을 껐다
			a.Store.Update(func(s *store.State) {
				s.Devices = slices.DeleteFunc(s.Devices, func(d push.Subscription) bool { return d.Endpoint == device.Endpoint })
			})
		} else if err != nil {
			log.Printf("알림 보내기 실패: %v", err)
		}
	}
}
