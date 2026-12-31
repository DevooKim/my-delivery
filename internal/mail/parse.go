// Package mail은 메일함을 지켜보다가 받을 배송을 찾는다.
package mail

import (
	"cmp"
	"fmt"
	"io"
	"mime"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/charset" // 가져오기만 해도 EUC-KR 본문을 읽는다
	"github.com/emersion/go-message/mail"
	"golang.org/x/net/html"

	"github.com/DevooKim/my-delivery/internal/store"
	"github.com/DevooKim/my-delivery/internal/track"
)

// Parcel은 메일에서 찾은 배송 하나다. 주문만 알리는 메일이면 Carrier가 비고 Number는 주문번호다.
type Parcel struct {
	Carrier, Courier, Number string
	Order                    string // 송장번호와 함께 적힌 주문번호. 알리만 있다
	Item, Shop, Subject      string
	At                       time.Time // 메일을 받은 때
	By                       time.Time // 쿠팡이 약속한 도착 시각. 다른 쇼핑몰은 비어 있다
	Slot                     string    // 약속에 시각이 있을 때만. "20시 전"
}

type courier struct {
	id, name string
	digits   []int // 송장번호 자릿수. 비어 있으면 가리지 않는다
	re       *regexp.Regexp
}

func (c *courier) fits(number string) bool {
	return len(c.digits) == 0 || slices.Contains(c.digits, len(number))
}

// Choice는 사람이 고를 수 있는 택배사다.
type Choice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Overseas는 위의 택배사가 아닌 해외 택배다. Ship24에 맡긴다.
var Overseas = Choice{track.Overseas, "해외 택배"}

// Forwarder는 해외에서 받은 물건을 한국으로 보내 주는 배대지다.
const Forwarder = "지니집"

// Choices는 송장번호 자릿수에 맞는 택배사를 준다. 번호가 비면 모두 준다.
func Choices(number string) (all []Choice) {
	for _, c := range couriers {
		if number == "" || slices.Contains(c.digits, len(number)) {
			all = append(all, Choice{c.id, c.name})
		}
	}
	return all
}

// Read는 사람이 붙여넣은 글에서 송장을 찾는다. 택배사 이름이 없으면 번호만 채운다.
func Read(text string) (p Parcel) {
	if found := append(find(tidy(text)), overseas(tidy(text))...); len(found) > 0 {
		return found[0]
	}
	if n := postal.FindString(strings.ToUpper(text)); strings.HasSuffix(n, "GB") {
		return Parcel{Carrier: Overseas.ID, Courier: "Royal Mail", Number: n}
	} else if n != "" {
		return Parcel{Carrier: "cn.cainiao.global", Courier: "알리 국제배송", Number: n}
	}
	bare := strings.NewReplacer(" ", "", "-", "", "\n", "")
	if n := strings.ToUpper(bare.Replace(text)); numeric.MatchString(n) { // 번호만 넣었으면 띄어쓰기가 어떻든 받는다
		return Parcel{Number: n}
	} else if foreign.MatchString(n) { // 국내 송장번호에는 영문이 없다
		return Parcel{Carrier: Overseas.ID, Courier: Overseas.Name, Number: n}
	}
	return Parcel{Number: bare.Replace(number.FindString(text))}
}

// Courier는 이름과 송장번호에 맞는 택배사의 조회 ID와 이름을 찾는다. 모르는 택배사면 비어 있다.
func Courier(name, number string) (id, title string) {
	for _, c := range couriers {
		if c.re.MatchString(name) && c.fits(number) {
			return c.id, c.name
		}
	}
	return "", ""
}

// 본문의 이름과 조회 링크의 주소로 알아본다. "한진아파트"나 "롯데온"에 걸리지 않게 이름은 좁게 잡는다.
var couriers = []courier{
	{"kr.cjlogistics", "CJ대한통운", []int{10, 12}, regexp.MustCompile(`(?i)대한통운|CJ\s*택배|cjlogistics|doortodoor\.co\.kr`)},
	{"kr.hanjin", "한진택배", []int{12, 14}, regexp.MustCompile(`(?im)한진택배|^한진$|hanjin\.co`)},
	{"kr.lotte", "롯데택배", []int{12}, regexp.MustCompile(`(?i)롯데\s*(?:택배|글로벌)|lotteglogis|llogis`)},
	{"kr.epost", "우체국택배", []int{13}, regexp.MustCompile(`(?i)우체국|epost\.(?:go\.)?kr`)},
	{"kr.logen", "로젠택배", []int{11}, regexp.MustCompile(`(?im)로젠택배|^로젠$|ilogen\.com`)},
	{"kr.kdexp", "경동택배", nil, regexp.MustCompile(`(?i)경동택배|kdexp\.com`)},
	{"kr.daesin", "대신택배", []int{13}, regexp.MustCompile(`(?i)대신택배|ds3211`)},
	{"kr.cvsnet", "GS25 편의점택배", []int{10, 12}, regexp.MustCompile(`(?i)GS\s*(?:25)?\s*편의점\s*택배|GS\s*Postbox|cvsnet`)},
	{"cn.cainiao.global", "알리 국제배송", nil, regexp.MustCompile(`(?i)cainiao`)},
}

var (
	returning = regexp.MustCompile(`반품|환불|취소|수거|회수|(?i:\b(?:return|refund|cancel))`)
	shipping  = regexp.MustCompile(`배송|발송|출고|송장|택배`)

	waybill = regexp.MustCompile(`(?i)송장|등기\s*번호|tracking`)
	number  = regexp.MustCompile(`\b(?:\d{4}[ -]\d{4}[ -]\d{4}|\d{5}[ -]\d{4}[ -]\d{4}|\d{3,4}-\d{3,4}-\d{4,5}|\d{10,14})\b`)
	dated   = regexp.MustCompile(`^20[2-9]\d(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])`)
	// 바로 앞에 이런 이름이 붙은 번호는 송장번호가 아니다
	otherNumber = regexp.MustCompile(`(?:(?:주문|결제|승인|등록|신고|계좌|카드|상품|고객|회원|예약|문의)\s*(?:번호|코드)|(?:전화|팩스|연락처|휴대폰|고객센터)\s*(?:번호)?)\s*[:：]?\s*$`)
	// 알리 메일의 제목에 적힌 송장번호. 16자리는 주문번호다
	aliNumber = regexp.MustCompile(`\b(?:[A-Z]{2}\d{9}[A-Z]{2}|\d{10,14})\b`)
	aliSent   = regexp.MustCompile(`^(\d{16}) 주문 건: .*(?:발송|수거)`)
	aliLink   = regexp.MustCompile(`aliexpress\.com/\S*\bo_ids=(\d{16})`)
	// 상품마다 이름, 옵션(없을 수 있다), 수량이 한 줄씩 온다. 이름 앞줄은 메일 종류마다 다르다
	aliCount = regexp.MustCompile(`^x\d+$`)
	aliEdge  = regexp.MustCompile(`^(?:\.|x\d+|https?://\S+|배송 추적|배송 상품 상세)$`)
	postal   = regexp.MustCompile(`\b[A-Z]{2}\d{9}[A-Z]{2}\b`)
	numeric  = regexp.MustCompile(`^\d{9,14}$`)
	foreign  = regexp.MustCompile(`^[A-Z]{1,4}\d[A-Z\d]{6,}\d[A-Z]{0,2}$|^\dZ[A-Z\d]{16}$`) // 뒤는 UPS

	// 해외 쇼핑몰(Shopify)의 발송 메일. "Royal Mail tracking number: HW000000001GB", "Toy Car × 1"
	shopify     = regexp.MustCompile(`(?im)^(.{0,40}?) ?tracking number ?: ?([A-Z\d-]{8,40})$`)
	shopifyItem = regexp.MustCompile(`(?m)^(.+?) × \d+$`)
	nobody      = regexp.MustCompile(`(?i)^(?:your|the|order|shipment|package|parcel)?$`) // 택배사 이름이 아닌 말

	// 29CM, 무신사, 네이버페이의 주문 메일
	orderNumber = regexp.MustCompile(`주문번호\s*[:：]?\s*([A-Z]*[\d-]{10,})`)
	orderItem   = regexp.MustCompile(`(?m)^(.+)\n옵션 ?:`)

	coupangOrder = regexp.MustCompile(`coupang\.com/\S*pageKey=(\d+)`)
	// "로켓배송 상품" 다음 줄에 "내일(월) 12/28 새벽 7시 전 도착 보장"
	coupangBox = regexp.MustCompile(`(?m)^(.+) 상품\n.*?(\d{1,2})/(\d{1,2})(?: (\S+) (\d{1,2})시 전)?.* 도착.*$`)
	// 상품명, 단가, 수량, 금액이 한 줄씩
	coupangItem = regexp.MustCompile(`(?m)^(.*[^\d\n].*)\n[\d,]+원\n\d+\n[\d,]+원$`)

	itemLabel = regexp.MustCompile(`^(?:주문|배송|구매|발송|교환)?\s*(?:상품|제품)\s*(?:명|이름|정보|상세)?\s*(?:[:：]\s*(.*))?$`)
	// 상품명 다음 줄에 올 수 있지만 상품명은 아닌 것: 표의 다른 머리글, 날짜, 수량과 금액, 링크
	notItem = regexp.MustCompile(`^(?:(?:주문|배송|구매|발송|교환|결제|처리|상품|제품|판매|택배|옵션|수량|가격|금액|합계|상태|번호|일시|일자?|정보|이름|상세|내역|방법|코드|업체|조회|하기|이미지|비고|운?송장|등기|받는|사람|분|명|비|사|자|\s)+|\d{4}[-./]\s?\d{1,2}[-./].*|[\d\s\pP\pS]*(?:원|개|건)?|https?://.*)$`)

	quoted    = regexp.MustCompile(`['‘"“「『]([^'’"”」』]{2,60})['’"”」』]`)
	bracketed = regexp.MustCompile(`^\s*[\[【]([^\]】]{1,20})[\]】]`)
	robotName = regexp.MustCompile(`(?i)^(?:no-?reply|notice|info|admin|webmaster|help|support|master|order|cs|고객센터|.*@.*)?$`)
	invisible = strings.NewReplacer("\u200b", "", "\u200c", "", "\u200d", "", "\ufeff", "")
	encoded   = mime.WordDecoder{CharsetReader: charset.Reader}
)

// returned는 우리에게 오는 배송이 아닌 메일인지 본다. 알리는 택배사가 물건을 받아 간 것도 수거라고 적는다.
func returned(subject string) bool {
	return returning.MatchString(strings.Replace(subject, "배송업체 수거", "", 1))
}

// Parse는 메일 원문에서 송장을 찾는다. 배송 메일이 아니면 빈 목록을 준다.
func Parse(r io.Reader, at time.Time) (parcels []Parcel, subject string, err error) {
	m, err := mail.CreateReader(r)
	if err != nil && !message.IsUnknownCharset(err) {
		return nil, "", err
	}
	subject, _ = m.Header.Subject()
	subject = strings.Join(strings.Fields(subject), " ")
	if returned(subject) {
		return nil, subject, nil
	}
	var text strings.Builder
	for {
		p, err := m.NextPart()
		if err != nil && !message.IsUnknownCharset(err) {
			break // 끝이거나 뒤쪽이 깨진 메일. 읽은 데까지로 찾는다
		}
		h, ok := p.Header.(*mail.InlineHeader)
		if !ok {
			continue
		}
		switch kind, _, _ := h.ContentType(); kind {
		case "text/html":
			text.WriteString(plain(p.Body))
		case "text/plain", "":
			b, _ := io.ReadAll(p.Body)
			text.Write(b)
		}
		text.WriteByte('\n')
	}
	from, host := sender(m.Header)
	shop, body := shopName(from, host, subject), tidy(text.String())
	switch {
	case strings.HasSuffix(host, "coupang.com"):
		parcels = coupang(body, at.In(store.KST))
	case strings.HasSuffix(host, "geniezip.com"):
		shop, parcels = Forwarder, find(body)
	case strings.HasSuffix(host, "aliexpress.com"):
		shop = "AliExpress" // 보낸 사람 이름이 transaction일 때도 있다
		p := Parcel{Item: itemBetween(aliItems(body), 0, len(body))}
		if n := aliNumber.FindString(subject); n != "" {
			// 알리는 택배사를 적지 않지만, 국내 배송까지 Cainiao에서 한 번에 조회된다
			p.Carrier, p.Courier, p.Number = "cn.cainiao.global", "알리 국제배송", n
			if order := aliLink.FindStringSubmatch(body); order != nil {
				p.Order = order[1]
			}
			parcels = []Parcel{p}
		} else if order := aliSent.FindStringSubmatch(subject); order != nil { // 송장번호는 나중 메일에 온다
			p.Courier, p.Number = shop, order[1]
			parcels = []Parcel{p}
		}
	default:
		musinsa, naver := strings.HasSuffix(host, "musinsa.com"), strings.HasSuffix(host, "navercorp.com")
		if musinsa {
			shop = "무신사"
		}
		parcels = find(body)
		// 네이버페이로 낸 기부나 이용권에는 배송지가 없다
		if len(parcels) == 0 && (musinsa || strings.HasSuffix(host, "29cm.co.kr") || naver && strings.Contains(body, "배송지")) {
			parcels = ordered(body, shop)
		}
		if len(parcels) == 0 {
			parcels = overseas(body)
		}
	}
	for i := range parcels {
		p := &parcels[i]
		p.Shop, p.Subject, p.At = shop, subject, at
		if p.Item == "" {
			if q := quoted.FindStringSubmatch(subject); q != nil {
				p.Item = q[1]
			} else {
				p.Item = shop + " 상품"
			}
		}
	}
	return parcels, subject, nil
}

// tidy는 빈 줄과 겹친 공백을 없앤다. 표의 칸은 저마다 한 줄이 된다.
func tidy(s string) string {
	var lines []string
	for l := range strings.Lines(invisible.Replace(s)) {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

// 글자 흐름을 끊지 않는 태그. 나머지 태그는 줄을 바꾼다.
var inline = map[string]bool{"a": true, "b": true, "strong": true, "span": true, "font": true, "em": true, "i": true, "u": true, "small": true}

// plain은 HTML을 글자로 바꾼다. 택배사 조회 링크와 쿠팡, 알리의 주문 링크는 번호가 들어 있어 주소도 한 줄로 남긴다.
func plain(r io.Reader) string {
	var out strings.Builder
	z := html.NewTokenizer(r)
	for hidden := ""; ; {
		switch t := z.Next(); t {
		case html.ErrorToken:
			return out.String()
		case html.TextToken:
			if hidden == "" {
				out.Write(z.Text())
			}
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			tag := z.Token()
			if name := tag.Data; t == html.StartTagToken && (name == "style" || name == "script" || name == "title") {
				hidden = name
			} else if t == html.EndTagToken && name == hidden {
				hidden = ""
			}
			if !inline[tag.Data] {
				out.WriteByte('\n')
			}
			for _, attr := range tag.Attr {
				if tag.Data != "a" || attr.Key != "href" {
					continue
				}
				// 쇼핑몰의 클릭 집계 주소 안에 택배사 주소가 감싸여 있기도 하다
				href, err := url.QueryUnescape(attr.Val)
				if err == nil && (coupangOrder.MatchString(href) || aliLink.MatchString(href) || slices.ContainsFunc(couriers, func(c courier) bool { return c.re.MatchString(href) })) {
					fmt.Fprintf(&out, "\n%s\n", strings.Join(strings.Fields(href), "%20"))
				}
			}
		}
	}
}

// ordered는 송장 없이 주문만 알리는 메일에서 주문번호와 상품을 찾는다. 송장번호는 나중에 사람이 넣는다.
func ordered(text, shop string) []Parcel {
	order := orderNumber.FindStringSubmatch(text)
	if order == nil {
		return nil
	}
	var names []item
	for _, m := range orderItem.FindAllStringSubmatchIndex(text, -1) {
		names = append(names, item{m[2], text[m[2]:m[3]]})
	}
	return []Parcel{{Courier: shop, Number: order[1], Item: itemBetween(names, 0, len(text))}}
}

// overseas는 해외 쇼핑몰의 발송 메일에서 송장을 찾는다. 택배사 이름은 메일에 적힌 대로 보여 준다.
func overseas(text string) []Parcel {
	m := shopify.FindStringSubmatch(text)
	if m == nil || !strings.ContainsAny(m[2], "0123456789") {
		return nil
	}
	by := m[1]
	if nobody.MatchString(by) {
		by = Overseas.Name
	}
	var names []item
	for _, i := range shopifyItem.FindAllStringSubmatchIndex(text, -1) {
		names = append(names, item{i[2], text[i[2]:i[3]]})
	}
	return []Parcel{{Carrier: Overseas.ID, Courier: by, Number: strings.ToUpper(m[2]), Item: itemBetween(names, 0, len(text))}}
}

// coupang은 주문 확인 메일을 도착 약속이 다른 묶음마다 하나씩 나눈다.
func coupang(text string, at time.Time) (parcels []Parcel) {
	order := coupangOrder.FindStringSubmatch(text)
	if order == nil {
		return nil
	}
	var names []item
	for _, m := range coupangItem.FindAllStringSubmatchIndex(text, -1) {
		names = append(names, item{m[2], text[m[2]:m[3]]})
	}
	boxes := coupangBox.FindAllStringSubmatchIndex(text, -1)
	for i, b := range boxes {
		part := func(n int) string { return text[max(0, b[2*n]):max(0, b[2*n+1])] }
		month, _ := strconv.Atoi(part(2))
		date, _ := strconv.Atoi(part(3))
		day := time.Date(at.Year(), time.Month(month), date, 0, 0, 0, 0, store.KST)
		if day.AddDate(0, 0, 1).Before(at) { // 연말에 주문해 새해에 온다
			day = day.AddDate(1, 0, 0)
		}
		p := Parcel{Courier: "쿠팡 " + part(1), Number: order[1], By: day.Add(24*time.Hour - time.Minute)}
		if hour, err := strconv.Atoi(part(5)); err == nil {
			if part(4) == "오후" && hour < 12 {
				hour += 12
			}
			p.By, p.Slot = day.Add(time.Duration(hour)*time.Hour), fmt.Sprintf("%d시 전", hour)
		}
		end := len(text)
		if i+1 < len(boxes) {
			end = boxes[i+1][0]
		}
		if i > 0 {
			p.Number += fmt.Sprintf("-%d", i+1)
		}
		p.Item = itemBetween(names, b[0], end)
		parcels = append(parcels, p)
	}
	return parcels
}

// 택배사 이름과 송장번호는 붙어 있다. 이만큼(한글 80자) 떨어졌으면 다른 번호로 본다
const near = 240

// find는 송장번호와 택배사의 짝을 찾는다.
func find(text string) (parcels []Parcel) {
	type token struct {
		at     int
		by     *courier // 택배사 이름
		number string   // 송장번호로 보이는 숫자
	}
	var tokens []token
	for i := range couriers {
		for _, m := range couriers[i].re.FindAllStringIndex(text, -1) {
			tokens = append(tokens, token{at: m[0], by: &couriers[i]})
		}
	}
	named := tokens
	for _, m := range number.FindAllStringIndex(text, -1) {
		n := strings.NewReplacer(" ", "", "-", "").Replace(text[m[0]:m[1]])
		if isWaybill(text, m[0], m[1], n) && slices.ContainsFunc(named, func(t token) bool { return t.by.fits(n) }) {
			tokens = append(tokens, token{at: m[0], number: n})
		}
	}
	slices.SortStableFunc(tokens, func(a, b token) int { return cmp.Compare(a.at, b.at) })

	type pair struct {
		token
		courier token
		gap     int
	}
	// 번호마다 step 방향으로 가장 가까운 택배사와 짝짓는다
	match := func(step int) (pairs []pair, gaps int) {
		for i, t := range tokens {
			j := i + step
			for t.number != "" && j >= 0 && j < len(tokens) && tokens[j].by == nil {
				j += step
			}
			if t.number == "" || j < 0 || j >= len(tokens) || !tokens[j].by.fits(t.number) {
				continue
			}
			if gap := (tokens[j].at - t.at) * step; gap < near {
				pairs = append(pairs, pair{t, tokens[j], gap})
				gaps += gap
			}
		}
		return pairs, gaps
	}
	// 한 메일은 둘을 늘 같은 순서로 적는다. 택배사가 앞이라고 볼 때와 뒤라고 볼 때 중 더 많이, 더 가깝게 맞는 쪽을 쓴다
	pairs, gaps := match(-1)
	if after, g := match(1); len(after) > len(pairs) || len(after) == len(pairs) && g < gaps {
		pairs = after
	}
	names := items(text)
	from := 0
	for _, p := range pairs {
		// 한 택배사에 번호가 여럿 붙으면 가장 가까운 것과 자릿수가 같은 것만. 표의 옆 칸에 있는 주문번호를 거른다
		closest := p
		for _, q := range pairs {
			if q.courier.at == p.courier.at && q.gap < closest.gap {
				closest = q
			}
		}
		if len(p.number) != len(closest.number) || slices.ContainsFunc(parcels, func(o Parcel) bool { return o.Number == p.number }) {
			continue
		}
		parcels = append(parcels, Parcel{Carrier: p.courier.by.id, Courier: p.courier.by.name, Number: p.number, Item: itemBetween(names, from, p.at)})
		from = p.at
	}
	if len(parcels) == 1 && parcels[0].Item == "" { // 상품이 송장번호보다 아래에 적힌 메일
		parcels[0].Item = itemBetween(names, 0, len(text))
	}
	return parcels
}

// isWaybill은 text[start:end]에 적힌 숫자 n이 송장번호일 수 있는지 본다.
func isWaybill(text string, start, end int, n string) bool {
	line := text[strings.LastIndexByte(text[:start], '\n')+1:]
	if strings.HasPrefix(line, "http") {
		return true // 택배사 주소가 든 링크만 남겨 두었다
	}
	digit := func(i int) bool { return i >= 0 && i < len(text) && text[i] >= '0' && text[i] <= '9' }
	partOfLonger := end < len(text) && text[end] == '-' && digit(end+1) || start > 0 && text[start-1] == '-' && digit(start-2)
	account := end < len(text) && text[end] == '@'        // 카페24는 고객 번호를 1234567890@k처럼 적는다
	return (len(n) != 10 || waybill.MatchString(text)) && // 열 자리는 주문번호일 때가 더 많다
		!partOfLonger && !account &&
		n[0] != '0' && // 전화번호
		!dated.MatchString(n) && // 날짜로 시작하는 주문번호
		!otherNumber.MatchString(text[max(0, start-60):start])
}

type item struct {
	at   int
	name string
}

// items는 상품명으로 적힌 글자를 위치와 함께 모은다.
func items(text string) (found []item) {
	var lines []item
	at := 0
	for l := range strings.Lines(text) {
		lines = append(lines, item{at, strings.TrimSpace(l)})
		at += len(l)
	}
	add := func(it item) {
		if it.name != "" && !slices.Contains(found, it) {
			found = append(found, it)
		}
	}
	for i, l := range lines {
		label := itemLabel.FindStringSubmatch(l.name)
		if label == nil {
			continue
		}
		if label[1] != "" {
			add(item{l.at, label[1]})
			continue
		}
		for _, next := range lines[i+1 : min(i+16, len(lines))] {
			if !notItem.MatchString(next.name) && !slices.ContainsFunc(couriers, func(c courier) bool { return c.re.MatchString(next.name) }) {
				add(next)
				break
			}
		}
	}
	return found
}

// aliItems는 알리 메일에서 수량 앞에 적힌 상품명을 모은다.
func aliItems(text string) (found []item) {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if i < 1 || !aliCount.MatchString(l) {
			continue
		}
		name := lines[i-1]
		if i > 1 && !aliEdge.MatchString(lines[i-2]) {
			name = lines[i-2]
		}
		found = append(found, item{name: name})
	}
	return found
}

// itemBetween은 그 구간에 적힌 상품을 "첫 상품 외 n개"로 줄인다.
func itemBetween(all []item, from, to int) string {
	var in []string
	for _, it := range all {
		if it.at >= from && it.at < to && !slices.Contains(in, it.name) { // 메일 하나에 글과 HTML로 두 번 적혀 있다
			in = append(in, it.name)
		}
	}
	if len(in) == 0 {
		return ""
	}
	first, _, _ := strings.Cut(in[0], "/선택정보") // G마켓이 상품명 뒤에 붙인다
	name := []rune(strings.TrimRight(first, " .…"))
	if len(name) > 60 {
		name = append(name[:59], '…')
	}
	if len(in) > 1 {
		return fmt.Sprintf("%s 외 %d개", string(name), len(in)-1)
	}
	return string(name)
}

// sender는 보낸 사람 이름과 메일 주소의 도메인이다.
func sender(h mail.Header) (name, host string) {
	from, _ := h.AddressList("From")
	if len(from) == 0 {
		return "", "쇼핑몰"
	}
	name = from[0].Name
	if s, err := encoded.DecodeHeader(name); err == nil { // 따옴표 안에 인코딩한 이름은 표준이 아니라서 풀리지 않은 채로 온다
		name = s
	}
	_, host, _ = strings.Cut(from[0].Address, "@")
	return strings.Trim(name, " \"'[]()"), strings.ToLower(host)
}

// shopName은 보낸 사람 이름, 제목의 [쇼핑몰], 메일 주소 순으로 쇼핑몰 이름을 고른다.
func shopName(from, host, subject string) string {
	if !robotName.MatchString(from) {
		return from
	}
	if m := bracketed.FindStringSubmatch(subject); m != nil {
		return m[1]
	}
	labels := strings.Split(host, ".")
	for len(labels) > 1 && slices.Contains([]string{"com", "net", "org", "co", "kr", "io", "shop", "store"}, labels[len(labels)-1]) {
		labels = labels[:len(labels)-1]
	}
	return labels[len(labels)-1]
}
