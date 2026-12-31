package track

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DevooKim/my-delivery/internal/store"
)

type roundTrip func(body string) (status int, reply string)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	w := httptest.NewRecorder()
	if r.Method != "POST" || r.URL.String() != "https://api.ship24.com/public/v1/trackers/track" || r.Header.Get("Authorization") != "Bearer key" {
		w.WriteHeader(http.StatusTeapot)
		return w.Result(), nil
	}
	status, reply := f(string(body))
	w.WriteHeader(status)
	w.WriteString(reply)
	return w.Result(), nil
}

// 응답의 짜임새는 Ship24 API 명세의 예시와 같다
func TestShip24(t *testing.T) {
	sent := ""
	s := &Ship24{Key: "key", HTTP: &http.Client{Transport: roundTrip(func(body string) (int, string) {
		sent = body
		return 201, `{"data":{"trackings":[{"tracker":{"trackerId":"x","trackingNumber":"HW000000001GB"},"shipment":{"statusMilestone":"in_transit"},"events":[
			{"status":"Item received ","occurrenceDatetime":"2026-12-31T09:10:00","order":3,"location":"Midlands Super Hub","courierCode":"gb-post","statusCode":null,"statusCategory":null,"statusMilestone":"in_transit"},
			{"status":"Collected from sender","occurrenceDatetime":"2026-12-30T17:20:00.000+00:00","order":2,"location":null,"statusCode":"transit_handover","statusCategory":"transit","statusMilestone":"in_transit"},
			{"status":"Sender preparing item","occurrenceDatetime":"2026-12-30","order":1,"location":null,"statusCode":"data_order_created","statusCategory":"data","statusMilestone":"info_received"}]}]}}`
	})}}
	c := &Client{URL: "http://조회 서버를 부르면 안 된다", Ship24: s}
	events, err := c.Events(context.Background(), Overseas, "HW000000001GB")
	if err != nil || len(events) != 3 {
		t.Fatalf("%+v %v", events, err)
	}
	// 보내는 값이 조금이라도 달라지면 Ship24는 다른 배송으로 보고 건수를 또 쓴다
	if sent != `{"courierCode":["gb-post"],"trackingNumber":"HW000000001GB"}` {
		t.Errorf("Royal Mail: %s", sent)
	}
	if s.Events(context.Background(), "1Z999AA10123456784"); sent != `{"trackingNumber":"1Z999AA10123456784"}` {
		t.Errorf("다른 택배사: %s", sent)
	}
	if e := events[1]; e.Code != "AT_PICKUP" || e.Text != "Collected from sender" || !e.At.Equal(at("2026-12-31 02:20")) {
		t.Errorf("집화: %+v", e)
	}
	d := delivery(Overseas, "2026-12-31 02:32")
	if Apply(d, events); d.Stage != store.InTransit || d.Steps[store.InTransit].Place != "Midlands Super Hub" || !d.Steps[store.InTransit].At.Equal(at("2026-12-31 18:10")) || d.Due != "" {
		t.Errorf("이동 중: %+v", d)
	}
}

// 한국 밖에서 배달을 마쳤으면 집이 아니라 배대지다
func TestShip24Depot(t *testing.T) {
	reply := ""
	s := &Ship24{Key: "key", HTTP: &http.Client{Transport: roundTrip(func(string) (int, string) { return 201, reply })}}
	for _, c := range []struct{ to, place, want string }{
		{`"GB"`, "Slough", Depot}, {`null`, "", Depot}, {`"KR"`, "", "DELIVERED"}, {`null`, "SEOUL - KOREA, REPUBLIC OF", "DELIVERED"},
	} {
		reply = `{"data":{"trackings":[{"shipment":{"destinationCountryCode":` + c.to + `},"events":[{"occurrenceDatetime":"2027-01-02T11:00:00Z","location":"` + c.place + `","statusMilestone":"delivered"}]}]}}`
		if events, err := s.Events(context.Background(), "HW000000001GB"); err != nil || len(events) != 1 || events[0].Code != c.want {
			t.Errorf("%+v: %+v %v", c, events, err)
		}
	}
}

func TestShip24Failures(t *testing.T) {
	status, reply := 0, ""
	s := &Ship24{Key: "key", HTTP: &http.Client{Transport: roundTrip(func(string) (int, string) { return status, reply })}}
	for _, c := range []struct {
		status int
		reply  string
		want   error  // 사람에게 따로 알려 줄 오류
		says   string // 기록에 남을 말
	}{
		{400, `{"errors":[{"code":"validation_error","message":"trackingNumber is invalid"}],"data":null}`, ErrRejected, "invalid"},
		{403, `{"message":"No more quota left.","errors":[{"code":"quota_limit_reached","message":"No more quota left."}],"data":null}`, ErrQuota, "quota"},
		{401, `{"message":"invalid","errors":[{"code":"auth_invalid_api_key","message":"The API key seems invalid."}],"data":null}`, nil, "API key"},
		{502, `<html>`, nil, "502"},
	} {
		status, reply = c.status, c.reply
		_, err := s.Events(context.Background(), "HW000000001GB")
		if err == nil || !strings.Contains(err.Error(), c.says) || errors.Is(err, ErrRejected) != (c.want == ErrRejected) || errors.Is(err, ErrQuota) != (c.want == ErrQuota) {
			t.Errorf("%d: %v", c.status, err)
		}
	}
	status, reply = 201, `{"data":{"trackings":[{"shipment":{"statusMilestone":"pending"},"events":[]}]}}`
	if events, err := s.Events(context.Background(), "HW000000001GB"); err != nil || len(events) != 0 {
		t.Errorf("택배사가 아직 모르는 송장은 오류가 아니다: %v %v", events, err)
	}
	if _, err := (&Client{}).Events(context.Background(), Overseas, "HW000000001GB"); err == nil {
		t.Error("키가 없는데 조회한 것으로 봤다")
	}
}
