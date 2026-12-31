# my-delivery

메일에서 송장번호를 찾아 배송 상태를 보여 주고, 상태가 바뀌면 푸시로 알리는 개인용 PWA.
Go 서버 하나에 화면(빌드 과정 없는 HTML, CSS, JS)이 들어 있다.

- **메일 감지**: Gmail API로 새 메일을 1분마다 확인한다. 읽기 권한(`gmail.readonly`)만 쓰고, 본문은 저장하지 않는다. 처음 연결하면 지난 14일을 1분에 50통씩 거슬러 읽는다.
- **배송 조회**: 함께 띄우는 [Delivery Tracker](https://github.com/shlee322/delivery-tracker)로 10분마다 조회한다. CJ대한통운, 한진, 롯데, 우체국, 로젠, 경동, 대신, GS25 편의점택배와 AliExpress 국제배송을 알아본다. 그 밖의 해외 택배(Royal Mail 등)는 [Ship24](https://www.ship24.com/tracking-api) 키를 넣으면 조회한다. 무료 요금제로 매달 송장 10개까지 된다. Royal Mail은 등록한 뒤의 기록만 준다.
- **쿠팡**: 송장을 메일로 알려 주지 않는다. 로그인해 둔 브라우저(`browser/`)가 있으면 주문 화면에서 실제 상태를 읽고, 일반 택배로 오면 송장번호를 받아 조회한다. 없거나 로그인이 풀리면 주문 확인 메일에 적힌 도착 약속("내일 7시 전 도착")으로 보여 준다.
- **AliExpress**: 처음에는 주문번호만 메일로 알려 주고, 여러 주문을 한 상자에 담아도 그중 하나의 송장만 적어 보낸다. 같은 브라우저에 로그인해 두면 배송 조회 화면에서 송장번호와 도착 예정일을 1시간마다 읽는다. 없으면 송장번호가 적힌 메일을 기다린다.
- **한 상자로 오는 주문**: 송장번호가 같은 주문은 한 배송으로 합치고, 상세 화면에 상품을 모두 보여 준다.
- **송장이 없는 주문**: 29CM, 무신사, 네이버페이는 주문 메일만 오면 "송장 대기"로 올린다. 상세 화면의 "구매 페이지"에서 송장번호를 확인해 넣으면 추적을 시작한다. 2주 동안 넣지 않으면 지운다.
- **직접 추가**: 송장번호나 배송 안내 메시지를 붙여넣으면 택배사와 번호를 찾아 등록한다.
- **배대지**: 해외 택배가 한국 밖에서 배달을 마치면 "배대지에 도착"으로 보여 주고 한국 송장번호를 기다린다. 번호를 넣거나 배대지(지니집) 메일에 송장이 적혀 오면 같은 배송으로 이어서 조회한다.
- **장면**: 단계마다 장면이 바뀐다. 이동 중에는 로켓배송은 로켓, 해외 택배는 비행기(AliExpress 화면에 배로 온다고 나오면 배), 나머지는 트럭이 나온다.
- **알림**: 새 송장, 집화, 이동 중, 배달 출발, 배달 완료, 배달 실패, 배대지 도착을 알린다. 아이폰은 홈 화면에 추가한 앱에서만 받는다.
- 한 달 동안 소식이 없는 배송은 목록에서 지운다.

## 실행

Google Cloud 프로젝트에서 Gmail API를 켜고 데스크톱 OAuth 클라이언트를 만든다. 내려받은 JSON을 `~/.config/gws/client_secret.json`에 두면 [Google Workspace CLI](https://github.com/googleworkspace/cli)로 읽기 권한만 승인해 인증 파일을 만들 수 있다.

```sh
gws auth login --scopes https://www.googleapis.com/auth/gmail.readonly
gws auth export --unmasked > gmail.json    # client_id, client_secret, refresh_token
cp .env.example .env
docker compose up --build
```

OAuth 앱을 "테스트" 상태로 두면 인증이 7일마다 끊긴다. "프로덕션"으로 게시하거나, 프로젝트를 개인용(Personal mode)으로 만든다. `gmail.json`은 메일을 읽을 수 있는 열쇠이니 본인만 읽게 둔다.

<http://localhost:8080>에서 열린다.

**로그인이 없다.** VPN이나 tailnet처럼 본인만 닿는 곳에 두어야 한다. 휴대폰에서 푸시를 받으려면 HTTPS 주소여야 한다.

| 환경 변수 | 값 |
|---|---|
| `GMAIL_CREDENTIALS` | Gmail 인증 파일의 위치. 비우면 메일을 읽지 않는다 |
| `TRACKER_URL` | 조회 서버의 GraphQL 주소. 기본값 `http://127.0.0.1:4000/graphql` |
| `TRACKER_KEY` | Delivery Tracker 클라우드를 쓸 때만. `클라이언트ID:시크릿` |
| `SHIP24_KEY` | Ship24의 API 키. 비우면 해외 택배는 등록하지 않는다 |
| `BROWSER_DEBUG_URL`, `BROWSER_SCREEN_URL` | 쇼핑몰에 로그인해 두는 브라우저의 디버깅 주소와, 사람이 로그인할 원격 화면 주소. 비우면 쓰지 않는다 |
| `DATA_DIR`, `PORT` | 상태 파일(`state.json`)을 둘 곳, 포트. 기본값 `./data`, `8080` |

`state.json`에는 받은 배송, 알림을 받을 기기, 알림 서명 키가 들어 있다. 지우면 기기마다 알림을 다시 켜야 한다.

### 로그인해 두는 브라우저 (선택)

```sh
BROWSER_DEBUG_URL=http://browser:9223 docker compose --profile browser up --build
```

<http://localhost:8081>에서 주문한 계정으로 쿠팡과 AliExpress에 한 번씩 로그인한다. 비밀번호는 저장하지 않고 로그인 상태만 볼륨에 남는다. 앱은 배송 중인 주문의 화면만 읽는다(쿠팡은 30분, AliExpress는 1시간에 한 번 이하).
이 브라우저는 로그인한 계정 그 자체다. 원격 화면(8080)은 본인만, 디버깅 포트(9223)는 앱만 닿게 둔다. `ALLOW_FROM`에 기기 주소를 띄어 적으면 그 기기만 원격 화면에 들인다. 앞단이 `X-Forwarded-For`를 덮어쓸 때만 안전하다(Tailscale Serve는 덮어쓴다). 정식 Chrome이 필요해 amd64에서만 돈다.

## 개발

```sh
make run      # .env로 서버만 띄운다
make check    # gofmt, vet, 테스트
```

`/mockup`을 열면 실제 화면에 지어낸 배송을 넣어 단계별 움직임을 차례로 보여 준다. 서버의 배송은 건드리지 않는다.
