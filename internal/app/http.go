package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/DevooKim/my-delivery/internal/push"
	"github.com/DevooKim/my-delivery/internal/store"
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
	mux.Handle("GET /", http.FileServerFS(a.Static))
	// 다른 사이트가 이 주소로 자기 알림 구독을 몰래 등록하지 못하게 한다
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
	login := ""
	if a.loggedOut {
		login = a.LoginURL
	}
	a.Store.View(func(s *store.State) {
		data, _ = json.Marshal(map[string]any{
			"login":      login, // 쿠팡에 다시 로그인할 주소
			"pushKey":    a.Push.Key.PublicKey(),
			"mail":       a.boxes,
			"deliveries": s.Deliveries,
		})
	})
	return data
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
