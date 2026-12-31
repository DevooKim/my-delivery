package mail

import (
	"bytes"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend"
	"github.com/emersion/go-imap/backend/memory"
	"github.com/emersion/go-imap/client"
	"github.com/emersion/go-imap/server"

	"github.com/DevooKim/my-delivery/internal/store"
)

func TestCheckReadsOnlyNewMail(t *testing.T) {
	be := memory.New()
	srv := server.New(be)
	srv.AllowInsecureAuth = true
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	defer srv.Close()

	user, _ := be.Login(nil, "username", "password")
	box := func(name string) backend.Mailbox {
		if name != "INBOX" {
			user.CreateMailbox(name)
		}
		m, err := user.GetMailbox(name)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	send := func(m backend.Mailbox, number string, at time.Time) {
		t.Helper()
		if err := m.CreateMessage(nil, at, bytes.NewBufferString(eml("shop <a@shop.kr>", "발송 안내", "text/plain", "CJ대한통운 송장번호 "+number))); err != nil {
			t.Fatal(err)
		}
	}
	inbox, folder, spam := box("INBOX"), box("쇼핑"), box("스팸메일함")

	c, err := client.Dial(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Terminate()
	cursors := map[string]store.Cursor{}
	var found []string
	w := Watcher{
		Account: Account{User: "username", Password: "wrong"},
		Load:    func(box string) store.Cursor { return cursors[box] },
		Save:    func(box string, c store.Cursor) { cursors[box] = c },
		Found:   func(p Parcel) { found = append(found, p.Number) },
	}
	if err := w.login(c); !Refused(err) {
		t.Errorf("틀린 비밀번호를 연결 문제로 봤다: %v", err)
	}
	w.Password = "password"
	if err := w.login(c); err != nil {
		t.Fatal(err)
	}
	check := func(want ...string) {
		t.Helper()
		found = nil
		if err := w.check(c); err != nil {
			t.Fatal(err)
		}
		slices.Sort(found)
		if !slices.Equal(found, want) {
			t.Errorf("찾은 송장 %v, 기대한 송장 %v", found, want)
		}
	}

	send(inbox, "500000000001", time.Now())
	send(inbox, "500000000002", time.Now().Add(-60*24*time.Hour)) // 처음 연결할 때 거슬러 읽는 기간보다 오래됨
	send(folder, "500000000003", time.Now())
	send(spam, "500000000004", time.Now())
	check("500000000001", "500000000003")
	check()
	send(inbox, "500000000005", time.Now())
	check("500000000005")

	for _, m := range inbox.(*memory.Mailbox).Messages[1:] {
		if slices.Contains(m.Flags, imap.SeenFlag) {
			t.Error("메일을 읽음으로 표시했다")
		}
	}

	c.Terminate()
	if err := w.login(c); err == nil || Refused(err) {
		t.Errorf("끊긴 연결을 비밀번호 문제로 봤다: %v", err)
	}
}
