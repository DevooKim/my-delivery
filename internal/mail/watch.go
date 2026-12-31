package mail

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"regexp"
	"slices"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/client"
	"github.com/emersion/go-imap/commands"

	"github.com/DevooKim/my-delivery/internal/store"
)

const (
	every   = time.Minute
	backlog = 14 * 24 * time.Hour // 처음 연결했을 때 거슬러 읽는 기간
	maxSize = 3 << 20             // 이보다 큰 메일은 첨부가 있는 메일이라 받지 않는다
)

// Account는 IMAP으로 읽을 메일 계정이다.
type Account struct {
	Name     string // 화면에 보이는 이름
	Addr     string
	User     string
	Password string // 메일 서비스에서 따로 만든 앱 비밀번호
}

// Watcher는 계정 하나의 새 메일을 1분마다 확인한다.
type Watcher struct {
	Account
	Load    func(box string) store.Cursor
	Save    func(box string, c store.Cursor)
	Found   func(Parcel)
	Checked func(err error) // 확인할 때마다 부른다. 잘 됐으면 nil
}

var errRefused = errors.New("로그인 거절")

// Refused는 메일 서버가 아이디나 앱 비밀번호를 거절한 오류인지 본다.
func Refused(err error) bool { return errors.Is(err, errRefused) }

// login은 서버가 거절한 것과 연결이 끊긴 것을 구분한다. client.Login은 둘을 같은 오류로 준다.
func (w *Watcher) login(c *client.Client) error {
	status, err := c.Execute(&commands.Login{Username: w.User, Password: w.Password}, nil)
	if err != nil {
		return err
	}
	if err := status.Err(); err != nil {
		return fmt.Errorf("%w: %w", errRefused, err)
	}
	c.SetState(imap.AuthenticatedState, nil)
	return nil
}

// Run은 ctx가 끝날 때까지 메일함을 지켜본다.
func (w *Watcher) Run(ctx context.Context) {
	for ctx.Err() == nil {
		worked, err := w.session(ctx)
		if worked || ctx.Err() != nil {
			continue // 쓰던 연결이 끊기는 일은 흔하다. 바로 다시 잇고, 그래도 안 될 때만 알린다
		}
		log.Printf("%s 메일: %v", w.Name, err)
		w.Checked(err)
		wait := every
		if Refused(err) {
			wait = 10 * every // 틀린 비밀번호로 계속 두드리면 계정이 잠길 수 있다
		}
		sleep(ctx, wait)
	}
}

func (w *Watcher) session(ctx context.Context) (worked bool, err error) {
	c, err := client.DialWithDialerTLS(&net.Dialer{Timeout: 20 * time.Second}, w.Addr, nil)
	if err != nil {
		return false, err
	}
	c.Timeout = 2 * time.Minute
	defer c.Terminate()
	defer context.AfterFunc(ctx, func() { c.Terminate() })()
	if err := w.login(c); err != nil {
		return false, err
	}
	for {
		if err := w.check(c); err != nil {
			return worked, err
		}
		worked = true
		w.Checked(nil)
		if !sleep(ctx, every) {
			return worked, nil
		}
	}
}

func (w *Watcher) check(c *client.Client) error {
	boxes, err := folders(c)
	if err != nil {
		return err
	}
	for _, box := range boxes {
		if err := w.read(c, box); err != nil {
			return fmt.Errorf("%s: %w", box, err)
		}
	}
	return nil
}

// 특수 메일함 표시를 주지 않는 서버를 위해 이름으로도 거른다.
var notIncoming = regexp.MustCompile(`(?i)sent|draft|trash|deleted|junk|spam|보낸|임시|휴지통|스팸`)

// folders는 발송 메일이 들어올 수 있는 메일함을 고른다. 자동 분류나 필터로 받은메일함을 거치지 않는
// 메일이 있어 전체 메일함(Gmail)이 있으면 그것을, 없으면 보낸·임시·휴지통·스팸을 뺀 모두를 본다.
func folders(c *client.Client) (boxes []string, err error) {
	found := make(chan *imap.MailboxInfo, 20)
	done := make(chan error, 1)
	go func() { done <- c.List("", "*", found) }()
	all := ""
	for m := range found {
		has := func(attr string) bool { return slices.Contains(m.Attributes, attr) }
		switch {
		case has(imap.AllAttr):
			all = m.Name
		case has(imap.NoSelectAttr), has(imap.SentAttr), has(imap.DraftsAttr), has(imap.TrashAttr), has(imap.JunkAttr), notIncoming.MatchString(m.Name):
		default:
			boxes = append(boxes, m.Name)
		}
	}
	if all != "" {
		boxes = []string{all}
	}
	return boxes, <-done
}

// read는 메일함에서 지난번 뒤로 온 메일만 읽는다.
func (w *Watcher) read(c *client.Client, box string) error {
	now, err := c.Status(box, []imap.StatusItem{imap.StatusUidNext, imap.StatusUidValidity})
	if err != nil {
		return err
	}
	last := w.Load(box)
	known := last.Validity == now.UidValidity
	if known && now.UidNext <= last.Next {
		return nil
	}
	if _, err := c.Select(box, true); err != nil { // 읽기 전용. 메일의 읽음 표시를 바꾸지 않는다
		return err
	}
	defer c.Close()

	want := imap.NewSearchCriteria()
	want.Smaller = maxSize
	if known {
		want.Uid = new(imap.SeqSet)
		want.Uid.AddRange(last.Next, 0) // 0은 끝까지
	} else {
		want.Since = time.Now().Add(-backlog)
	}
	uids, err := c.UidSearch(want)
	if err != nil {
		return err
	}
	var parcels []Parcel
	for some := range slices.Chunk(uids, 50) {
		set := new(imap.SeqSet)
		set.AddNum(some...)
		body := &imap.BodySectionName{Peek: true}
		mails := make(chan *imap.Message, 10)
		done := make(chan error, 1)
		go func() {
			done <- c.UidFetch(set, []imap.FetchItem{imap.FetchUid, imap.FetchInternalDate, body.FetchItem()}, mails)
		}()
		for m := range mails {
			raw := m.GetBody(body)
			if raw == nil || known && m.Uid < last.Next { // "n:*"은 새 메일이 없어도 마지막 메일을 준다
				continue
			}
			found, subject, err := Parse(raw, m.InternalDate)
			if err != nil {
				log.Printf("%s 메일을 읽지 못함: %v", w.Name, err)
			} else if len(found) == 0 && shipping.MatchString(subject) && !returning.MatchString(subject) {
				log.Printf("%s 메일에서 송장을 찾지 못함: %s", w.Name, subject)
			}
			parcels = append(parcels, found...)
		}
		if err := <-done; err != nil {
			return err
		}
	}
	for _, p := range parcels {
		w.Found(p)
	}
	w.Save(box, store.Cursor{Validity: now.UidValidity, Next: now.UidNext})
	return nil
}

// sleep은 ctx가 먼저 끝나면 false를 준다.
func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
