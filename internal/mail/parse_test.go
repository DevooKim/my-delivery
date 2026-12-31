package mail

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/korean"

	"github.com/DevooKim/my-delivery/internal/store"
)

// 여기 나오는 송장번호는 검산 숫자가 틀려서 실제로는 있을 수 없는 번호다.
func eml(from, subject, kind, body string) string {
	return fmt.Sprintf("From: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: %s; charset=utf-8\r\n\r\n%s", from, subject, kind, body)
}

func TestParse(t *testing.T) {
	euckr := func(s string) string {
		b, err := korean.EUCKR.NewEncoder().String(s)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString([]byte(b))
	}
	for _, c := range []struct{ name, mail, want string }{
		{"배대지. 실제 출고 메일은 아직 받아 본 적이 없다",
			eml("customerservice@geniezip.com", "국내 배송 안내", "text/html", `<table><tr><td>택배사</td><td>우체국택배</td></tr><tr><td>송장번호</td><td>6000000000000</td></tr></table>`),
			"지니집|지니집 상품|kr.epost|6000000000000"},
		{"머리글 줄과 값 줄이 나뉜 표, 옆 칸에 주문번호",
			eml("29CM <no-reply@29cm.co.kr>", "[29CM] 주문하신 상품이 발송되었습니다", "text/html",
				`<style>.a{color:red}</style><table><tr><th>주문번호</th><th>상품명</th><th>수량</th><th>택배사</th><th>송장번호</th></tr>
				<tr><td>20261231000123</td><td><a href="https://29cm.example/p/1"><b>세라믹</b> 드리퍼 02</a></td><td>1개</td><td>CJ대한통운</td><td>500000000001</td></tr></table>
				<p>고객센터 1588-0000 / 070-0000-0000 사업자등록번호 : 1234567890</p>`),
			"29CM|세라믹 드리퍼 02|kr.cjlogistics|500000000001"},
		{"글자로만 온 메일, 하이픈이 든 번호",
			eml("무신사 <help@musinsa.com>", "상품이 출고되었습니다", "text/plain",
				"상품명 : 러닝 양말 3켤레\r\n배송지 : 서울시 한진아파트 101동\r\n택배사 : 롯데택배\r\n운송장 번호 : 2000-0000-0009\r\n"),
			"무신사|러닝 양말 3켤레|kr.lotte|200000000009"},
		{"상자가 둘로 나뉜 주문",
			eml("오늘의집 <no-reply@ohou.se>", "배송이 시작되었어요", "text/html",
				`<dl><dt>상품명</dt><dd>린넨 커튼</dd><dt>택배사</dt><dd>CJ대한통운</dd><dt>송장번호</dt><dd>500000000001</dd></dl>
				<dl><dt>상품명</dt><dd>커튼봉</dd><dt>택배사</dt><dd>한진택배</dd><dt>송장번호</dt><dd>400000000005</dd></dl>`),
			"오늘의집|린넨 커튼|kr.cjlogistics|500000000001\n오늘의집|커튼봉|kr.hanjin|400000000005"},
		{"번호를 먼저 적는 메일",
			eml("shop <a@shop.kr>", "'키캡 세트' 상품이 발송되었습니다", "text/plain", "송장번호 500000000001 (CJ대한통운), 90000000001 (로젠택배)"),
			"shop|키캡 세트|kr.cjlogistics|500000000001\nshop|키캡 세트|kr.logen|90000000001"},
		{"번호가 조회 링크에만 있고 쇼핑몰 주소로 감싸여 있음",
			eml("<no-reply@mail.kyobobook.co.kr>", "[교보문고] 배송 안내", "text/html",
				`<p>주문상품</p><p>작별하지 않는다</p><p>외국어 사전</p><p>주문상품</p><p>노트</p><a href="https://click.example/r?u=https%3A%2F%2Fwww.cjlogistics.com%2Fko%2Ftool%2Fparcel%2Ftracking%3FgnbInvcNo%3D500000000001">배송조회</a>`),
			"교보문고|작별하지 않는다 외 1개|kr.cjlogistics|500000000001"},
		{"EUC-KR 메일, 상품이 번호 아래에 있음",
			"From: =?euc-kr?B?" + euckr("펫프렌즈") + "?= <a@b.kr>\r\nSubject: =?ks_c_5601-1987?B?" + euckr("상품을 발송했습니다") + "?=\r\nMIME-Version: 1.0\r\n" +
				"Content-Type: text/html; charset=ks_c_5601-1987\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
				euckr("<div>우체국택배&nbsp;&nbsp;등기번호&nbsp;60000 0000 0000</div><div>상품정보</div><div>상품명</div><div>고양이 모래 4포</div>"),
			"펫프렌즈|고양이 모래 4포|kr.epost|6000000000000"},
		// 여기부터 알리까지는 실제로 받은 메일의 짜임새다. 내용은 지어냈다
		{"11번가: 이름을 따옴표 안에 인코딩하고 상품명 앞에 주문일과 주문번호를 적음",
			eml(`"=?euc-kr?B?`+euckr("11번가")+`?=" <a@11st.co.kr>`, "[11번가] 주문하신 상품의 발송준비가 완료되었습니다.", "text/html",
				`<table><tr><td>택배사명</td><td>한진택배</td></tr><tr><td>송장번호</td><td>400000000005</td></tr><tr><td>발송일시</td><td>2026-12-31 10:51:00</td></tr></table>
				<p>주문 상품</p><p>2026-12-31 주문번호 20261231000000001</p><p>보리차, 10g, 30개입</p><p>선택옵션:티백</p><p>9,900(1개)</p>`),
			"11번가|보리차, 10g, 30개입|kr.hanjin|400000000005"},
		{"카페24: 고객 번호가 송장번호처럼 생김",
			eml("옷가게 <a@cafe24shop.com>", "[옷가게] 1234567890@k 고객님 상품이 발송되었습니다.", "text/html",
				`<table><tr><th>주문자</th></tr><tr><td>1234567890@k(홍길동)</td></tr></table><p>배송 상품 정보</p>
				<table><tr><th>상품명</th><th>수량</th><th>주문처리상태</th><th>배송사</th></tr>
				<tr><td>반팔 티셔츠<br>[SIZE: M]</td><td>1</td><td>배송중</td><td>CJ대한통운<br><a href="#">500000000001</a></td></tr></table><p>배송상황은 송장번호를 클릭하세요.</p>`),
			"옷가게|반팔 티셔츠|kr.cjlogistics|500000000001"},
		{"식스샵: 송장이라는 말 없이 택배사 옆 괄호에 번호만 적음",
			eml("가방가게 <a@sixshop.com>", "[가방가게] 홍길동님, 주문하신 상품의 배송이 시작되었습니다.", "text/html",
				`<p>택배사</p><p>한진택배 (400000000005)</p><p>주문 번호</p><p>A1B2C3D4E5F6</p><p>배송 상품</p><p>캔버스 가방, 검정</p>`),
			"가방가게|캔버스 가방, 검정|kr.hanjin|400000000005"},
		{"송장이라는 말이 없고 번호가 조회 링크로 걸려 있음",
			eml("cs <cs@record.example>", "[음반가게] 주문하신 상품이 발송되었습니다.", "text/html",
				`<table><tr><th>주문번호</th><th>상품명</th><th>수량</th><th>배송정보</th></tr>
				<tr><td>2612310000000001</td><td>한정판 LP</td><td>1</td><td>CJ대한통운<br><a href="https://trace.cjlogistics.com/next/tracking.html?wblNo=500000000001">500000000001</a></td></tr></table>`),
			"음반가게|한정판 LP|kr.cjlogistics|500000000001"},
		{"알리: 택배사 없이 제목에만 번호를 적음",
			eml("AliExpress <a@notice.aliexpress.com>", "송장번호 990000000001: 도착국 국가/지역 도착", "text/html", `<p>배송 상품 상세</p><p>.</p><p>접이식 책상 조명 ...</p><p>White</p><p>x2</p>`),
			"AliExpress|접이식 책상 조명|cn.cainiao.global|990000000001"},
		{"알리: 우편 형식의 번호",
			eml("AliExpress <a@notice.aliexpress.com>", "운송장 번호 RR000000001CN: 배송 완료", "text/plain", ""),
			"AliExpress|AliExpress 상품|cn.cainiao.global|RR000000001CN"},
		{"알리: 아직 주문번호만 있음. 상품이 배송 추적 단추 다음에 오고, 옵션이 없는 상품도 있음",
			eml("AliExpress <a@notice.aliexpress.com>", "1120000000000001 주문 건: 상품 발송 완료", "text/html",
				`<p>1120000000000001 주문 건이 발송되었습니다.</p><p>.</p><p>배송 추적</p><p>접이식 책상 조명, 침실용 ...</p><p>Large - White</p><p>x2</p><p>멀티탭</p><p>x1</p><p>총주문</p><p>₩9,702</p><p>주문 세부정보 보기</p>`),
			"AliExpress|접이식 책상 조명, 침실용 외 1개||1120000000000001"},
		{"알리: 상품을 적지 않음",
			eml("AliExpress <a@notice.aliexpress.com>", "1120000000000001 주문 건: 상품 발송 완료", "text/plain", "1120000000000001 주문 건이 발송되었습니다."),
			"AliExpress|AliExpress 상품||1120000000000001"},
		{"알리: 택배사가 받아 간 것을 수거라고 적고, 보낸 사람 이름이 쇼핑몰이 아님",
			eml("transaction <a@notice.aliexpress.com>", "1120000000000001 주문 건: 배송업체 수거 완료", "text/html",
				`<a href="https://www.aliexpress.com/ssr/1/x?a=1&amp;o_ids=1120000000000001">배송 현황 보기</a><p>.</p><p>배송 상품 상세</p><p>.</p><p>접이식 책상 조명 ...</p><p>White</p><p>x1</p>`),
			"AliExpress|접이식 책상 조명||1120000000000001"},
		{"알리: 배송이 아니라 문의 답변", eml("AliExpress <a@notice.aliexpress.com>", "AliExpress 문의에 대한 후속 조치 1120000000000001 외 2건", "text/plain", ""), ""},
		{"알리: 환불", eml("AliExpress <a@notice.aliexpress.com>", "1120000000000001 주문 건: 발송 전 환불 완료", "text/plain", ""), ""},

		{"표의 줄마다 열 자리 주문번호가 있음",
			eml("shop <a@shop.kr>", "발송 안내", "text/html",
				`<table><tr><th>주문번호</th><th>상품명</th><th>택배사</th><th>송장번호</th></tr>
				<tr><td>1234567890</td><td>양말</td><td>CJ대한통운</td><td>500000000001</td></tr>
				<tr><td>1234567891</td><td>모자</td><td>한진택배</td><td>400000000005</td></tr></table>`),
			"shop|양말|kr.cjlogistics|500000000001\nshop|shop 상품|kr.hanjin|400000000005"},
		{"한 택배사로 나눠 보낸 상자 둘",
			eml("shop <a@shop.kr>", "발송 안내", "text/plain", "주문상품 : 책장\n롯데택배 200000000009, 200000000001"),
			"shop|책장|kr.lotte|200000000009\nshop|shop 상품|kr.lotte|200000000001"},
		{"주문 확인 메일의 표: 열 자리 주문번호 옆에 택배사 이름",
			eml("shop <a@shop.kr>", "주문이 완료되었습니다", "text/html",
				`<table><tr><th>주문번호</th><th>상품명</th><th>배송방법</th></tr><tr><td>1234567890</td><td>양말</td><td>CJ대한통운</td></tr></table>`), ""},
		{"상품 이름을 알 수 없음",
			eml("29CM <no-reply@29cm.co.kr>", "배송 안내", "text/plain", "CJ대한통운 송장번호 500000000001"),
			"29CM|29CM 상품|kr.cjlogistics|500000000001"},
		{"반품 회수 메일은 받을 배송이 아님",
			eml("29CM <no-reply@29cm.co.kr>", "반품 상품을 수거합니다", "text/plain", "CJ대한통운 송장번호 500000000001"), ""},
		{"주문 확인 메일의 주문번호와 전화번호",
			eml("shop <a@shop.kr>", "주문이 완료되었습니다", "text/plain",
				"주문번호 : 500000000001\n연락처 01000000000\nCJ대한통운으로 발송하고 송장번호를 알려드릴게요\n결제번호 1234-5678-9012-3456"), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			at := time.Now()
			parcels, _, err := Parse(strings.NewReader(c.mail), at)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range parcels {
				got = append(got, strings.Join([]string{p.Shop, p.Item, p.Carrier, p.Number}, "|"))
				if p.At != at || p.Subject == "" || p.Courier == "" {
					t.Errorf("빠진 값: %+v", p)
				}
			}
			if s := strings.Join(got, "\n"); s != c.want {
				t.Errorf("찾은 송장\n%s\n기대한 송장\n%s", s, c.want)
			}
		})
	}
}

// 주문번호만 알던 배송에 송장번호를 채우려면 송장 메일에서도 주문번호를 알아야 한다
func TestAliExpressWaybillKnowsItsOrder(t *testing.T) {
	parcels, _, err := Parse(strings.NewReader(eml("AliExpress <a@notice.aliexpress.com>", "송장번호 990000000001: 도착국 국가/지역 도착", "text/html",
		`<a href="https://www.aliexpress.com/ssr/1/x?a=1&amp;o_ids=1120000000000001%2C1120000000000002&amp;b=2">배송 현황 보기</a>`)), time.Now())
	if err != nil || len(parcels) != 1 || parcels[0].Number != "990000000001" || parcels[0].Order != "1120000000000001" {
		t.Errorf("%+v %v", parcels, err)
	}
}

func TestOverseas(t *testing.T) {
	// 실제로 받은 Shopify 발송 메일의 짜임새다. 내용은 지어냈다
	shipped := func(subject, line string) string {
		return eml("Toy Shop <hello@toyshop.example>", subject, "text/html", `<h2>Your order is on the way</h2><p><a href="https://toyshop.example/_t/c/v3/x">View your order</a></p>
			<p>`+line+`</p><h3>Items in this shipment</h3><table><tr><td><span>Toy Car&nbsp;×&nbsp;1</span><br/></td></tr><tr><td><span>Toy Boat&nbsp;×&nbsp;2</span></td></tr></table>`)
	}
	for _, c := range []struct{ name, mail, want string }{
		{"택배사를 적음", shipped("A shipment from order TS1001 is on the way", `Royal Mail tracking number: <a href="https://toyshop.example/_t/c/v3/y">HW000000001GB</a>`), "overseas|Royal Mail|HW000000001GB|Toy Car 외 1개|Toy Shop"},
		{"택배사를 모름", shipped("Your order has shipped", `Your tracking number: 1z999aa10123456784`), "overseas|해외 택배|1Z999AA10123456784|Toy Car 외 1개|Toy Shop"},
		{"글과 HTML이 함께 옴", eml("Toy Shop <hello@toyshop.example>", "A shipment from order TS1001 is on the way", `multipart/alternative; boundary="b"`,
			"--b\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nRoyal Mail tracking number: HW000000001GB\r\nToy Car × 1\r\nToy Boat × 2\r\n"+
				"--b\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>Royal Mail tracking number: <a>HW000000001GB</a></p><p>Toy Car&nbsp;×&nbsp;1</p><p>Toy Boat&nbsp;×&nbsp;2</p>\r\n--b--\r\n"),
			"overseas|Royal Mail|HW000000001GB|Toy Car 외 1개|Toy Shop"},
		{"번호가 없음", shipped("Your order has shipped", `Tracking number: available-soon`), ""},
		{"반품", shipped("Your return is on the way", `Royal Mail tracking number: HW000000001GB`), ""},
	} {
		parcels, _, err := Parse(strings.NewReader(c.mail), time.Now())
		got := ""
		for _, p := range parcels {
			got += strings.Join([]string{p.Carrier, p.Courier, p.Number, p.Item, p.Shop}, "|")
		}
		if err != nil || got != c.want {
			t.Errorf("%s: %q %v, 기대 %q", c.name, got, err, c.want)
		}
	}
}

func TestOrderWithoutWaybill(t *testing.T) {
	for _, c := range []struct{ name, mail, want string }{
		{"29CM", eml("29CM <no-reply@29cm.co.kr>", "[29CM] 감사합니다. 주문이 정상적으로 완료 되었습니다.", "text/html",
			`<p>주문번호 <b>ORD20261231-0000001</b></p><p>주문내역</p><p>린넨 셔츠 [Navy]</p><p>옵션 : [SIZE]M</p><p>수량 : 1</p><p>30,000원</p><p>양말</p><p>옵션 : [SIZE]ONE</p><p>수량 : 1</p><p>5,000원</p><p>배송지 정보</p>`),
			"29CM|ORD20261231-0000001|린넨 셔츠 [Navy] 외 1개"},
		{"네이버페이", eml("네이버페이 <a@navercorp.com>", "[네이버페이] 결제하신 내역을 안내해드립니다.", "text/html",
			`<p>주문번호</p><p>2026123100000001</p><p>배송정보</p><p>배송지</p><p>주문상품</p><p>유리컵</p><p>옵션 : 색상: 투명</p>`),
			"네이버페이|2026123100000001|유리컵"},
		{"무신사", eml("MUSINSA <mail@mail.musinsa.com>", "[무신사] 무신사 주문 확인 메일입니다.", "text/html",
			`<p>주문번호</p><p>202612310000000001</p><b>[브랜드/일반]</b><p>린넨 셔츠</p><p>옵션 : M</p><p>수량: 1개</p><b>[브랜드/일반]</b><p>와이드 팬츠</p><p>옵션 : L</p><p>수량: 1개</p>`),
			"무신사|202612310000000001|린넨 셔츠 외 1개"},
		{"무신사 환불", eml("MUSINSA <mail@mail.musinsa.com>", "[무신사] 무신사 환불 확인 메일입니다.", "text/html",
			`<p>주문번호</p><p>202612310000000001</p><b>[브랜드/일반]</b><p>린넨 셔츠</p><p>옵션 : M</p><p>수량: 1개</p>`), ""},
		{"배송이 없는 결제", eml("네이버페이 <a@navercorp.com>", "[네이버페이] 결제하신 내역을 안내해드립니다.", "text/html",
			`<p>결제번호</p><p>20261231NP0000000001</p><p>주문상품</p><p>이용권</p><p>옵션 : 없음</p>`), ""},
		{"취소", eml("네이버페이 <a@navercorp.com>", "[네이버페이] 취소하신 내역을 안내해드립니다.", "text/html",
			`<p>주문번호</p><p>2026123100000001</p><p>배송지</p><p>유리컵</p><p>옵션 : 없음</p>`), ""},
	} {
		parcels, _, err := Parse(strings.NewReader(c.mail), time.Now())
		got := ""
		if len(parcels) == 1 {
			p := parcels[0]
			got = p.Courier + "|" + p.Number + "|" + p.Item
			if p.Carrier != "" || !p.By.IsZero() {
				t.Errorf("%s: %+v", c.name, p)
			}
		}
		if err != nil || got != c.want || len(parcels) > 1 {
			t.Errorf("%s: %q %v, 기대 %q", c.name, got, err, c.want)
		}
	}
}

func TestRead(t *testing.T) {
	for text, want := range map[string]string{
		"500000000001":       "|500000000001",
		" 5000 0000 0001 ":   "|500000000001",
		"600-0000-000000":    "|6000000000000",
		"rr000000001cn":      "cn.cainiao.global|RR000000001CN",
		"hw 0000 0000 1gb":   "overseas|HW000000001GB",
		"1Z999AA10123456784": "overseas|1Z999AA10123456784",
		"Royal Mail tracking number: HW000000001GB": "overseas|HW000000001GB",
		"송장번호: 5000-0000-0001":                      "|500000000001",
		"[한진택배] 홍길동님, 상품이 발송되었습니다.\n▶ 상품명 : 양말\n▶ 송장번호 : 400000000005\n▶ 문의 1588-0011": "kr.hanjin|400000000005",
		"내일 도착해요": "|",
		"12345":   "|",
	} {
		if p := Read(text); p.Carrier+"|"+p.Number != want {
			t.Errorf("%q: %s|%s, 기대 %s", text, p.Carrier, p.Number, want)
		}
	}
	if got := Choices("500000000001"); len(got) < 3 || got[0].Name != "CJ대한통운" {
		t.Errorf("열두 자리: %+v", got)
	}
}

func TestCoupang(t *testing.T) {
	box := func(kind, promise string, items ...string) string {
		s := "<p>" + kind + " 상품</p><p>" + promise + `</p><a href="https://track.example/L0/https:%2F%2Flink.coupang.com%2Fre%2FMYORDERDETAIL%3FpageKey=1000000000001/1/a">구매 상세정보 확인 &gt;</a>
			<table><tr><td>쿠팡가</td><td>수량</td><td>구매금액</td><td>판매자</td></tr>`
		for _, it := range items {
			s += "<tr><td>" + it + "</td><td>1,000원</td><td>2</td><td>2,000원</td><td>쿠팡(주)</td></tr>"
		}
		return s + "</table>"
	}
	ordered := time.Date(2026, 12, 31, 21, 0, 0, 0, store.KST)
	for _, c := range []struct{ body, want string }{
		{box("로켓배송", "오늘(목) 12/31 도착", "보리차, 1개"), "쿠팡 로켓배송|1000000000001|보리차, 1개|2026-12-31 23:59|"},
		{box("로켓배송", "내일(금) 1/1 새벽 7시 전 도착 보장", "보리차, 1개", "과자, 2개"), "쿠팡 로켓배송|1000000000001|보리차, 1개 외 1개|2027-01-01 07:00|7시 전"},
		{box("로켓배송", "내일(금) 1/1 오후 8시 전 도착 보장", "보리차") + box("로켓직구", "수요일 1/6 도착", "과자"),
			"쿠팡 로켓배송|1000000000001|보리차|2027-01-01 20:00|20시 전\n쿠팡 로켓직구|1000000000001-2|과자|2027-01-06 23:59|"},
		{"<p>와우 멤버십 월회비가 결제되었습니다</p>", ""},
	} {
		parcels, _, err := Parse(strings.NewReader(eml("쿠팡 <noreply@e.coupang.com>", "[쿠팡] 홍*동님 주문하신 내역을 확인해주세요.", "text/html", c.body)), ordered)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, p := range parcels {
			got = append(got, strings.Join([]string{p.Courier, p.Number, p.Item, p.By.Format("2006-01-02 15:04"), p.Slot}, "|"))
			if p.Carrier != "" || p.Shop != "쿠팡" {
				t.Errorf("%+v", p)
			}
		}
		if s := strings.Join(got, "\n"); s != c.want {
			t.Errorf("찾은 배송\n%s\n기대한 배송\n%s", s, c.want)
		}
	}
}
