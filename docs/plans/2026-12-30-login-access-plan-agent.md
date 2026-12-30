# 로그인, 연결 권한, claude.ai 연결 — 일꾼용 상세

사람이 읽는 계획은 `2026-12-30-login-access-plan.md`다. 여기에는 이름, 값, 시험만 적는다. 설계의 수용 기준 번호를 AC-n으로 부른다.

## 모두에게

- 시험을 먼저 쓴다. 저장소 `AGENTS.md` 「시험」의 층과 `testtier.Heavy` 표지를 따른다. 끝 기준은 바꾼 패키지의 시험과 `make test-light`다.
- 주석과 문서는 한국어, 내보내는 이름의 주석은 영어(지금 코드의 방식)다. 사람에게 보이는 글은 `internal/i18n/locales/{ko,en}`에 둘 다 넣는다.
- 기록(log)에는 길의 꼴, 상태, 연결 id, 시간만 남긴다. 비밀번호, 토큰, 코드, 기억의 글을 오류 글에도 넣지 않는다.
- 시각은 `Accounts.Now`에서만 받는다. 토큰과 코드는 `crypto/rand`로 만들고 `hashOf`로 해시만 둔다.
- 함께 도는 작업은 각자 worktree에서 한다. 합친 뒤 두 작업의 시험을 다시 돈다.
- 「판」 대신 「버전」이라고 쓴다. 개인 환경 이야기를 코드, 주석, 문서에 쓰지 않는다.

## 파일

| 파일 | 맡는 것 | 작업 |
| --- | --- | --- |
| `internal/server/accounts.go` | 계정, 연결, 연결 코드, 버전 2 | T1 |
| `internal/server/routes.go`(새) | 길과 필요한 권한의 표, 토큰 확인 | T1 |
| `internal/server/{http,import,spaces,upkeep}.go` | `/v1` 처리, 공간을 여는 네 길, 서버 자신의 일 | T1 |
| `internal/cloudapi/api.go` | 권한 이름, 머리글, 오류 코드 | T1 |
| `cmd/orbit-mem-server/main.go` | `--read-only`, `device access`, `user password` | T1, T3 |
| `internal/cloud/{client,cloud,write}.go`, `internal/mcpserver/{cloud,server}.go`, `cmd/orbit-mem/cloud_cmd.go` | 기기가 권한을 알고 따르기 | T2 |
| `internal/server/logins.go`(새) | 비밀번호, 비밀번호 코드, 웹 로그인, 시도 제한 | T3 |
| `internal/server/web.go`, `internal/server/web/*`(새) | 화면 넷, 폼 | T4 |
| `cmd/orbit-mem-server/serve.go` | 포트를 잡은 뒤 계정 DB 올리기, `--public-url`, `--no-apps` | T1, T4 |
| `internal/server/{oauth,grants,apps}.go`(새), `upkeep.go` | 허락, 토큰, 믿는 앱, 끝난 토큰과 코드 지우기 | T5 |
| `internal/cloud/login.go`, `cmd/orbit-mem/login_cmd.go`(새), `internal/cloud/cloud.go`, `cmd/orbit-mem/main.go` | 컴퓨터 로그인 | T6 |
| `internal/server/remote.go`(새), `internal/memory/core.go`와 고정을 바꾸는 쓰기, `internal/host/{service,ops}.go` | `/mcp`, 앱의 핵심 기억 보호 | T7 |
| `internal/i18n/locales/*/{server,web}.json` | T1, T3, T4, T5, T7이 차례로 | |
| `internal/i18n/locales/*/{cloud,cli}.json` | T2, T6이 차례로 | |
| `deploy/*`, `docs/server.md`, `README.md`, 버전 파일 셋 | 배포와 안내 | T8 |

## T1: 서버가 연결의 권한을 지킨다

- 역할: orbit-code:worker-deep. 리뷰: orbit-code:reviewer
- 정할 것
  - `type Access string`; `AccessRead = "read"`, `AccessWrite = "write"`. `type Kind string`; `KindDevice = "device"`, `KindApp = "app"`. `cloudapi`에도 같은 권한 값을 두고 서버가 그것을 쓴다.
  - `Identity{User, Space, Device string; Kind Kind; Access Access}`.
  - `accountsVersion = 2`. `devices`에 `kind TEXT NOT NULL DEFAULT 'device'`, `access TEXT NOT NULL DEFAULT 'write'`, `client TEXT NOT NULL DEFAULT ''`. `connect_codes`에 `access TEXT NOT NULL DEFAULT 'write'`, `made_by TEXT NOT NULL DEFAULT ''`(만든 기기). `users`에 `password_hash TEXT NOT NULL DEFAULT ''`. 새 표 `password_codes`, `web_sessions`, `login_failures`, `auth_codes`, `app_tokens`도 이때 함께 만든다(칸은 T3, T5). 새 DB는 처음부터 버전 2 꼴이다. 앱 연결의 `devices.token_hash`에는 내주지 않는 무작위 값의 해시를 넣는다(칸이 `NOT NULL UNIQUE`다).
  - 올리기는 `internal/memory/backup.go`의 `migrateWithCopy`를 본뜬다: 잠금을 잡고, 버전을 다시 읽고, 임시 이름으로 `VACUUM INTO`(트랜잭션 밖), 사본이 버전 1인지 확인하고 `backups/before-accounts-2-<시각>.sqlite`(0600)로 이름을 바꾸고, 쓰기 트랜잭션 안에서 버전을 다시 확인한 뒤 올린다. 사본을 만들지 못하면 올리지 않는다.
  - 올리는 것은 `serve`만, 포트를 잡은 뒤에 한다. 다른 명령은 버전 1 파일을 만나면 「서버를 먼저 새 버전으로 다시 켜세요」로 끝난다. 0.27.0 서버가 도는 중에 명령이 파일을 올리면 권한을 바꿔도 지켜지지 않기 때문이다.
  - 길 표: `route{pattern string; need need; handle deviceHandler}`. `need`의 값은 `needPublic`(토큰 없이 연다), `needRead`, `needWrite`, `needSelf`, `needApp`(`/mcp`, 앱 토큰), `needWeb`(웹 로그인)이고 0은 「적지 않음」이다. 0인 길이 있으면 `New`가 panic한다. `/healthz`, `/v1/connect`와 T4, T5, T7의 길도 모두 이 표로 등록하고 mux에 바로 더하지 않는다. `DELETE /v1/devices/{id}`는 `needSelf`: 자기 id면 누구나, 남의 id면 쓰기 기기만. `GET /v1/devices`는 `needWrite`, 읽기 연결의 자기 정보는 머리글로 안다.
  - 기기 토큰(`KindDevice`)만 `/v1`을 지난다. 아니면 401.
  - 공간을 여는 길은 넷이고 `spaces.go` 밖에서는 이것만 쓴다. `with`와 `service`는 밖에 내놓지 않는다.
    - `read(id, f)`: `memory.OpenReadOnly`로 연다. `OpenRead`는 쓸 수 있는 연결이라 쓰지 않는다.
    - `write(id, f)`: `id.Access`가 쓰기가 아니면 `ErrReadOnly`.
    - `call(id, req, o)`: 도구 부르기. 도구 이름 → 필요한 권한 표가 여기 있고, 표에 없는 이름과 권한이 모자란 부르기를 거절한 뒤에만 `host.Service`에 넘긴다. `host.Service`가 DB를 스스로 열기 때문에 확인을 이보다 바깥에 두지 않는다.
    - `maintain(space, f)`: 서버 자신의 일(하루 사본, 정리, 사람이 시킨 백업과 되돌리기). `Identity`를 받지 않고 `upkeep.go`와 공간 준비만 부른다.
  - `read`와 `call`은 DB가 없거나 옛 스키마면 먼저 `maintain`으로 만들거나 올린다. 지금은 새 계정에서 `memory_find`가 `no-db`로 끝난다.
  - `func (s *Server) runTool(id Identity, req host.Request, person bool)`은 `/v1/call`과 `/mcp`가 함께 쓰고 `spaces.call`만 부른다. `person`은 `KindDevice`일 때만 따른다.
  - 요청 처리에서 계정을 바꾸는 일은 `Identity`를 받는 메서드(`CodeFrom(id, access)`, `RevokeFrom(id, device)`)로만 하고, 그 안에서 권한과 종류를 확인한다. 계정 id만 받는 메서드는 서버 명령과 웹만 쓴다.
  - 403 답의 코드는 `cloudapi.CodeReadOnly = "read-only"`. 토큰이 맞은 모든 답에 머리글 `Orbit-Access: read|write`.
  - 읽기 연결은 `POST /v1/codes`를 부르지 못한다. 쓰기 기기가 만드는 코드는 요청 본문 `{"access":"read"}`로 읽기 전용이 된다. 본문이 비면 쓰기(0.27.0 클라이언트). 기기를 읽기로 낮추거나 끊으면 그 기기가 만든 쓰지 않은 코드를 지운다.
  - 명령: `user code 이름 --read-only`, `user add 이름 --read-only`, `device access 이름 <연결 id> read|write`. `device list`에 종류와 권한을 보인다. 바꾸면 `audit`에 `device.access`.
- 시험
  - 길 표를 돌며 읽기 연결로 모두 부른다. 기억 DB의 `memories, memory_versions, sources, memory_links, ledger, audit_flags`와 `server.db`의 다른 줄이 부르기 전후로 같다(AC-6). 찾기·읽기가 남기는 `events`는 비교에서 뺀다.
  - 필요한 권한이 없는 길을 더한 서버가 만들어지지 않는다(AC-8). 도구 표에 없는 도구도 거절한다.
  - 0.27.0 스키마로 만든 `server.db`(기기와 코드가 든 고정 SQL)를 열면 기기가 쓰기로 이어지고 사본이 남는다(AC-27). `serve` 둘이 동시에 열어도 사본 하나와 올리기 한 번이다. 버전 1 파일에 서버 명령을 부르면 바꾸지 않고 끝난다. 하루 사본, 정리, 되돌리기가 그대로 된다. 읽기 연결이 새 계정에서 찾기를 부르면 빈 답이다. 쓰기 코드를 만든 뒤 읽기로 낮춘 기기의 코드가 거절된다.
  - 다른 계정의 연결을 보거나 끊지 못한다(AC-14의 `/v1` 몫). 멈춘 계정(AC-18의 `/v1` 몫).
- 명령: `make test-affected PKG='./internal/server ./internal/cloudapi ./cmd/orbit-mem-server'`

## T2: 읽기 전용 컴퓨터

- 역할: orbit-code:worker. 리뷰: orbit-code:reviewer. T1 뒤
- 정할 것
  - 권한은 `access.json`(`{device, access}`)에 따로 둔다. `state.json`은 `Sync`가 긴 받기 끝에 다시 쓰므로 거기 두면 지워진다. 원자적으로 바꿔 쓰고, 연결 id가 다르면 없는 것으로 본다. `clear()`가 함께 지운다. `Client`가 답의 `Orbit-Access`를 읽고 `Sync`와 `send`가 적는다. 머리글도 파일도 없으면(0.27.0 서버) 쓰기로 본다.
  - `mcpserver.ErrReadOnly`(i18n `cloud.err.read_only`를 고쳐 쓴다). `cloud`는 403의 `read-only` 코드를 이것으로 바꾼다.
  - `Dir.Space`: 읽기면 `Takes`와 `LearnSkips`는 늘 false다. `Choice`는 파일에 그대로 둔다. `Send`는 읽기로 알고 있어도 늘 서버에 묻는다. 서버의 답이 권한을 새로 알려 준다. `Send` 앞에 `Sync`를 부르지 않는다(받기 잠금에 걸린다).
  - `memory_save`: `cloudSave`가 `ErrReadOnly`면 같은 입력을 로컬에 저장하고 `space`를 로컬로 답한다. 첫 시도가 `ErrUnsure`였고 다시 보낸 것이 403이면 `ErrUnsure`로 끝내고 로컬에 저장하지 않는다(서버에 이미 저장됐을 수 있다). 읽기로 이미 알아 바로 로컬로 가는 길과 403 뒤에 로컬로 가는 길은 같은 함수를 지난다. 거기서 `supersedes`나 `links`가 서버의 기억을 가리키면 저장하지 않고 까닭을 답하고, `checkLinks`와 `user` 범위 경고도 그대로 한다.
  - `memory_update`, `memory_revert`, `edit`, `remove`, `forget` 등 서버 기억의 고침은 `ErrReadOnly`로 끝나고 로컬도 바뀌지 않는다. 세션 되돌리기가 두 공간에 걸치면 로컬 몫도 하지 않는다.
  - `cloud status`: 권한 한 줄, 그리고 `Choice`가 고른 범위인데 로컬에 있는 현재 기억의 수와 `cloud push` 안내. `cloud add`, `cloud push`, `cloud code`는 읽기 전용이면 먼저 알리고 끝난다. `cloud code --read-only`.
  - `cloudNote`: 읽기 전용이면 세션 시작에 한 줄.
- 시험: AC-9, AC-10, AC-11. 0.27.0 서버(머리글 없음)와의 짝. 서버 기억을 대체하는 저장(읽기로 알 때와 403을 받을 때 둘 다). `ErrUnsure` 뒤 403. 긴 받기 도중에 바뀐 권한이 남는다. 연결하지 않은 컴퓨터의 기존 시험(AC-29).
- 명령: `make test-affected PKG='./internal/cloud ./internal/mcpserver ./cmd/orbit-mem'`

## T3: 비밀번호와 웹 로그인(화면 없음)

- 역할: orbit-code:worker-deep. 리뷰: orbit-code:reviewer. T1 뒤, T2와 함께
- 정할 것
  - `password_codes(code_hash PK, user_id, expires_at, used_at)`, 30분, 한 번. `NewPasswordCode(user)`는 앞의 코드를 무효로 한다. `SetPassword(code, password string, revokeAll bool)`는 한 트랜잭션에서 코드 쓰기, 해시 저장, 웹 로그인 모두 지우기, 그 이름의 실패 지우기, 원하면 연결 모두 끊기를 한다.
  - 비밀번호는 NFKC로 맞춘 뒤 글자 수 15~128을 센다. argon2id `m=19456, t=2, p=1`, 소금 16바이트, 키 32바이트, PHC 꼴 글로 저장. 동시에 두 개(세마포어), 5초 안에 자리가 없으면 `ErrBusy`(503).
  - `Login(name, password, address string) (User, error)`. 실패는 `login_failures(name_key PK, count, last_at, until)`. 5번째 실패에서 `until = now+15분`. 대기 중에는 해시를 재지 않고 같은 답. 없는 계정도 가짜 해시로 같은 계산을 하고 같은 표에 센다. 15분이 지난 줄은 쓸 때 지운다. 성공하면 지운다. 멈춘 계정과 비밀번호가 없는 계정도 같은 답.
  - 주소 제한은 `limiter{max: 10, window: time.Minute}`(로그인과 비밀번호 코드가 함께 쓴다).
  - `web_sessions(token_hash PK, user_id, purpose, request_hash, created_at, expires_at)`. `purpose`는 `list`(12시간)와 `consent`(10분, 허락 요청 하나에 묶임, 한 번). 두 용도는 서로 통하지 않는다.
  - 실패 수 세기와 연결 끊기는 먼저 커밋한 뒤 오류를 돌려준다. `Accounts.inTx`는 함수가 오류를 주면 되돌리므로 그 안에서 「틀린 비밀번호」를 돌려주지 않는다. T5도 같다.
  - 「모두 끊기」는 `connect_codes`와 `auth_codes`도 지운다.
  - `CheckPassword(user, password, address)`는 권한을 올릴 때 쓰고 같은 실패 표를 쓴다.
  - 명령 `user password 이름`: 코드와 `--public-url`을 모르면 「서버의 /password에 넣으세요」.
- 시험: AC-15, AC-16, AC-18의 웹 몫. NFD로 정하고 NFC로 로그인. 동시에 틀린 비밀번호 10개를 보내도 5번 뒤 막힌다. 같은 코드를 동시에 두 번 써도 한 번만 된다.
- 명령: `make test-affected PKG='./internal/server ./cmd/orbit-mem-server'`

## T4: 웹 화면

- 역할: orbit-code:designer. 리뷰: orbit-code:reviewer. T3 뒤
- 정할 것
  - 길: `GET/POST /password`, `GET/POST /login`, `POST /logout`, `GET /connections`, `POST /connections/{id}/access`, `POST /connections/{id}/revoke`. 허락 화면의 틀(template)은 만들되 길은 T5가 잇는다. `GET /`는 `/connections`로 보낸다.
  - `serve --public-url`이 없으면 이 길들은 404. `https`만, `localhost`와 loopback은 `http`도 받는다. 주소에 길, 질의, 사용자 정보가 있으면 시작하지 않는다. 웹 화면, `/oauth/*`, `/.well-known/*`, `/mcp`는 Host가 공개 주소와 다르면 421. `/healthz`와 `/v1/*`에는 걸지 않는다(Docker 건강 검사의 Host는 `127.0.0.1:8377`이다).
  - `html/template` + `embed`. 자바스크립트 없음. 언어는 `Accept-Language`에서 `i18n.TIn`으로. `serve`가 언어를 한국어로 고정하므로 오류는 `err.Error()`가 아니라 키로 옮긴다.
  - 모든 바꾸는 길은 `http.NewCrossOriginProtection()`을 지난다. 머리글: `Content-Security-Policy: default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, `Cache-Control: no-store`. 쿠키 `__Host-orbit`(https가 아닌 loopback에서는 `orbit`), HttpOnly, SameSite=Lax, 로그인마다 새 값.
  - 읽기 → 쓰기로 바꾸는 폼은 비밀번호 칸을 갖는다. 쓰기 → 읽기는 바로. 끊기는 확인 화면을 거치고 「그 컴퓨터에 받아 둔 기억은 남습니다」를 보인다. 앱의 권한을 바꾸면 커넥터를 다시 연결하라는 안내.
  - 밝은 화면과 어두운 화면. 누르는 곳 44px 이상. 폭 402, 411, 859, 1032, 1376px에서 가로로 넘치지 않는다. 승인된 초안: 허락은 카드 하나에 이름 칸, 라디오 둘, 버튼 둘(취소·연결), 목록은 줄마다 이름과 권한, 종류와 마지막 사용, 버튼 둘, 맨 아래 로그아웃.
- 시험: AC-5의 웹 몫, AC-12, AC-14, AC-17, AC-28(`http://` 거절, 404). Host가 `127.0.0.1:8377`인 `/healthz`가 200. 긴 이름(64자)과 HTML이 든 이름. AC-30은 브라우저로 폭 다섯에서 `scrollWidth <= clientWidth`를 재고 캡처를 돌려준다.
- 명령: `make test-affected PKG='./internal/server ./cmd/orbit-mem-server'`

## T5: OAuth

- 역할: orbit-code:worker-deep. 리뷰: orbit-code:reviewer. T4 뒤
- 정할 것
  - 규격: MCP authorization 2026-07-28, RFC 8414, 9728, 8707, 7636, 9207, OAuth 2.1. claude.ai의 요구는 `https://claude.com/docs/connectors/building/authentication`을 원문으로 읽고 맞춘다.
  - 길: `GET /.well-known/oauth-protected-resource`와 `…/mcp`, `GET /.well-known/oauth-authorization-server`, `GET/POST /oauth/authorize`, `POST /oauth/token`, `POST /oauth/revoke`. 토큰 길은 다른 사이트 검사를 지나지 않고 폼 본문만 받는다.
  - 믿는 앱: `type App struct{ID, Name string; Redirects []string; Metadata bool}`. 내장: `orbit-mem-cli`(돌아갈 곳 `http://127.0.0.1/callback`, 종류 기기), claude.ai, Claude Code(`https://claude.ai/oauth/claude-code-client-metadata`). 더하기는 `serve --app <앱 정보 주소>`와 `--app-id <id>=<돌아갈 주소>`. 앱 정보는 목록에 있는 주소만 https로 읽고, 넘기기(redirect)를 따르지 않고, 5초, 64KB, `client_id`가 주소와 같아야 하며, 24시간 기억한다. 밖으로 나가는 읽기는 `type AppSource interface{ Fetch(ctx, id string) (App, error) }` 뒤에 둔다.
  - 돌아갈 주소는 글자 그대로, loopback 세 가지만 포트를 뺀다.
  - 허락: `GET /oauth/authorize`는 앱, 돌아갈 주소, `code_challenge`(S256만), `resource`, `state`를 먼저 확인한다. 앱이나 돌아갈 주소가 틀리면 돌려보내지 않고 화면에 알린다. 늘 이름과 비밀번호를 받는다(`consent` 로그인). 허락 화면의 처음 선택은 읽기다. 허락 화면의 CSP `form-action`에는 돌아갈 곳의 origin을 더한다. 돌아갈 때 `iss`를 싣는다.
  - `auth_codes(code_hash PK, user_id, client, redirect_uri, challenge, resource, access, name, device_id, expires_at, used_at)`, 60초, 한 번. 두 번 쓰면 그 코드로 만든 연결을 끊는다. 코드 바꾸기와 갱신은 저마다 한 트랜잭션이고, 그 안에서 `revoked_at=0`과 `disabled_at=0`을 확인한다. 끊는 일은 커밋한 뒤 오류를 준다.
  - `app_tokens(token_hash PK, device_id, kind, expires_at, replaced_at)`. 접속 1시간, 갱신 90일. 앞머리 `oma_`, `omr_`. 갱신하면 앞의 것에 `replaced_at`. 그 뒤 60초 안에 다시 오면 새 쌍을 하나 더 주고, 지나면 연결을 끊고 `invalid_grant`. 하루 정리(`upkeep.go`)는 자기 `expires_at`이 지난 줄만 지운다. 바뀐 갱신 토큰을 일찍 지우면 나중의 재사용을 알아채지 못한다.
  - `orbit-mem-cli`에는 기기 토큰(`omd_`)을 주고 만료와 갱신 토큰은 없다. 답에 `device`, `access`, `server`, `schema`, `contract`, `account`(계정 id)를 더한다. 허락 요청의 `connection`(있던 연결 id)이 로그인한 계정의 것이면 토큰을 바꿔 주는 때에 그 줄의 토큰과 권한을 바꾸고 끊김을 푼다. `KindDevice`만 된다. 다른 계정의 것과 없는 id는 똑같이 `access_denied`.
  - `scope`는 `memory:read`, `memory:write`를 알리되, 권한은 사람이 고른 것이 정한다. 토큰 답의 `scope`에 실제 권한을 적는다.
- 시험: AC-20, AC-21, AC-17의 허락 몫(다른 사이트에서 온 `POST /oauth/authorize` 거절, `frame-ancestors 'none'`). 한 계정에 앱 연결 둘. 갱신과 끊기가 겹쳐도 끊긴 뒤에는 새 토큰이 통하지 않는다. 갱신을 동시에 두 번. 허락 폼의 답이 claude.ai 주소로 303이고 CSP가 그것을 막지 않는다(브라우저로 한 번). 앱 정보가 목록 밖 주소, 넘기기, 큰 본문, 다른 `client_id`. 기록에 비밀이 없다.
- 명령: `make test-affected PKG='./internal/server ./cmd/orbit-mem-server'`

## T6: `orbit-mem login`

- 역할: orbit-code:worker. 리뷰: orbit-code:reviewer. T2, T5 뒤, T7과 함께
- 정할 것
  - `orbit-mem login <주소> [--name 이름] [--no-browser]`. 주소를 비우면 연결된 서버. `127.0.0.1:0`에서 듣고 `/callback`만 받는다. `state`와 `iss`를 확인한다. 10분 기다린다.
  - 터미널에서는 돌아온 주소를 붙여 넣는 길도 함께 연다. 둘 가운데 먼저 온 것을 쓴다. 브라우저를 열지 못하면(SSH, `DISPLAY` 없음) 주소를 보이고 붙이라고 한다. 「이 주소를 남에게 보내지 마세요」.
  - `Dir.Renew(a Account)`: 같은 서버, 같은 연결 id면 `account.json`만 바꾸고 `choice.json`, 사본, 상태는 둔다. `Account`에 `User`를 더한다. 비어 있으면(코드로 연결) 연결 id로 견준다.
  - 다른 서버나 다른 계정이면 있던 연결을 두고 `disconnect`를 안내한다. 서버가 0.27.0이면(인증 서버 문서가 404) `connect`를 쓰라고 알린다.
  - `cli.cloud.note.unauthorized`는 지금 `disconnect`를 먼저 하라고 하는데 그러면 고른 목록이 지워진다. `orbit-mem login`을 하라고 고친다.
  - 권한이 읽기로 바뀌면 T2의 규칙을 그대로 따른다.
- 시험: AC-1, AC-2, AC-3, AC-4, AC-5. 붙인 글이 주소가 아니거나 `state`가 다름. 기다리는 동안 Ctrl-C.
- 명령: `make test-affected PKG='./internal/cloud ./cmd/orbit-mem'`

## T7: 원격 MCP

- 역할: orbit-code:worker-deep. 리뷰: orbit-code:reviewer. T5 뒤, T6과 함께
- 정할 것
  - `/mcp`는 go-sdk의 `StreamableHTTPHandler`, `Stateless: true`, `JSONResponse: true`, `DisableLocalhostProtection: true`. 대신 T4의 Host 확인이 앞에 선다. 앱 토큰(`KindApp`)만 받고, 아니면 401과 `WWW-Authenticate: Bearer resource_metadata="…"`. 분당 횟수와 본문 크기는 `/v1`과 같다.
  - 도구의 입력과 설명은 `/mcp` 몫을 따로 둔다. `scope`(옛 이름), `project`, `pin`, 「비우면 폴더 기준」이 없고, 보내면 거절한다. `host.Request`는 서버가 만들고 `Where`, `Evidence`, `Cwd`, `Session`, `Trust`를 비운다. 처리는 `runTool` 하나로 한다. 요청마다 연결의 권한으로 도구 목록을 만든다. 읽기 연결이 쓰기 도구를 부르면 도구 오류(HTTP 200)다. `activity_find`와 배우는 도구는 없다.
  - `memory_find`의 `scope`가 비면 `all`. `here`도 `all`로 본다.
  - `memory_save`와 `memory_update`의 적용 대상 옮기기: `user`, `product:<이름>`, `repo:<키>`만 받고, 이름은 계정의 현재 기억에 있는 것이어야 한다. `product:?`와 폴더 키(경로, `@…`)는 뺀다. 아니면 있는 이름을 최대 30개 보이며 거절한다. 서버의 제품 지도가 비어 「어느 폴더에서도 회상되지 않는다」고 나오는 경고는 내지 않는다.
  - 앱의 쓰기는 핵심 기억의 집합과 글을 바꾸지 못한다. `host.Options`에 `KeepCore bool`을 더하고, 기억 저장소가 쓰기 트랜잭션 안에서 확인한다: 새로 고정되거나, 고정이 풀리거나, 고정된 기억의 줄이 무엇이든 바뀌면(글, 상태, 종류, 적용 대상, 재검토 주기, 도구, 태그, 별칭. 다른 기억과의 연결만 예외) 되돌리고 「핵심 기억은 컴퓨터에서 고치세요」로 끝난다. 도구 인자만 막으면 `supersedes`, 같은 주제의 저장, `restore`, `memory_revert`로 새 글이 핵심이 된다.
  - 출처의 `kind: quote`는 받되 등급은 AI다(`TrustLimit = agent`). 연결은 `memory.DeviceConnection(id.Device)`.
  - 서버 안내 글: 언제 찾고 언제 저장하는지, 적용 대상을 꼭 적으라는 것, 그리고 `user` 범위의 상시 핵심(최대 3,000자).
  - `--no-apps`면 `/mcp`와 보호 자원 문서가 404이고, 인증 서버는 `orbit-mem-cli`만 받는다.
- 시험: 핵심 기억을 `supersedes`, 같은 주제의 저장, 고침, 적용 대상 옮기기, `reviewAfterDays`, 치움, `restore`, `memory_revert`로 바꾸려는 앱이 모두 거절되고 표가 같다. AC-5와 AC-18의 `/mcp` 몫(끊은 연결과 멈춘 계정의 다음 요청이 401). AC-7, AC-13, AC-22, AC-23, AC-24, AC-25, AC-28. 같은 컴퓨터의 프록시(접속 주소 127.0.0.1, Host 공개 주소)를 거친 요청이 된다. go-sdk의 클라이언트로 목록과 부르기.
- 명령: `make test-affected PKG='./internal/server ./internal/mcpserver' SHORT=1`, `go test ./internal/server`, 바꾼 저장소 시험은 `go test ./internal/memory -run '<이름>'`

## T8: 배포와 안내

- 역할: 배포 파일, 버전, 플러그인 빌드, `docker build`는 orbit-code:worker. 그 뒤 `docs/server.md`와 `README.md`는 orbit-code:writer. 리뷰: orbit-code:reviewer. T6, T7 뒤
- 정할 것
  - `deploy/Dockerfile`: `tzdata`. `TZ=Asia/Seoul`로 `date`가 KST다. `deploy/compose.yaml`: `serve`에 `--public-url https://${ORBIT_DOMAIN}`. 새 `deploy/compose.behind-proxy.yaml`: Caddy 없이 `127.0.0.1:8377`.
  - `docs/server.md`: 로그인으로 연결하기, 비밀번호 정하기, 권한과 연결 목록, claude.ai에 더하기, 이미 웹 서버가 있을 때(앞단이 지킬 것: Host와 `X-Forwarded-For`), 옛 사본으로 되돌리기(서버를 멈추고 `server.db`, `-wal`, `-shm`을 치운 뒤 사본을 놓고, 켠 다음 연결 목록 확인), `--no-apps`, 0.27.0에서 올리기.
  - `README.md`의 명령 표. 버전 파일 셋(`internal/version/version.go`, `plugin/.claude-plugin/plugin.json`, `.claude-plugin/marketplace.json`)을 0.28.0으로, `go run ./cmd/orbit-mem plugin build --repo .`.
- 확인: `scripts/release.sh --check-versions`, `docker build`와 두 compose의 `config -q`, 문서의 명령을 임시 폴더에서 그대로 돌린다.

## T9: 처음부터 끝까지

- 역할: 진행자와 orbit-code:qa
- Docker로 새 이미지를 띄우고 앞에 Caddy(내부 인증서)를 둔다. 임시 홈 두 개로 로그인, 저장, 받기, 권한 바꾸기, 끊기, 다시 로그인(AC-1~5, 9~11).
- 0.27.0 이미지로 새로 만든 데이터 폴더를 0.28.0으로 연다(AC-27).
- Claude Code의 임시 설정 폴더에서 `/mcp`를 더해 로그인하고 찾기와 저장(AC-26). 서버는 `http://localhost:<포트>`를 공개 주소로 켜서 인증서 신뢰를 바꾸지 않는다. Claude 로그인이 필요하면 사용자가 한다.
- 서버 기록 전체에서 시험에 쓴 비밀번호, 토큰, 코드, 기억의 글을 찾아 0건(AC-19).
- 네 화면을 다섯 폭, 밝음과 어두움으로 캡처(AC-30).
- `make test-light`와 바뀐 패키지의 무거운 시험(AC-29).

## 덮는 기준

| 기준 | 작업 | 기준 | 작업 |
| --- | --- | --- | --- |
| 1, 2, 3, 4 | T6, T9 | 17 | T4, T5 |
| 30 | T4, T9 | | |
| 5 | T1, T4, T6, T7 | 19, 26 | T9 |
| 6, 8 | T1 | 20, 21 | T5 |
| 7, 22, 23, 24, 25 | T7 | 27 | T1, T9 |
| 9, 10, 11, 29 | T2 | 28 | T4, T7 |
| 12, 14 | T4, T1 | 31 | 공개한 뒤 진행자 |
| 13 | T1, T7 | 15, 16 | T3 |
| 18 | T1, T3, T7 | | |
