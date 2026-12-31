// Package track은 송장번호로 배송 기록을 조회해 화면의 다섯 단계로 바꾼다.
package track

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/DevooKim/my-delivery/internal/store"
)

// Event는 택배사가 남긴 기록 하나다.
type Event struct {
	Code  string // Delivery Tracker의 TrackEventStatusCode
	Name  string
	Text  string
	Place string
	At    time.Time
}

// Client는 Delivery Tracker의 GraphQL API를 부른다. 직접 띄운 서버와 클라우드가 같은 API를 쓴다.
type Client struct {
	URL string
	Key string // 클라우드를 쓸 때만. "클라이언트 ID:시크릿"

	Ship24 *Ship24 // 해외 택배를 맡길 곳. 없으면 조회하지 않는다
}

const query = `query($carrier:ID!,$number:String!){track(carrierId:$carrier,trackingNumber:$number){events(last:50){edges{node{time description status{code name} location{name}}}}}}`

// Events는 배송 기록을 오래된 것부터 준다. 아직 등록되지 않은 송장도 오류로 온다.
func (c *Client) Events(ctx context.Context, carrier, number string) ([]Event, error) {
	if carrier == Overseas {
		return c.Ship24.Events(ctx, number)
	}
	body, _ := json.Marshal(map[string]any{"query": query, "variables": map[string]string{"carrier": carrier, "number": number}})
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Key != "" {
		req.Header.Set("Authorization", "TRACKQL-API-KEY "+c.Key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var out struct {
		Errors []struct {
			Message    string
			Extensions struct{ Code string }
		}
		Data struct {
			Track *struct {
				Events struct {
					Edges []struct {
						Node struct {
							Time        *time.Time
							Description string
							Status      struct{ Code, Name string }
							Location    *struct{ Name string }
						}
					}
				}
			}
		}
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("조회 서버 응답 %s: %w", res.Status, err)
	}
	if len(out.Errors) > 0 {
		return nil, fmt.Errorf("%s: %s", out.Errors[0].Extensions.Code, out.Errors[0].Message)
	}
	if out.Data.Track == nil {
		return nil, errors.New("조회 결과 없음")
	}
	var events []Event
	for _, e := range out.Data.Track.Events.Edges {
		n := e.Node
		ev := Event{Code: n.Status.Code, Name: n.Status.Name, Text: strings.TrimSpace(n.Description)}
		if n.Time != nil {
			ev.At = n.Time.In(store.KST)
		}
		if n.Location != nil {
			ev.Place = strings.TrimSpace(n.Location.Name)
		}
		events = append(events, ev)
	}
	return events, nil
}

// 송장번호는 몇 년 뒤 다시 쓰인다. 메일보다 이만큼 오래된 기록은 예전 주인의 배송이다.
const reused = 7 * 24 * time.Hour

var (
	// CJ대한통운은 배달 출발 기록에 "(13∼15시)"처럼 적어 준다
	slot = regexp.MustCompile(`(\d{1,2})(?::\d{2}|시)?\s*[~∼～-]\s*(\d{1,2})(?::\d{2}|시)`)
	door = regexp.MustCompile(`문\s?앞|경비실|관리실|택배함|소화전`) // web/static/app.js와 같은 목록
)

// AtDoor는 place가 지점 이름이 아니라 물건을 놓고 간 자리인지 본다.
func AtDoor(place string) bool { return door.MatchString(place) }

// Slot은 글에 적힌 도착 시간대를 "13~15시"로 맞춘다. 없으면 비어 있다.
func Slot(text string) string {
	if m := slot.FindStringSubmatch(text); m != nil {
		return m[1] + "~" + m[2] + "시"
	}
	return ""
}

// 사람이 봐야 하는 기록과 화면에 쓸 말
var alerts = map[string]string{
	"ATTEMPT_FAIL":         "배달하지 못했어요",
	"AVAILABLE_FOR_PICKUP": "찾아갈 수 있어요",
	"EXCEPTION":            "확인이 필요해요",
}

// 조회 서버가 모르고 이름만 넘겨주는 Cainiao 기록. 분류(SC), 간선(LH), 통관(CC), 배달(GTMS, CW)
var cainiao = regexp.MustCompile(`^(?:SC|LH|CC|GTMS|CW)_`)

func stageOf(e Event) (int, bool) {
	// 로젠과 우체국은 집화를 이동 중으로, 한진과 우체국은 물건을 받은 것을 접수로 준다
	if strings.Contains(e.Name, "집하완료") || e.Code == "INFORMATION_RECEIVED" && strings.HasPrefix(e.Name, "접수") {
		return store.PickedUp, true
	}
	switch e.Code {
	case "INFORMATION_RECEIVED":
		return store.Registered, true
	case "AT_PICKUP":
		return store.PickedUp, true
	case "IN_TRANSIT":
		return store.InTransit, true
	case "OUT_FOR_DELIVERY", "ATTEMPT_FAIL", "AVAILABLE_FOR_PICKUP":
		return store.OutForDelivery, true
	case "DELIVERED":
		return store.Delivered, true
	case "UNKNOWN":
		if e.Name == "PU_PICKUP_SUCCESS" {
			return store.PickedUp, true
		}
		return store.InTransit, cainiao.MatchString(e.Name)
	}
	return 0, false
}

// Apply는 조회한 기록으로 d를 고친다. 첫 단계(송장 확인)는 메일에서 온 것이라 그대로 둔다.
func Apply(d *store.Delivery, events []Event) {
	oldest := d.Steps[store.Registered].At.Add(-reused)
	d.Alert, d.Note = "", ""
	for _, e := range events {
		if e.At.Before(oldest) {
			continue
		}
		if e.Code == Depot { // 여기서부터는 한국 송장번호를 넣어 주기를 기다리는 배송이다
			d.Depot, d.Order, d.Carrier, d.Stage = true, d.Number, "", store.Registered
			d.Steps, d.Alert, d.Note = [5]*store.Step{{At: e.At, Place: "배대지"}}, "", ""
			break
		}
		stage, ok := stageOf(e)
		if alert := alerts[e.Code]; alert != "" {
			d.Alert, d.Note = alert, e.Text
		} else if ok {
			d.Alert, d.Note = "", "" // 다시 배달에 나섰거나 배달을 마쳤다
		}
		if !ok || stage == store.Registered {
			continue
		}
		d.Stage = max(d.Stage, stage)
		place := e.Place
		switch stage {
		case store.OutForDelivery:
			d.Slot = Slot(e.Text)
		case store.Delivered:
			if m := door.FindString(e.Text); m != "" {
				place = m
			}
		}
		// 집화는 처음 기록을, 나머지는 가장 최근 기록을 남긴다. 배달 실패가 배달 출발 시각을 덮지 않게 한다
		if d.Steps[stage] == nil || stage != store.PickedUp && d.Alert == "" {
			d.Steps[stage] = &store.Step{At: e.At, Place: place}
		}
	}
	d.Due = due(d)
}

// 일요일에 배달하지 않는 택배사. CJ대한통운, 한진, 롯데는 2026년부터 모두 주 7일 배송이다.
var restsOnSunday = map[string]bool{"kr.epost": true, "kr.logen": true, "kr.kdexp": true, "kr.daesin": true}

// due는 보통 집화 다음 날 도착한다고 보고 도착 예정일을 추정한다. 국제배송은 쇼핑몰이 알려 준 날만 믿는다.
func due(d *store.Delivery) string {
	if d.Stage >= store.OutForDelivery {
		return ""
	}
	if !strings.HasPrefix(d.Carrier, "kr.") {
		return d.Eta
	}
	for _, s := range d.Steps[store.PickedUp:store.OutForDelivery] {
		if s == nil {
			continue
		}
		day := s.At.In(store.KST).AddDate(0, 0, 1)
		if day.Weekday() == time.Sunday && restsOnSunday[d.Carrier] {
			day = day.AddDate(0, 0, 1)
		}
		return day.Format(time.DateOnly)
	}
	return ""
}
