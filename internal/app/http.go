package app

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/DevooKim/my-delivery/internal/mail"
	"github.com/DevooKim/my-delivery/internal/push"
	"github.com/DevooKim/my-delivery/internal/store"
	"github.com/DevooKim/my-delivery/internal/track"
)

// 메일에서 온 글자가 화면에 그려지므로 우리 파일이 아닌 스크립트는 막는다. 글꼴만 바깥에서 받는다.
const policy = "default-src 'self'; style-src 'self' 'unsafe-inline' https://cdn.jsdelivr.net; font-src https://cdn.jsdelivr.net; " +
	"img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// Handler에는 로그인이 없다. tailnet처럼 본인만 닿는 곳에 두어야 한다.
func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") })
	mux.HandleFunc("GET /api/events", a.events)
	mux.HandleFunc("POST /api/push", a.subscribe)
	mux.HandleFunc("POST /api/deliveries", a.add)
	mux.HandleFunc("DELETE /api/deliveries/{number}", a.remove)
	mux.HandleFunc("GET /mockup", a.mockup)
	mux.Handle("GET /", http.FileServerFS(a.Static))
	// 다른 사이트가 몰래 알림 구독을 등록하거나 배송을 고치지 못하게 한다
	sameOrigin := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-cache")
		sameOrigin.ServeHTTP(w, r)
	})
}

// mockup은 실제 화면에 지어낸 배송을 넣어 단계별 움직임을 보여 준다. 서버의 배송은 읽지도 고치지도 않는다.
func (a *App) mockup(w http.ResponseWriter, _ *http.Request) {
	index, err := fs.ReadFile(a.Static, "index.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	script := []byte(`<script src="/app.js">`)
	w.Write(bytes.Replace(index, script, append([]byte(`<script src="/mockup.js"></script>`), script...), 1))
}

// events는 화면에 보일 전부를 연결할 때 한 번, 그 뒤로 바뀔 때마다 보낸다.
func (a *App) events(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	flush := http.NewResponseController(w).Flush
	changed, stop := a.Store.Watch()
	defer stop()
	for {
		if _, err := fmt.Fprintf(w, "data: %s\n\n", a.snapshot()); err != nil || flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		}
	}
}

func (a *App) snapshot() (data []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.Store.View(func(s *store.State) {
		data, _ = json.Marshal(map[string]any{
			"browser":    a.BrowserURL,
			"stuck":      a.stuck,
			"couriers":   a.choices(),
			"pushKey":    a.Push.Key.PublicKey(),
			"mail":       a.boxes,
			"deliveries": s.Deliveries,
		})
	})
	return data
}

// add는 사람이 넣은 송장을 등록한다. Order가 있으면 새로 만들지 않고 그 주문에 송장번호를 채운다.
func (a *App) add(w http.ResponseWriter, r *http.Request) {
	var in struct{ Text, Carrier, Item, Order string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		http.Error(w, "요청이 올바르지 않습니다", http.StatusBadRequest)
		return
	}
	p, problem := a.identify(r.Context(), in.Text, in.Carrier)
	if problem != "" {
		http.Error(w, problem, http.StatusUnprocessableEntity)
		return
	}
	d := store.Delivery{
		Item: cmp.Or(strings.TrimSpace(in.Item), p.Item, p.Courier+" 배송"), Shop: "직접 추가",
		Steps: [5]*store.Step{{At: time.Now(), Place: "직접 추가"}},
	}
	joined := false
	look := func(s *store.State) (box, of *store.Delivery) {
		box = s.Find(p.Number)
		if in.Order != "" {
			of = s.Find(in.Order)
		}
		joined = box != nil && of != nil && of != box && waiting(of)
		return box, of
	}
	a.Store.View(func(s *store.State) {
		switch box, of := look(s); {
		case joined:
		case box != nil:
			problem = "이미 있는 송장번호예요."
		case of != nil:
			resume(&d, of)
		case in.Order != "":
			problem = "주문을 찾지 못했어요. 목록에서 다시 골라 주세요."
		}
	})
	if problem != "" {
		http.Error(w, problem, http.StatusUnprocessableEntity)
		return
	}
	if joined { // 다른 주문과 한 상자에 담겨 온다
		a.Store.Update(func(s *store.State) {
			if box, of := look(s); joined {
				join(s, box, of)
			}
		})
		json.NewEncoder(w).Encode(map[string]string{"number": p.Number})
		return
	}
	d.Number, d.Carrier, d.Courier = p.Number, p.Carrier, p.Courier
	a.lookup(r.Context(), &d) // 막 뽑은 송장은 아직 조회되지 않아도 등록한다
	a.Store.Update(func(s *store.State) {
		if saved := s.Find(in.Order); in.Order != "" && saved != nil {
			*saved = d
		} else if s.Find(d.Number) == nil {
			s.Deliveries = append(s.Deliveries, &d)
		}
	})
	json.NewEncoder(w).Encode(map[string]string{"number": d.Number})
}

// choices는 사람이 고를 수 있는 택배사다.
func (a *App) choices() []mail.Choice {
	if a.Track.Ship24 == nil {
		return mail.Choices("")
	}
	return append(mail.Choices(""), mail.Overseas)
}

// identify는 붙여넣은 글에서 송장번호와 택배사를 알아낸다. 택배사를 모르면 최근 기록이 조회되는 곳을 찾는다.
func (a *App) identify(ctx context.Context, text, carrier string) (p mail.Parcel, problem string) {
	p = mail.Read(text)
	if p.Number == "" {
		return p, "송장번호를 찾지 못했어요. 번호를 확인해 주세요."
	}
	if all := a.choices(); carrier != "" && carrier != p.Carrier {
		i := slices.IndexFunc(all, func(c mail.Choice) bool { return c.ID == carrier })
		if i < 0 {
			return p, "모르는 택배사예요."
		}
		p.Carrier, p.Courier = carrier, all[i].Name
	}
	if p.Carrier == track.Overseas {
		if a.Track.Ship24 == nil {
			return p, "해외 택배는 아직 조회할 수 없어요."
		}
		switch _, err := a.Track.Events(ctx, p.Carrier, p.Number); {
		case errors.Is(err, track.ErrRejected):
			return p, "조회할 수 없는 번호예요. 번호를 확인해 주세요."
		case errors.Is(err, track.ErrQuota):
			return p, "이번 달 해외 조회 건수를 다 썼어요. 다음 달에 넣어 주세요."
		}
	}
	if p.Carrier != "" {
		return p, ""
	}
	for _, c := range mail.Choices(p.Number) {
		events, _ := a.Track.Events(ctx, c.ID, p.Number)
		if slices.ContainsFunc(events, func(e track.Event) bool { return time.Since(e.At) < keep }) {
			p.Carrier, p.Courier = c.ID, c.Name
			return p, ""
		}
	}
	return p, "아직 조회되지 않는 번호예요. 택배사를 골라 주세요."
}

func (a *App) remove(w http.ResponseWriter, r *http.Request) {
	number := r.PathValue("number")
	a.Store.Update(func(s *store.State) {
		s.Deliveries = slices.DeleteFunc(s.Deliveries, func(d *store.Delivery) bool { return d.Number == number })
	})
	w.WriteHeader(http.StatusNoContent)
}

// subscribe는 PushSubscription.toJSON()을 받는다. 앱을 열 때마다 오므로 같은 기기는 한 번만 둔다.
func (a *App) subscribe(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Endpoint string
		Keys     struct{ P256dh, Auth string }
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in)
	device := push.Subscription{Endpoint: in.Endpoint, P256dh: in.Keys.P256dh, Auth: in.Keys.Auth}
	if err != nil || !push.ValidEndpoint(device.Endpoint) || !push.ValidKeys(device) {
		http.Error(w, "구독 정보가 올바르지 않습니다", http.StatusBadRequest)
		return
	}
	known := false
	a.Store.View(func(s *store.State) { known = slices.Contains(s.Devices, device) })
	if !known {
		a.Store.Update(func(s *store.State) {
			s.Devices = slices.DeleteFunc(s.Devices, func(d push.Subscription) bool { return d.Endpoint == device.Endpoint })
			s.Devices = append(s.Devices, device)
		})
	}
	w.WriteHeader(http.StatusNoContent)
}
