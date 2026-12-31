package mail

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	every   = time.Minute
	batch   = 50      // 한 번에 읽는 메일. Google은 1분에 100통까지 주는데, 같은 인증을 쓰는 다른 앱의 몫을 남긴다
	maxSize = 4 << 20 // 이보다 큰 메일은 첨부가 있는 메일이라 받지 않는다
)

var (
	errRefused = errors.New("Google이 인증을 거절함")
	errGone    = errors.New("없음")
	errBig     = errors.New("너무 큼")

	client = &http.Client{Timeout: 30 * time.Second}
)

// Refused는 Google 인증을 사람이 다시 받아야 하는 오류인지 본다.
func Refused(err error) bool { return errors.Is(err, errRefused) }

// Gmail은 새 메일을 1분마다 확인한다. 읽기만 해서 메일의 읽음 표시를 바꾸지 않는다.
type Gmail struct {
	File    string        // client_id, client_secret, refresh_token이 든 JSON
	HTTP    *http.Client  // 비우면 기본값
	Load    func() string // 어디까지 읽었는지(historyId). 처음이면 비어 있다
	Save    func(at string)
	Found   func(Parcel)
	Checked func(err error) // 확인할 때마다 부른다. 잘 됐으면 nil

	token   string
	expires time.Time
	queue   []string // 아직 읽지 않은 메일
	at      string   // queue를 다 읽으면 저장할 위치
}

// Run은 ctx가 끝날 때까지 메일을 지켜본다.
func (g *Gmail) Run(ctx context.Context) {
	for {
		err := g.check(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("Gmail: %v", err)
		}
		g.Checked(err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// check는 새 메일을 batch통까지 읽는다. 남거나 실패한 것은 다음에 이어 읽고, 다 읽은 뒤에야 위치를 저장한다.
func (g *Gmail) check(ctx context.Context) error {
	last := g.Load()
	if len(g.queue) == 0 {
		err := errGone
		if last != "" {
			err = g.added(ctx, last)
		}
		if errors.Is(err, errGone) { // 처음이거나, 너무 오래 쉬어서 이어 볼 기록이 없다
			err = g.recent(ctx)
		}
		if err != nil {
			return err
		}
	}
	for range min(batch, len(g.queue)) {
		if err := g.read(ctx, g.queue[0]); err != nil {
			return err
		}
		g.queue = g.queue[1:]
	}
	if len(g.queue) == 0 && g.at != last {
		g.Save(g.at)
	}
	return nil
}

// added는 last 뒤로 온 메일을 queue에 담는다.
func (g *Gmail) added(ctx context.Context, last string) error {
	var queue []string
	q := url.Values{"startHistoryId": {last}, "historyTypes": {"messageAdded"}}
	for {
		var page struct {
			History []struct {
				Added []struct {
					Message struct {
						ID     string   `json:"id"`
						Labels []string `json:"labelIds"`
					} `json:"message"`
				} `json:"messagesAdded"`
			} `json:"history"`
			Next string `json:"nextPageToken"`
			At   string `json:"historyId"`
		}
		if err := g.get(ctx, "history", q, &page); err != nil {
			return err
		}
		for _, h := range page.History {
			for _, a := range h.Added {
				if !slices.ContainsFunc(a.Message.Labels, notIncoming) {
					queue = append(queue, a.Message.ID)
				}
			}
		}
		if page.Next == "" {
			g.queue, g.at = queue, page.At
			return nil
		}
		q.Set("pageToken", page.Next)
	}
}

func notIncoming(label string) bool {
	return label == "SPAM" || label == "TRASH" || label == "SENT" || label == "DRAFT"
}

// recent는 지난 14일의 메일을 오래된 것부터 queue에 담는다. 스팸과 휴지통은 Gmail이 빼고 준다.
func (g *Gmail) recent(ctx context.Context) error {
	var me struct {
		At string `json:"historyId"`
	}
	if err := g.get(ctx, "profile", nil, &me); err != nil { // 목록보다 먼저 물어야 그사이 온 메일을 놓치지 않는다
		return err
	}
	var queue []string
	q := url.Values{"q": {"newer_than:14d -in:sent -in:drafts"}, "maxResults": {"500"}}
	for {
		var page struct {
			Messages []struct {
				ID string `json:"id"`
			} `json:"messages"`
			Next string `json:"nextPageToken"`
		}
		if err := g.get(ctx, "messages", q, &page); err != nil {
			return err
		}
		for _, m := range page.Messages {
			queue = append(queue, m.ID)
		}
		if page.Next == "" {
			slices.Reverse(queue)
			g.queue, g.at = queue, me.At
			return nil
		}
		q.Set("pageToken", page.Next)
	}
}

// read는 메일 한 통에서 송장을 찾는다.
func (g *Gmail) read(ctx context.Context, id string) error {
	var m struct {
		Raw string `json:"raw"`
		At  int64  `json:"internalDate,string"`
	}
	err := g.get(ctx, "messages/"+id, url.Values{"format": {"raw"}}, &m)
	if errors.Is(err, errGone) || errors.Is(err, errBig) { // 그사이 지웠거나, 첨부가 큰 메일
		return nil
	}
	if err != nil {
		return err
	}
	raw := base64.NewDecoder(base64.RawURLEncoding, strings.NewReader(strings.TrimRight(m.Raw, "=")))
	found, subject, err := Parse(raw, time.UnixMilli(m.At))
	if err != nil {
		log.Printf("메일을 읽지 못함: %v", err)
	} else if len(found) == 0 && shipping.MatchString(subject) && !returning.MatchString(subject) {
		log.Printf("메일에서 송장을 찾지 못함: %s", subject)
	}
	for _, p := range found {
		g.Found(p)
	}
	return nil
}

func (g *Gmail) get(ctx context.Context, path string, q url.Values, to any) error {
	if time.Now().After(g.expires) {
		if err := g.authorize(ctx); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://gmail.googleapis.com/gmail/v1/users/me/"+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+g.token)
	err = g.do(req, to)
	if Refused(err) {
		g.expires = time.Time{} // 쓰던 토큰만 끊겼을 수 있으니 다음에는 새로 받는다
	}
	return err
}

// authorize는 한 시간짜리 토큰을 받는다.
func (g *Gmail) authorize(ctx context.Context) error {
	raw, err := os.ReadFile(g.File)
	if err != nil {
		return fmt.Errorf("%w: %w", errRefused, err)
	}
	var c struct {
		ID      string `json:"client_id"`
		Secret  string `json:"client_secret"`
		Refresh string `json:"refresh_token"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("%w: %s: %w", errRefused, g.File, err)
	}
	form := url.Values{"grant_type": {"refresh_token"}, "client_id": {c.ID}, "client_secret": {c.Secret}, "refresh_token": {c.Refresh}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var t struct {
		Token   string `json:"access_token"`
		Seconds int    `json:"expires_in"`
	}
	if err := g.do(req, &t); err != nil {
		return err
	}
	g.token, g.expires = t.Token, time.Now().Add(time.Duration(t.Seconds)*time.Second-time.Minute)
	return nil
}

func (g *Gmail) do(req *http.Request, to any) error {
	res, err := cmp.Or(g.HTTP, client).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxSize+1))
	if err != nil {
		return err
	}
	switch code := res.StatusCode; {
	case code == http.StatusNotFound:
		return errGone
	case (code == 400 || code == 401 || code == 403) && !bytes.Contains(body, []byte("ateLimitExceeded")): // 너무 자주 부른 것도 403이다
		return fmt.Errorf("%w: %s %.300s", errRefused, res.Status, body)
	case code != http.StatusOK:
		return fmt.Errorf("%s %.300s", res.Status, body)
	case len(body) > maxSize:
		return errBig
	}
	return json.Unmarshal(body, to)
}
