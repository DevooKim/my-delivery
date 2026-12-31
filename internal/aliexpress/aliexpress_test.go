package aliexpress

import (
	"encoding/json"
	"strings"
	"testing"
)

// 값의 짜임새와 문구는 실제 화면에서 받은 것이고, 번호는 지어냈다
func TestOrders(t *testing.T) {
	var p page
	err := json.Unmarshal([]byte(`{"orders":{
		"1120000000000001":{"waybill":"990000000001","eta":1799211066441,"events":"[{\"trackingDetailDesc\":\"출발국 물류센터에서 출발\",\"latestNodeResourceInfoDTO\":{\"resourceRichTextList\":[\"1 월 01일,07:00까지 공항에 도착할 확률 84.4%\"]}}]"},
		"1120000000000002":{"waybill":"990000000002","eta":1799211066441,"events":"[{\"trackingDetailDesc\":\"선박 출항\"}]"},
		"1120000000000003":{"waybill":"","eta":0,"events":"[]"}}}`), &p)
	if err != nil {
		t.Fatal(err)
	}
	orders, err := p.orders()
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]Order{
		"1120000000000001": {"990000000001", "2027-01-06", "plane"},
		"1120000000000002": {"990000000002", "2027-01-06", "ship"},
		"1120000000000003": {},
	} {
		if orders[id] != want {
			t.Errorf("%s: %+v, 기대 %+v", id, orders[id], want)
		}
	}
	if _, err := (page{Error: "FAIL_BIZ_ORDER_NOT_EXIST"}).orders(); err == nil || !strings.Contains(err.Error(), "ORDER_NOT_EXIST") {
		t.Errorf("읽지 못한 주문: %v", err)
	}
}
