package track

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/DevooKim/my-delivery/internal/store"
)

// Overseas는 Delivery Tracker가 모르는 해외 택배의 조회 ID다. 택배사는 Ship24가 번호로 알아낸다.
const Overseas = "overseas"

// Depot은 해외 택배가 한국이 아닌 곳에 배달됐다는 기록이다. 한국에 사는 사람에게는 배대지에 닿았다는 뜻이다.
const Depot = "DEPOT"

var (
	ErrRejected = errors.New("Ship24가 받지 않은 번호")
	ErrQuota    = errors.New("이번 달 Ship24 조회 건수를 다 씀")
)

// Ship24는 해외 택배를 조회한다. 처음 보는 송장만 건수를 쓰고, 같은 송장을 다시 부르면 세지 않는다.
type Ship24 struct {
	Key  string
	HTTP *http.Client // 비우면 기본값
}

var royalMail = regexp.MustCompile(`^[A-Z]{2}\d{9}GB$`)

var milestones = map[string]string{
	"info_received": "INFORMATION_RECEIVED", "in_transit": "IN_TRANSIT", "out_for_delivery": "OUT_FOR_DELIVERY", "delivered": "DELIVERED",
	"available_for_pickup": "AVAILABLE_FOR_PICKUP", "failed_attempt": "ATTEMPT_FAIL", "exception": "EXCEPTION",
}

// Events는 배송 기록을 오래된 것부터 준다. 택배사가 아직 모르는 송장이면 비어 있다.
func (s *Ship24) Events(ctx context.Context, number string) ([]Event, error) {
	if s == nil {
		return nil, errors.New("Ship24 키가 없다")
	}
	ctx, cancel := context.WithTimeout(ctx, 70*time.Second) // 처음 보는 송장은 1분까지 걸린다
	defer cancel()
	in := map[string]any{"trackingNumber": number}
	if royalMail.MatchString(number) {
		in["courierCode"] = []string{"gb-post"} // 이 코드가 없으면 Royal Mail은 찾지 못한다
	}
	body, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.ship24.com/public/v1/trackers/track", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+s.Key)
	res, err := cmp.Or(s.HTTP, http.DefaultClient).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var out struct {
		Errors []struct{ Code, Message string }
		Data   struct {
			Trackings []struct {
				Shipment struct {
					To string `json:"destinationCountryCode"`
				}
				Events []struct {
					Status, Location string
					At               string `json:"occurrenceDatetime"`
					Code             string `json:"statusCode"`
					Milestone        string `json:"statusMilestone"`
				}
			}
		}
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("Ship24 응답 %s: %w", res.Status, err)
	}
	if len(out.Errors) > 0 {
		err := fmt.Errorf("Ship24 %s: %s", out.Errors[0].Code, out.Errors[0].Message)
		switch {
		case out.Errors[0].Code == "quota_limit_reached":
			return nil, fmt.Errorf("%w: %w", ErrQuota, err)
		case res.StatusCode == http.StatusBadRequest:
			return nil, fmt.Errorf("%w: %w", ErrRejected, err)
		}
		return nil, err
	}
	if len(out.Data.Trackings) == 0 {
		return nil, fmt.Errorf("Ship24 응답 %s에 결과가 없다", res.Status)
	}
	var events []Event
	home := out.Data.Trackings[0].Shipment.To == "KR"
	for _, e := range out.Data.Trackings[0].Events {
		code := cmp.Or(milestones[e.Milestone], "UNKNOWN")
		if e.Code == "transit_handover" {
			code = "AT_PICKUP"
		} else if code == "DELIVERED" && !home && !strings.Contains(strings.ToLower(e.Location), "korea") {
			code = Depot
		}
		events = append(events, Event{Code: code, Text: strings.TrimSpace(e.Status), Place: strings.TrimSpace(e.Location), At: occurred(e.At)})
	}
	slices.Reverse(events) // 최근 것부터 온다
	slices.SortStableFunc(events, func(a, b Event) int { return a.At.Compare(b.At) })
	return events, nil
}

// occurred는 기록의 시각을 읽는다. 시간대가 없으면 현지 시각인데, 어디인지 알 수 없어 UTC로 본다.
func occurred(s string) time.Time {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", time.DateOnly} {
		if at, err := time.Parse(layout, s); err == nil {
			return at.In(store.KST)
		}
	}
	return time.Time{}
}
