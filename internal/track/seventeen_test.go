package track

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DevooKim/my-delivery/internal/store"
)

type roundTrip func(path string, number string) (status int, reply string)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	var in []struct{ Number string }
	json.NewDecoder(r.Body).Decode(&in)
	w := httptest.NewRecorder()
	if r.Method != "POST" || r.URL.Host != "api.17track.net" || r.Header.Get("17token") != "key" || len(in) != 1 {
		w.WriteHeader(http.StatusBadRequest)
		return w.Result(), nil
	}
	status, reply := f(strings.TrimPrefix(r.URL.Path, "/track/v2.4/"), in[0].Number)
	w.WriteHeader(status)
	w.WriteString(reply)
	return w.Result(), nil
}

func rejected(code, message string) string {
	return `{"code":0,"data":{"accepted":[],"rejected":[{"number":"HW000000001GB","error":{"code":` + code + `,"message":"` + message + `"}}]}}`
}

// 응답의 짜임새는 17TRACK 문서(v2.4 gettrackinfo)의 예시와 같다
const parcel = `{"code":0,"data":{"accepted":[{"number":"HW000000001GB","carrier":11031,"track_info":{
	"latest_status":{"status":"InTransit","sub_status":"InTransit_Other","sub_status_descr":null},
	"tracking":{"providers_hash":1,"providers":[{"provider":{"key":11031,"name":"Royal Mail"},"events":[
		{"time_iso":"2026-12-31T09:10:00+00:00","time_utc":"2026-12-31T09:10:00Z","description":"Item received","location":"Midlands Super Hub","stage":null,"sub_status":null},
		{"time_iso":"2026-12-30T17:20:00+00:00","time_utc":"2026-12-30T17:20:00Z","description":"Collected from sender ","location":null,"stage":"PickedUp","sub_status":"InTransit_PickedUp"},
		{"time_iso":null,"time_utc":null,"description":"Sender preparing item","location":null,"stage":"InfoReceived","sub_status":"InfoReceived"}]}]}}}],"rejected":[]}}`

func TestSeventeen(t *testing.T) {
	var calls []string
	replies := map[string][]string{
		"gettrackinfo": {rejected("-18019902", "not registered yet"), rejected("-18019909", "No tracking info at the moment."), parcel},
		"register":     {`{"code":0,"data":{"accepted":[{"origin":1,"number":"HW000000001GB","carrier":11031}],"rejected":[]}}`},
	}
	s := &Seventeen{Key: "key", pause: time.Millisecond, HTTP: &http.Client{Transport: roundTrip(func(path, number string) (int, string) {
		if number != "HW000000001GB" {
			t.Errorf("번호 %s", number)
		}
		calls = append(calls, path)
		reply := replies[path][0]
		if len(replies[path]) > 1 {
			replies[path] = replies[path][1:]
		}
		return 200, reply
	})}}
	c := &Client{URL: "http://조회 서버를 부르면 안 된다", Seventeen: s}
	events, err := c.Events(context.Background(), Overseas, "HW000000001GB")
	if err != nil || len(events) != 3 || !slices.Equal(calls, []string{"gettrackinfo", "register", "gettrackinfo", "gettrackinfo"}) {
		t.Fatalf("%v %+v %v", calls, events, err)
	}
	if e := events[1]; e.Code != "AT_PICKUP" || e.Text != "Collected from sender" || !e.At.Equal(at("2026-12-31 02:20")) {
		t.Errorf("집화: %+v", e)
	}
	d := delivery(Overseas, "2026-12-31 02:32")
	if Apply(d, events); d.Stage != store.InTransit || d.Steps[store.InTransit].Place != "Midlands Super Hub" || d.Due != "" {
		t.Errorf("상태가 적히지 않은 마지막 기록은 전체 상태로 본다: %+v", d)
	}
	calls = nil
	if c.Events(context.Background(), Overseas, "HW000000001GB"); !slices.Equal(calls, []string{"gettrackinfo"}) {
		t.Errorf("등록한 송장을 다시 등록하면 무료 건수가 준다: %v", calls)
	}
}

func TestSeventeenFailures(t *testing.T) {
	status, info, register := 200, rejected("-18019902", "not registered yet"), ""
	s := &Seventeen{Key: "key", pause: time.Millisecond, HTTP: &http.Client{Transport: roundTrip(func(path, _ string) (int, string) {
		if path == "register" {
			return status, register
		}
		return status, info
	})}}
	register = rejected("-18019903", "Carrier cannot be detected.")
	if _, err := s.Events(context.Background(), "HW000000001GB"); !errors.Is(err, ErrRejected) {
		t.Errorf("모르는 번호: %v", err)
	}
	status, info = 401, `{"code":401,"data":{"errors":[{"code":-18010002,"message":"Access token is invalid."}]}}`
	if _, err := s.Events(context.Background(), "HW000000001GB"); err == nil || errors.Is(err, ErrRejected) || !strings.Contains(err.Error(), "Access token") {
		t.Errorf("틀린 키를 번호 문제로 봤다: %v", err)
	}
	status, info = 502, "<html>"
	if _, err := s.Events(context.Background(), "HW000000001GB"); err == nil {
		t.Error("깨진 응답을 놓쳤다")
	}
	if _, err := (&Client{}).Events(context.Background(), Overseas, "HW000000001GB"); err == nil {
		t.Error("키가 없는데 조회한 것으로 봤다")
	}
}
