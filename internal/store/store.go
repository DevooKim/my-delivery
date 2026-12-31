// Package store는 앱이 아는 모든 것을 JSON 파일 하나에 둔다.
package store

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/DevooKim/my-delivery/internal/push"
)

// KST는 택배사와 화면이 쓰는 시각이다.
var KST = time.FixedZone("KST", 9*60*60)

// 배송 단계. 화면의 장면 번호와 같다.
const (
	Registered     = iota // 송장 확인
	PickedUp              // 집화
	InTransit             // 이동 중
	OutForDelivery        // 배달 출발
	Delivered             // 배달 완료
)

// Step은 어떤 단계에 언제 어디서 닿았는지다. 만든 뒤에는 고치지 않고 새것으로 바꾼다.
type Step struct {
	At    time.Time `json:"at"`
	Place string    `json:"place"`
}

type Delivery struct {
	Number  string    `json:"number"`  // 송장번호. 아직 모르면 주문번호다. 배송을 구분하는 키로도 쓴다
	Order   string    `json:"order"`   // 주문 메일로 알았을 때의 주문번호. 쿠팡 주문이 나뉘어 오면 둘째부터 -2가 붙는다
	Depot   bool      `json:"depot"`   // 배대지를 거치는 해외 배송이다. Order에 배대지까지 온 해외 송장번호가 있다
	Carrier string    `json:"carrier"` // 조회 서버가 쓰는 택배사 ID. 쿠팡이 직접 배달하거나 송장을 모르면 비어 있다
	Courier string    `json:"courier"`
	Item    string    `json:"item"`
	Items   []string  `json:"items,omitempty"` // 여러 주문이 한 상자에 담겼을 때 그 상품들. Item은 이것을 "첫 상품 외 n개"로 줄인 것이다
	With    []string  `json:"with,omitempty"`  // 같은 상자에 담긴 다른 주문번호
	Shop    string    `json:"shop"`
	Subject string    `json:"subject"`
	Stage   int       `json:"stage"`
	Steps   [5]*Step  `json:"steps"`
	Due     string    `json:"due"`            // 집화일로 추정했거나 쇼핑몰이 약속한 도착 예정일. 2006-01-02
	Eta     string    `json:"eta,omitempty"`  // 알리가 알려 준 도착 예정일. 이날까지 온다. 다른 해외 배송은 어림할 수 없다
	Ride    string    `json:"ride,omitempty"` // 한국까지 ship이나 plane으로 온다. 모르면 비어 있다
	Slot    string    `json:"slot"`           // 택배사나 쿠팡이 알려 준 도착 시간대. 14~16시, 20시 전
	By      time.Time `json:"by,omitzero"`    // 쿠팡이 약속한 도착 시각. 다른 쇼핑몰이면 없다
	Guess   bool      `json:"guess"`          // 쿠팡 주문 화면을 못 봐서 약속으로 짐작한 단계다
	Alert   string    `json:"alert"`          // 배달 실패처럼 사람이 봐야 하는 일
	Note    string    `json:"note"`           // Alert의 자세한 내용
	Checked time.Time `json:"checked"`        // 마지막으로 조회에 성공한 때
}

// Last는 마지막 소식이 있던 때다.
func (d *Delivery) Last() (last time.Time) {
	for _, s := range d.Steps {
		if s != nil && s.At.After(last) {
			last = s.At
		}
	}
	return last
}

type State struct {
	Deliveries []*Delivery         `json:"deliveries"`
	Devices    []push.Subscription `json:"devices"`
	Gmail      string              `json:"gmail"` // 메일을 어디까지 읽었는지(historyId)
	VAPID      string              `json:"vapid"`
}

// Find는 송장번호나 주문번호로 찾는다.
func (s *State) Find(number string) *Delivery {
	for _, d := range s.Deliveries {
		if d.Number == number || d.Order == number || slices.Contains(d.With, number) {
			return d
		}
	}
	return nil
}

type Store struct {
	mu       sync.Mutex
	path     string
	state    State
	watchers map[chan struct{}]bool
}

// Open은 파일이 없으면 빈 상태로 시작한다. 읽을 수 없는 파일은 덮어쓰지 않고 멈춘다.
func Open(path string) (*Store, error) {
	s := &Store{path: path, watchers: map[chan struct{}]bool{}}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &s.state)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return s, nil
}

// View는 잠근 채 f를 부른다. f가 받은 상태를 밖으로 들고 나가면 안 된다.
func (s *Store) View(f func(*State)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.state)
}

// Update는 f로 고친 상태를 파일에 남기고 열려 있는 화면에 알린다.
func (s *Store) Update(f func(*State)) {
	s.mu.Lock()
	f(&s.state)
	// 저장에 실패해도 다음 저장 때 전체가 다시 쓰인다
	if err := s.save(); err != nil {
		log.Printf("상태 저장 실패: %v", err)
	}
	s.mu.Unlock()
	s.Wake()
}

// shortcut: 바뀔 때마다 파일 전체를 다시 쓴다. 배송이 수천 건으로 늘면 SQLite로 옮긴다
func (s *Store) save() error {
	data, err := json.MarshalIndent(s.state, "", " ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.path+".tmp", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(s.path+".tmp", s.path)
}

// Watch는 상태가 바뀔 때마다 신호를 받는 채널을 준다. 밀린 신호는 하나로 합쳐진다.
func (s *Store) Watch() (changed <-chan struct{}, stop func()) {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.watchers[ch] = true
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.watchers, ch)
		s.mu.Unlock()
	}
}

// Wake는 파일에 남기지 않는 변화(메일 확인 시각)를 화면에 알릴 때 쓴다.
func (s *Store) Wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
