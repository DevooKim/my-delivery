# my-delivery

메일에서 송장번호를 찾아 배송 상태를 보여 주고, 상태가 바뀌면 푸시로 알리는 개인용 PWA.
Go 서버 하나에 화면(빌드 과정 없는 HTML, CSS, JS)이 들어 있다.

- **메일 감지**: Gmail을 IMAP으로 1분마다 확인한다. 읽기 전용으로 열어서 읽음 표시를 바꾸지 않고, 본문은 저장하지 않는다. 처음 연결하면 지난 14일을 거슬러 읽는다.
- **배송 조회**: 함께 띄우는 [Delivery Tracker](https://github.com/shlee322/delivery-tracker)로 10분마다 조회한다. CJ대한통운, 한진, 롯데, 우체국, 로젠, 경동, 대신, GS25 편의점택배와 AliExpress 국제배송을 알아본다.
- **쿠팡**: 송장을 메일로 알려 주지 않는다. 로그인해 둔 브라우저(`browser/`)가 있으면 주문 화면에서 실제 상태를 읽고, 일반 택배로 오면 송장번호를 받아 조회한다. 없거나 로그인이 풀리면 주문 확인 메일에 적힌 도착 약속("내일 7시 전 도착")으로 보여 준다.
- **알림**: 새 송장, 집화, 이동 중, 배달 출발, 배달 완료, 배달 실패를 알린다. 아이폰은 홈 화면에 추가한 앱에서만 받는다.
- 한 달 동안 소식이 없는 배송은 목록에서 지운다.

## 실행

```sh
cp .env.example .env    # 메일 주소와 앱 비밀번호를 적는다
docker compose up --build
```

<http://localhost:8080>에서 열린다.

**로그인이 없다.** VPN이나 tailnet처럼 본인만 닿는 곳에 두어야 한다. 휴대폰에서 푸시를 받으려면 HTTPS 주소여야 한다.

| 환경 변수 | 값 |
|---|---|
| `GMAIL_USER`, `GMAIL_APP_PASSWORD` | Gmail 주소와 앱 비밀번호 |
| `TRACKER_URL` | 조회 서버의 GraphQL 주소. 기본값 `http://127.0.0.1:4000/graphql` |
| `TRACKER_KEY` | Delivery Tracker 클라우드를 쓸 때만. `클라이언트ID:시크릿` |
| `COUPANG_BROWSER`, `COUPANG_LOGIN_URL` | 쿠팡용 브라우저의 디버깅 주소와, 사람이 로그인할 원격 화면 주소. 비우면 쓰지 않는다 |
| `DATA_DIR`, `PORT` | 상태 파일(`state.json`)을 둘 곳, 포트. 기본값 `./data`, `8080` |

`state.json`에는 받은 배송, 알림을 받을 기기, 알림 서명 키가 들어 있다. 지우면 기기마다 알림을 다시 켜야 한다.

### 쿠팡 브라우저 (선택)

```sh
COUPANG_BROWSER=http://browser:9223 docker compose --profile coupang up --build
```

<http://localhost:8081>에서 쿠팡에 한 번 로그인한다. 비밀번호는 저장하지 않고 로그인 상태만 볼륨에 남는다. 앱은 배송 중인 주문의 화면만 30분에 한 번 이하로 읽는다.
이 브라우저는 로그인한 계정 그 자체다. 원격 화면(8080)은 본인만, 디버깅 포트(9223)는 앱만 닿게 둔다. 정식 Chrome이 필요해 amd64에서만 돈다.

## 개발

```sh
make run      # .env로 서버만 띄운다
make check    # gofmt, vet, 테스트
```

`mockup/index.html`은 서버 없이 화면과 움직임을 보는 목업이다.
