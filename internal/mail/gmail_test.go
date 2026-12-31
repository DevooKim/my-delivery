package mail

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeGmail은 앱이 부르는 만큼만 흉내 낸 Gmail이다. i번째 메일이 오면 historyId가 100+i가 된다.
// 읽는 요청만 받으므로, 앱이 메일을 고치려 하면 오류가 난다.
type fakeGmail struct {
	mails   []fakeMail
	forgot  int            // 이보다 앞선 historyId는 잊었다
	fail    map[string]int // 이 메일을 달라고 하면 줄 오류
	read    []string       // 준 메일
	tokens  int            // 내준 토큰
	revoked int            // 여기까지의 토큰은 끊겼다
}

type fakeMail struct {
	label, raw string
	at         time.Time
}

func (f *fakeGmail) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	refuse := func(code int, reason string) { w.WriteHeader(code); fmt.Fprintf(w, `{"error":%q}`, reason) }
	// 두 건씩 나눠 준다
	page := func(all []any) (part []any, next string) {
		from, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
		if to := from + 2; to < len(all) {
			return all[from:to], strconv.Itoa(to)
		}
		return all[from:], ""
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST oauth2.googleapis.com/token", func(_ http.ResponseWriter, r *http.Request) {
		if r.FormValue("grant_type") != "refresh_token" || r.FormValue("client_id") != "id" || r.FormValue("client_secret") != "secret" || r.FormValue("refresh_token") != "refresh" {
			refuse(400, "invalid_grant")
			return
		}
		f.tokens++
		reply(map[string]any{"access_token": strconv.Itoa(f.tokens), "expires_in": 3600})
	})
	gmail := func(path string, h func()) {
		mux.HandleFunc("GET gmail.googleapis.com/gmail/v1/users/me/"+path, func(_ http.ResponseWriter, r *http.Request) {
			if n, _ := strconv.Atoi(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")); n <= f.revoked {
				refuse(401, "UNAUTHENTICATED")
				return
			}
			h()
		})
	}
	gmail("profile", func() { reply(map[string]any{"historyId": strconv.Itoa(100 + len(f.mails))}) })
	gmail("messages", func() {
		var all []any
		for i, m := range slices.Backward(f.mails) {
			if m.label == "INBOX" && time.Since(m.at) < 14*24*time.Hour && strings.Contains(r.URL.Query().Get("q"), "newer_than:14d") {
				all = append(all, map[string]string{"id": strconv.Itoa(i)})
			}
		}
		part, next := page(all)
		reply(map[string]any{"messages": part, "nextPageToken": next})
	})
	gmail("history", func() {
		start, _ := strconv.Atoi(r.URL.Query().Get("startHistoryId"))
		if start < f.forgot {
			refuse(404, "notFound")
			return
		}
		var all []any
		for i, m := range f.mails[start-100:] {
			all = append(all, map[string]any{"messagesAdded": []any{map[string]any{"message": map[string]any{"id": strconv.Itoa(start - 100 + i), "labelIds": []string{"UNREAD", m.label}}}}})
		}
		part, next := page(all)
		reply(map[string]any{"history": part, "nextPageToken": next, "historyId": strconv.Itoa(100 + len(f.mails))})
	})
	gmail("messages/{id}", func() {
		id := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		if code := f.fail[id]; code != 0 {
			refuse(code, "userRateLimitExceeded")
			return
		}
		f.read = append(f.read, id)
		i, _ := strconv.Atoi(id)
		reply(map[string]string{"raw": base64.URLEncoding.EncodeToString([]byte(f.mails[i].raw)), "internalDate": strconv.FormatInt(f.mails[i].at.UnixMilli(), 10)})
	})
	mux.ServeHTTP(w, r)
	return w.Result(), nil
}

func TestGmailReadsOnlyNewMail(t *testing.T) {
	f := &fakeGmail{fail: map[string]int{}}
	send := func(label, number string, at time.Time) {
		f.mails = append(f.mails, fakeMail{label, eml("shop <a@shop.kr>", "발송 안내", "text/plain", "CJ대한통운 송장번호 "+number), at})
	}
	credentials := func(refresh string) string {
		file := filepath.Join(t.TempDir(), "gmail.json")
		if err := os.WriteFile(file, []byte(`{"client_id":"id","client_secret":"secret","refresh_token":"`+refresh+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	var saved string
	var found []string
	g := Gmail{
		File: credentials("revoked"), HTTP: &http.Client{Transport: f},
		Load: func() string { return saved }, Save: func(at string) { saved = at },
		Found: func(p Parcel) { found = append(found, p.Number) },
	}
	check := func(want ...string) error {
		t.Helper()
		found = nil
		err := g.check(t.Context())
		if !slices.Equal(found, want) {
			t.Errorf("찾은 송장 %v, 기대한 송장 %v (%v)", found, want, err)
		}
		return err
	}
	ok := func(want ...string) {
		t.Helper()
		if err := check(want...); err != nil {
			t.Error(err)
		}
	}

	send("INBOX", "500000000009", time.Now().Add(-60*24*time.Hour)) // 거슬러 읽는 기간보다 오래됨
	send("INBOX", "500000000001", time.Now().Add(-50*time.Hour))
	send("SPAM", "500000000002", time.Now())
	send("INBOX", "500000000003", time.Now().Add(-40*time.Hour))
	send("INBOX", "500000000004", time.Now().Add(-30*time.Hour))
	if err := check(); !Refused(err) || saved != "" {
		t.Errorf("끊긴 인증을 알아보지 못했다: %v", err)
	}
	g.File = filepath.Join(t.TempDir(), "없음.json")
	if err := check(); !Refused(err) {
		t.Errorf("인증 파일이 없는데 연결 문제로 봤다: %v", err)
	}
	g.File = credentials("refresh")
	ok("500000000001", "500000000003", "500000000004") // 오래된 것부터
	ok()

	send("DRAFT", "500000000005", time.Now())
	send("INBOX", "500000000006", time.Now())
	send("SENT", "500000000007", time.Now())
	send("SPAM", "500000000008", time.Now())
	f.read = nil
	ok("500000000006")
	if len(f.read) != 1 || f.tokens != 1 {
		t.Errorf("새로 받은 메일만 읽어야 하는데 %v를 읽었다. 토큰은 %d번 받았다", f.read, f.tokens)
	}

	// 도중에 막히면 그 메일부터 이어 읽는다
	before := saved
	send("INBOX", "500000000010", time.Now())
	send("INBOX", "500000000011", time.Now())
	f.fail["10"] = 403
	if err := check("500000000010"); err == nil || Refused(err) || saved != before {
		t.Errorf("너무 자주 불러서 막힌 것을 끊긴 인증으로 봤거나, 읽지 못한 메일을 지나쳤다: %v", err)
	}
	delete(f.fail, "10")
	ok("500000000011")

	// 그사이 지운 메일과 첨부가 큰 메일은 건너뛴다
	send("INBOX", "500000000012", time.Now())
	send("INBOX", "500000000013", time.Now())
	send("INBOX", "500000000014", time.Now())
	f.fail["11"] = 404
	f.mails[12].raw += strings.Repeat("a", maxSize)
	ok("500000000014")

	// 한꺼번에 많이 오면 나눠 읽고, 다 읽어야 위치를 저장한다
	before, f.read = saved, nil
	for range batch + 5 {
		send("INBOX", "", time.Now())
	}
	if ok(); len(f.read) != batch || saved != before {
		t.Errorf("%d통을 읽고 위치를 %s로 저장했다", len(f.read), saved)
	}
	if ok(); len(f.read) != batch+5 || saved == before {
		t.Errorf("%d통을 읽고 위치를 %s로 저장했다", len(f.read), saved)
	}

	// 쓰던 토큰이 끊기면 다음에 새로 받는다
	send("INBOX", "500000000015", time.Now())
	f.revoked = f.tokens
	if err := check(); !Refused(err) {
		t.Errorf("끊긴 토큰을 알아보지 못했다: %v", err)
	}
	ok("500000000015")

	// 너무 오래 쉬어서 이어 볼 기록이 없으면 다시 거슬러 읽는다
	f.mails, f.forgot = f.mails[:5], 1000
	ok("500000000001", "500000000003", "500000000004")
}
