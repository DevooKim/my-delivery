// my-delivery는 메일에서 송장을 찾아 배송 상태를 보여 주고 알리는 개인용 서버다.
package main

import (
	"cmp"
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/DevooKim/my-delivery/internal/aliexpress"
	"github.com/DevooKim/my-delivery/internal/app"
	"github.com/DevooKim/my-delivery/internal/coupang"
	"github.com/DevooKim/my-delivery/internal/push"
	"github.com/DevooKim/my-delivery/internal/store"
	"github.com/DevooKim/my-delivery/internal/track"
	"github.com/DevooKim/my-delivery/web"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dir := cmp.Or(os.Getenv("DATA_DIR"), "./data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(dir, "state.json"))
	if err != nil {
		return err
	}
	key, err := vapid(st)
	if err != nil {
		return err
	}
	a := &app.App{
		Store:  st,
		Track:  &track.Client{URL: cmp.Or(os.Getenv("TRACKER_URL"), "http://127.0.0.1:4000/graphql"), Key: os.Getenv("TRACKER_KEY")},
		Push:   &push.Client{Key: key, Subject: "https://github.com/DevooKim/my-delivery"},
		Static: web.Static,
	}
	if key := os.Getenv("SHIP24_KEY"); key != "" {
		a.Track.Ship24 = &track.Ship24{Key: key}
	}
	if chrome := os.Getenv("BROWSER_DEBUG_URL"); chrome != "" {
		c := &coupang.Client{URL: chrome}
		a.Coupang, a.BrowserURL = c.Order, os.Getenv("BROWSER_SCREEN_URL")
		a.AliExpress = func(ctx context.Context, orders []string) (map[string]aliexpress.Order, error) {
			return aliexpress.Orders(ctx, chrome, orders)
		}
	}

	if file := os.Getenv("GMAIL_CREDENTIALS"); file != "" {
		go a.Watch(ctx, file)
	} else {
		log.Print("연결된 메일이 없습니다. GMAIL_CREDENTIALS를 확인하세요")
	}
	go a.Refresh(ctx)

	srv := &http.Server{
		Addr:              ":" + cmp.Or(os.Getenv("PORT"), "8080"),
		Handler:           a.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// 끝나지 않는 실시간 연결(/api/events)도 종료 신호에 함께 닫힌다
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	context.AfterFunc(ctx, func() {
		wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(wait)
	})
	log.Printf("%s에서 시작", srv.Addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// vapid는 처음 실행할 때 알림 서명 키를 만들어 둔다. 키가 바뀌면 등록한 기기가 모두 알림을 못 받는다.
func vapid(st *store.Store) (*push.Key, error) {
	saved := ""
	st.View(func(s *store.State) { saved = s.VAPID })
	if saved != "" {
		return push.ParseKey(saved)
	}
	key, err := push.NewKey()
	if err != nil {
		return nil, err
	}
	st.Update(func(s *store.State) { s.VAPID = key.Encode() })
	return key, nil
}
