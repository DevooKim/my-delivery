// Package app은 메일, 배송 조회, 알림을 잇는다.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DevooKim/my-delivery/internal/mail"
	"github.com/DevooKim/my-delivery/internal/push"
	"github.com/DevooKim/my-delivery/internal/store"
	"github.com/DevooKim/my-delivery/internal/track"
)

const (
	every = 10 * time.Minute    // 배송 중인 송장을 다시 조회하는 간격
	keep  = 30 * 24 * time.Hour // 이 동안 소식이 없으면 목록에서 지운다
)

type App struct {
	Store  *store.Store
	Track  *track.Client
	Push   *push.Client
	Static fs.FS

	mu    sync.Mutex
	boxes []*mailbox
}

// mailbox는 화면에 보일 메일 계정의 상태다.
type mailbox struct {
	Name    string    `json:"name"`
	Checked time.Time `json:"checked,omitzero"` // 마지막으로 잘 확인한 때
	Error   string    `json:"error"`
}

// Watch는 메일 계정을 지켜보며 새 송장을 등록한다. ctx가 끝나면 멈춘다.
func (a *App) Watch(ctx context.Context, acc mail.Account) {
	box := &mailbox{Name: acc.Name}
	a.mu.Lock()
	a.boxes = append(a.boxes, box)
	a.mu.Unlock()
	w := mail.Watcher{
		Account: acc,
		Load: func(name string) (c store.Cursor) {
			a.Store.View(func(s *store.State) { c = s.Cursors[acc.Name+"/"+name] })
			return c
		},
		Save: func(name string, c store.Cursor) {
			a.Store.Update(func(s *store.State) { s.Cursors[acc.Name+"/"+name] = c })
		},
		Found: func(p mail.Parcel) { a.register(ctx, p) },
		Checked: func(err error) {
			a.mu.Lock()
			switch {
			case err == nil:
				box.Checked, box.Error = time.Now(), ""
			case mail.Refused(err):
				box.Error = "로그인하지 못했어요. 앱 비밀번호를 확인해 주세요."
			default:
				box.Error = "메일 서버에 연결하지 못했어요. 1분마다 다시 시도할게요."
			}
			a.mu.Unlock()
			a.Store.Wake()
		},
	}
	w.Run(ctx)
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
	known := false
	a.Store.View(func(s *store.State) { known = s.Find(p.Number) != nil })
	if known {
		return
	}
	d := &store.Delivery{
		Number: p.Number, Carrier: p.Carrier, Courier: p.Courier,
		Item: p.Item, Shop: p.Shop, Subject: p.Subject,
		Steps: [5]*store.Step{{At: p.At, Place: p.Shop + " 메일"}},
	}
	if d.Carrier == "" {
		d.Due, d.Slot, d.Steps[store.Delivered] = p.By.Format(time.DateOnly), p.Slot, &store.Step{At: p.By}
	}
	a.lookup(ctx, d) // 조회가 안 돼도 등록은 한다
	a.Store.Update(func(s *store.State) {
		if known = s.Find(d.Number) != nil; !known {
			s.Deliveries = append(s.Deliveries, d)
		}
	})
	if !known && d.Carrier != "" && time.Since(p.At) < time.Hour {
		a.notify(ctx, message{Title: "새 배송을 등록했어요", Body: p.Shop + " 메일에서 송장을 찾았어요", URL: "/", Tag: d.Number})
	}
}

// promised는 조회할 수 없는 쿠팡 배송의 단계를 도착 약속으로 짐작한다. 약속한 날에는 배달 중, 약속한 때가 지나면 도착이다.
func promised(d *store.Delivery, now time.Time) {
	if by := d.Steps[store.Delivered].At; !now.Before(by) {
		d.Stage = store.Delivered
	} else if now.In(store.KST).Format(time.DateOnly) == d.Due {
		d.Stage = store.OutForDelivery
	}
}

// lookup은 조회에 성공했을 때만 d를 고친다.
func (a *App) lookup(ctx context.Context, d *store.Delivery) bool {
	if d.Carrier == "" {
		promised(d, time.Now())
		return true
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
	var active []store.Delivery
	expired := false
	old := func(d *store.Delivery) bool { return time.Since(d.Last()) > keep }
	a.Store.View(func(s *store.State) {
		expired = slices.ContainsFunc(s.Deliveries, old)
		for _, d := range s.Deliveries {
			if d.Stage < store.Delivered && !old(d) {
				active = append(active, *d)
			}
		}
	})
	if expired {
		a.Store.Update(func(s *store.State) { s.Deliveries = slices.DeleteFunc(s.Deliveries, old) })
	}
	for _, d := range active {
		was := d
		if !a.lookup(ctx, &d) {
			continue
		}
		a.Store.Update(func(s *store.State) {
			if saved := s.Find(d.Number); saved != nil {
				*saved = d
			}
		})
		// 짐작한 단계는 알리지 않는다. 쿠팡 앱이 실제 배송을 알려 준다
		if d.Carrier != "" && (d.Stage > was.Stage || d.Alert != "" && (d.Alert != was.Alert || d.Note != was.Note)) {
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
	arrival := ""
	for i, day := range []string{"오늘", "내일", "모레"} {
		if d.Due == now.In(store.KST).AddDate(0, 0, i).Format(time.DateOnly) {
			arrival = day + " 도착 예정"
		}
	}
	switch {
	case d.Alert != "":
		m.Title, m.Body = d.Alert, dots(d.Item, d.Note)
	case d.Stage == store.PickedUp:
		m.Title, m.Body = "택배사가 상품을 가져갔어요", dots(d.Item, arrival)
	case d.Stage == store.InTransit:
		m.Title, m.Body = "배송지로 이동 중이에요", dots(d.Item, place, arrival)
	case d.Stage == store.OutForDelivery:
		m.Title, m.Body = "배달을 시작했어요", d.Item
		if at.Format(time.DateOnly) == now.In(store.KST).Format(time.DateOnly) {
			m.Title, m.Body = "오늘 도착해요", dots(d.Item, "배달 출발")
			if d.Slot != "" {
				m.Title = "오늘 " + d.Slot + "에 도착해요"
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
