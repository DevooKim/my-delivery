package track

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/DevooKim/my-delivery/internal/store"
)

// Overseas는 Delivery Tracker가 모르는 해외 택배의 조회 ID다. 택배사는 17TRACK이 번호로 알아낸다.
const Overseas = "17track"

// ErrRejected는 17TRACK이 송장번호를 받지 않았다는 뜻이다.
var ErrRejected = errors.New("17TRACK이 받지 않은 번호")

// Seventeen은 17TRACK으로 조회한다. 송장을 처음 등록할 때 한 건을 쓰고, 등록한 뒤의 조회는 세지 않는다.
type Seventeen struct {
	Key  string
	HTTP *http.Client // 비우면 기본값

	pause time.Duration
}

const (
	notRegistered     = -18019902
	alreadyRegistered = -18019901
	nothingYet        = -18019909
)

type failure struct {
	Code    int
	Message string
}

func (f failure) Error() string { return fmt.Sprintf("17TRACK %d: %s", f.Code, f.Message) }

func is(err error, code int) bool {
	var f failure
	return errors.As(err, &f) && f.Code == code
}

// Events는 배송 기록을 오래된 것부터 준다. 처음 보는 송장이면 등록하고 첫 결과를 잠깐 기다린다.
func (s *Seventeen) Events(ctx context.Context, number string) ([]Event, error) {
	if s == nil {
		return nil, errors.New("17TRACK 키가 없다")
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	events, err := s.info(ctx, number)
	if !is(err, notRegistered) {
		return events, err
	}
	if _, err := s.call(ctx, "register", number); err != nil && !is(err, alreadyRegistered) {
		return nil, err
	}
	for range 3 { // 첫 결과는 보통 몇 초 안에 온다. 늦으면 다음 조회 때 받는다
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(cmp.Or(s.pause, 3*time.Second)):
		}
		if events, err = s.info(ctx, number); err != nil || len(events) > 0 {
			break
		}
	}
	return events, err
}

func (s *Seventeen) info(ctx context.Context, number string) (events []Event, err error) {
	got, err := s.call(ctx, "gettrackinfo", number)
	if err != nil {
		if is(err, nothingYet) {
			err = nil
		}
		return nil, err
	}
	for _, p := range got.Track.Tracking.Providers {
		for _, e := range p.Events {
			ev := Event{Code: codeOf(e.Sub), Text: strings.TrimSpace(e.Description), Place: strings.TrimSpace(e.Location)}
			if at, err := time.Parse(time.RFC3339, e.At); err == nil {
				ev.At = at.In(store.KST)
			}
			events = append(events, ev)
		}
	}
	slices.Reverse(events) // 최근 것부터 온다
	slices.SortStableFunc(events, func(a, b Event) int { return a.At.Compare(b.At) })
	if n := len(events); n > 0 && events[n-1].Code == "UNKNOWN" { // 기록마다 상태가 적혀 있지는 않다
		events[n-1].Code = codeOf(got.Track.Latest.Sub)
	}
	return events, nil
}

var codes = map[string]string{
	"InfoReceived": "INFORMATION_RECEIVED", "InTransit": "IN_TRANSIT", "OutForDelivery": "OUT_FOR_DELIVERY", "Delivered": "DELIVERED",
	"AvailableForPickup": "AVAILABLE_FOR_PICKUP", "DeliveryFailure": "ATTEMPT_FAIL", "Exception": "EXCEPTION",
}

// codeOf는 17TRACK의 상태(InTransit_PickedUp)를 Delivery Tracker의 것으로 바꾼다.
func codeOf(sub string) string {
	if sub == "InTransit_PickedUp" {
		return "AT_PICKUP"
	}
	main, _, _ := strings.Cut(sub, "_")
	return cmp.Or(codes[main], "UNKNOWN")
}

type tracked struct {
	Track struct {
		Latest struct {
			Sub string `json:"sub_status"`
		} `json:"latest_status"`
		Tracking struct {
			Providers []struct {
				Events []struct {
					At          string `json:"time_utc"`
					Sub         string `json:"sub_status"`
					Description string
					Location    string
				}
			}
		}
	} `json:"track_info"`
}

func (s *Seventeen) call(ctx context.Context, path, number string) (*tracked, error) {
	body, _ := json.Marshal([]map[string]string{{"number": number}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.17track.net/track/v2.4/"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("17token", s.Key)
	res, err := cmp.Or(s.HTTP, http.DefaultClient).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var out struct {
		Data struct {
			Accepted []tracked
			Rejected []struct{ Error failure }
			Errors   []failure
		}
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("17TRACK 응답 %s: %w", res.Status, err)
	}
	switch {
	case len(out.Data.Errors) > 0:
		return nil, out.Data.Errors[0]
	case len(out.Data.Rejected) > 0:
		return nil, fmt.Errorf("%w: %w", ErrRejected, out.Data.Rejected[0].Error)
	case len(out.Data.Accepted) == 0:
		return nil, fmt.Errorf("17TRACK 응답 %s에 결과가 없다", res.Status)
	}
	return &out.Data.Accepted[0], nil
}
