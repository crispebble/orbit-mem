# 서버의 첫 설정, 가입, 관리자 — 일꾼용 상세

사람이 읽는 계획은 `2026-12-31-server-setup-plan.md`다. 여기에는 구조, 이름, 값, 시험만 적는다. 설계의 수용 기준 번호를 AC-n으로 부른다.

## 모두에게

- 시험을 먼저 쓴다. 저장소 `AGENTS.md` 「시험」의 층과 `testtier.Heavy` 표지를 따른다. 끝 기준은 바꾼 패키지의 시험과 `make test-light`다. `internal/memory`나 `internal/sqlitedb`를 고친 작업은 무거운 시험을 `-run`으로 좁힌다.
- 주석과 문서는 한국어, 내보내는 이름의 주석은 영어(지금 코드의 방식)다. 사람에게 보이는 글은 `internal/i18n/locales/{ko,en}`에 둘 다 넣는다.
- 기록(log)에는 길의 꼴, 상태, 연결 id, 시간만 남긴다. 비밀번호, 토큰, 코드, 가입 요청의 말, 기억의 글을 오류 글에도 넣지 않는다. 예외는 첫 설정 링크를 보이는 줄 하나다.
- 시각은 `Accounts.Now`에서만 받는다. 코드와 토큰은 `crypto/rand`로 만들고, DB에는 `hashOf`의 해시만 둔다.
- 계정을 바꾸는 요청은 같은 트랜잭션 안에서 권한을 다시 본다. 실패 수처럼 남아야 하는 것은 먼저 커밋한 뒤 오류를 돌려준다.
- 화면은 자바스크립트 없이 만든다. 문구와 배치는 승인된 화면 초안 12장을 따르고, 크기는 `style.css` 첫머리의 네 값으로만 정한다. 새 화면은 폭 402, 411, 859, 1032, 1440에서 넘치지 않고 손가락으로 누르는 곳이 44px 이상이다.
- 새 인터페이스와 층을 만들지 않는다. 시험에서 바꿔 끼울 것은 `spaces.go`의 `stillWrites`처럼 함수 칸으로 둔다.
- 「판」 대신 「버전」이라고 쓴다. 개인 환경 이야기와 실제 도메인을 코드, 주석, 문서, 시험에 쓰지 않는다. 예시는 `mem.example.com`, `192.168.0.10`, `203.0.113.10`이다.

## 구조

파일 이름만 적은 것은 `internal/server/` 안의 파일이고, 줄 번호는 0.28.0 기준이다.

### 함정

코드를 읽다 찾은 함정이다. 작업 지시에 꼭 넣는다.

| 함정 | 근거 | 다루는 법 |
| --- | --- | --- |
| 첫 설정 중에도 하루 사본이 돌아 빈 계정 DB의 사본이 생긴다. 다시 켜면 「사본이 있다」며 멈춤으로 간다 | `serve.go:108`, `upkeep.go:36-51` | 사용 상태가 아니면 돌보기를 돌리지 않는다. 계정이 0개인 사본은 자료로 치지 않는다 |
| 듣는 주소가 DB 내용에 달렸는데, DB는 포트를 잡은 뒤에 연다 | `serve.go:68-75` | 먼저 읽기 전용으로 들여다본다(`Look`). 올리기는 지금처럼 포트를 잡은 뒤에 한다 |
| Docker 건강 검사의 Host는 `127.0.0.1:8377`이다. `http`에서 모든 길의 Host를 막으면 컨테이너가 병든 것으로 나온다 | `deploy/Dockerfile:21` | 아래 「기준과 다른 점」 1 |
| `cleanPassword`를 로그인도 쓴다. 새 규칙을 거기 넣으면 이미 정한 비밀번호가 막힐 수 있다 | `logins.go:181`, `256` | 「맞추기」와 「새 비밀번호 규칙」을 나눈다 |
| 치우기는 DB를 키운다. 100건에 422KB였다 | 직접 잼 | 치우기만 하는 고침은 용량 확인에서 뺀다 |
| 기억 하나를 완전히 지워도 빈 쪽이 안 생길 수 있다. 1건은 0바이트, 81건은 365KB가 줄었다 | 직접 잼 | 거절 글에 「여러 건을 지워야 자리가 날 수 있다」를 넣는다 |
| 기억의 JSON 크기로 용량을 어림하면 크게 모자란다. DB가 JSON의 4.6배였다 | 직접 잼(지어낸 1,500건, JSON 1.7MB, DB 7.8MB) | `cloud push`는 임시 DB에 넣어 보고 잰다 |
| 올리기 전 사본(`before-accounts-*`)은 저절로 지워지지 않는다. 「14일까지 이름이 남는다」가 틀린 말이 된다 | `backup.Prune`은 하루 사본만 지운다(`internal/backup/backup.go:165-180`) | `user delete`가 이 사본을 따로 알린다 |
| `connect --code`도 `CleanURL`만 믿고 `http`를 막아 왔다 | `cmd/orbit-mem/cloud_cmd.go:79` | `login`과 같은 물음과 `--allow-http`를 `connect`에도 건다 |
| 사건 기록이 용량 확인을 지나지 않는다. 읽기 전용 연결이 90만 자 `session`을 실어 찾기를 부르면 한 번에 1.8MB, 실패한 읽기는 3.6MB가 늘었다 | 직접 돌림. `internal/memory/events.go:68`, `internal/host/service.go:286-290` | 구조 5의 「기록」 |
| 치우기의 `reason`에 길이 제한이 없다. 작은 기억 5개를 20만 자 까닭으로 치우니 5.2MB가 늘었다 | 직접 돌림. `internal/memory/store.go:1494-1510` | 구조 5의 「통과시킬 것」 |
| 호스트에서 연 포트로 물으면 컨테이너에는 Docker의 중계 주소로 보일 수 있다. `/healthz`의 예외에 들지 않는다 | `deploy/Dockerfile:21` | `start.sh`는 `docker compose exec`로 컨테이너 안에서 묻는다 |
| `StartSession`은 `User.checked`를 본다. `FirstAdmin`과 `SignUp`이 준 `User`에 이 값이 없으면 바로 로그인되지 않는다 | `logins.go:314`, `348` | 두 메서드가 해시를 저장한 뒤 채운다 |

크기는 임시 프로그램으로 쟀다. SQLite 3.54.1에서 `DROP COLUMN`이 되고, 트랜잭션 안에서 아직 커밋하지 않은 크기가 보이며, 재는 데 약 0.02ms가 든다. 5ms 한계에 여유가 크다.

### 바뀔 축

| 바뀔 것 | 근거 | 고른 것 | 고르지 않은 것과 까닭 |
| --- | --- | --- | --- |
| 가입 방식 | 승인된 설계 「바뀔 수 있는 것」 | 계정의 `state` 하나. 방식은 처음 상태만 정한다 | 전략 인터페이스: 갈래가 값 하나라 과하다 |
| 서버 설정 | 같은 표 | `settings` 표와 `Settings` 구조체 하나 | 칸마다 메서드: 명령과 웹이 갈라진다 |
| 관리자가 할 일 | 같은 표 | 길 표에 `needAdmin`, 바꾸는 곳은 `admin.go` | 역할·권한 표: 권한이 하나뿐이다 |
| 주소의 꼴 | 서버와 컴퓨터가 같은 규칙 | `internal/cloudapi/address.go` 하나 | 양쪽에 따로 두기: 지금 네 곳에 흩어져 있다 |
| 저장을 막는 까닭 | 용량, 디스크 | `Room` 함수 하나 | 길마다 검사: 새 쓰기 길이 빠뜨린다 |

### 1. `server.db` 버전 3

#### 표와 칸

```sql
-- users: disabled_at을 지우고 더한다
state       TEXT NOT NULL DEFAULT 'active' CHECK(state IN ('active','waiting','stopped'))
state_at    INTEGER NOT NULL DEFAULT 0
admin       INTEGER NOT NULL DEFAULT 0
note        TEXT NOT NULL DEFAULT ''   -- 가입 요청의 말
signup_from TEXT NOT NULL DEFAULT ''   -- 온 주소의 해시

CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
```

- 「비밀번호 없음」은 상태로 두지 않는다. `password_hash=''`에서 나온다. 화면만 넷으로 보인다.
- `disabled_at`을 보는 질의가 `accounts.go`, `grants.go`, `logins.go`에 열 곳이 넘는다. 승인 대기를 다른 칸으로 더하면 한 곳만 놓쳐도 대기 계정이 들어온다. 칸을 지우면 놓친 질의가 실패한다.
- 승인 대기를 별도 표에 두는 안은 고르지 않았다. 이름의 유일함과 비밀번호 확인을 두 표에서 맞춰야 하고, 승인된 설계의 「계정의 상태를 하나로」와 어긋난다.
- `User`에 `State`, `Admin`, `HasPassword`를 더한다. `--json`의 `disabled`는 남긴다.

#### 가입 요청의 말과 온 주소

- 말은 관리자 화면에만 나온다. 기록과 오류 글에 넣지 않는다.
- 주소는 `hashOf`로 해시만 둔다. 쓰임은 「한 주소에서 5개」를 세는 것 하나다. IPv4는 해시를 거꾸로 맞힐 수 있으므로 감추는 힘은 약하다. 그래서 승인하면 말과 함께 비우고, 거절하면 줄째 지운다.

#### 설정

- 키는 `address`, `address_from`(`given`, `found`, `none`), `signup`, `max_accounts`, `max_bytes`다. 없는 키는 코드의 기본값이다.
- `func (a *Accounts) Settings() (Settings, error)`가 요청마다 질의 한 번으로 읽는다. 명령과 웹이 같은 저장 함수를 쓴다.

#### 올리기

지금은 1에서 2로만 간다(`accounts.go:297`, `305`, `384`).

1. 시작 버전 `from`을 읽어 넘긴다. 사본 확인도 `v != 1`이 아니라 `v != from`으로 본다.
2. 단계를 버전별로 둔다. 1에서 온 DB는 `upgradeFrom1`과 `upgradeFrom2`를, 2에서 온 DB는 `upgradeFrom2`만 거친다.
3. `accountsSchema`는 마지막에 한 번만 돌린다. `upgradeFrom2`는 버전 1에도 있던 `users`만 고친다. 버전 2에서 생긴 표를 고치면 1에서 바로 올릴 때 칸이 겹친다. 이번에는 그럴 칸이 없다.
4. 이름 맞추기(`renameAccounts`)는 1에서 올 때만 한다. 2에서 온 DB의 이름을 다시 바꾸면 안 된다.
5. 전체가 트랜잭션 하나다. 사본 이름은 `before-accounts-3-<시각>.sqlite`다.

같은 트랜잭션에서 다음도 정한다.

- `active` 계정이 하나면 `admin=1`. 아니면 정하지 않고, 관리자가 없는 동안 켤 때마다 안내한다.
- `signup=closed`.
- 멈춘 계정의 `web_sessions`, `password_codes`, `auth_codes`, `connect_codes`를 지운다(`accountsSchema` 뒤에 한다. 버전 1에는 이 표들이 없다). 0.28.0의 중지는 웹 로그인을 지우지 않아서, 올린 뒤 다시 사용하면 옛 로그인이 살아난다.
- 계정이 있으면 `address_from=none`. 「예전부터 주소 없이 돌던 서버」의 표시다. 이 표시가 없으면, 켜기 전에 `user add`를 한 새 서버와 구별할 수 없다(기준 11).
- `max_bytes`: 가장 큰 계정이 200MB를 넘으면 그 두 배.

가장 큰 계정은 `upgrade()`가 트랜잭션을 열기 전에 잰다. `<data>/spaces/*/memory.db`를 읽기 전용으로 열어 쓰는 크기를 잰다. 열리지 않으면 파일 크기를 쓴다. 재지 못했다고 올리기를 막지 않는다.

재는 식은 `sqlitedb.Used(q)` 하나다(`(page_count - freelist_count) × page_size`). 올리기, 저장, 관리자 화면, `cloud push`가 함께 쓴다.

### 2. 서버의 상태

#### 어디에 두나

새 파일 `gate.go`다.

```go
type gate struct {
    ready  atomic.Bool           // 한 번 켜지면 다시 묻지 않는다
    any    func() (bool, error)  // 계정이 하나라도 있는가
    halted string                // 켤 때 정한 멈춤의 까닭. 비면 멈춤이 아니다
    code   string                // 메모리에만
    until  time.Time
}
```

요청마다 이 차례로 본다.

1. `ready`면 바로 지난다. 사용 중인 서버에는 질의가 더해지지 않는다.
2. 계정이 있으면 `ready`를 켜고 지난다.
3. `halted`면 멈춤.
4. `Now()`가 `until`을 지났으면 닫힘, 아니면 첫 설정.

`any`가 오류를 주면(DB가 잠겼을 때 등) 503이고 상태를 바꾸지 않는다. 오류를 「계정이 없다」로 읽지 않는다.

상태를 바꾸는 쪽은 따로 없다. 계정을 만드는 트랜잭션과 시계가 바꾼다. `user add`가 다른 프로세스에서 돌아도 2번이 다음 요청에서 알아챈다.

- 시계는 이미 있는 `Accounts.Now`를 쓴다. 시험은 그 칸을 바꾼다. `until`은 `time.Time`으로 두어 벽시계가 바뀌어도 5분이 변하지 않게 한다.
- `gate`는 `WithSetup(...)` 옵션으로 켠다. 옵션이 없으면 늘 사용 상태다. 지금의 시험은 계정 없이도 서버를 만들므로 그대로 돈다.
- 5분은 `srv.Serve` 바로 앞에서 `Open()`이 코드를 만들며 센다.

#### 멈춤의 판정

켤 때 한 번 본다. 계정이 0개이고 다음 가운데 하나면 멈춤이다.

- `spaces/` 아래에 기억 DB나 사본이 있다.
- `backups/`의 사본 가운데 계정이 1개 이상인 것이 있다. 열리지 않는 사본도 자료로 친다.

#### 길을 막는 법

막는 것이 기본이고, 열어 둘 길만 적는다. 새 길을 더하면 저절로 막힌다.

| 새 `need` | 길 | 뜻 |
| --- | --- | --- |
| `needAlways` | `/healthz` | 어떤 상태든 답한다 |
| `needAsset` | `/style.css` | 어떤 상태든 답한다. 머리글과 Host는 화면과 같다 |
| `needSetup` | `GET·POST /setup` | 상태에 따라 폼, 닫힘, 멈춤, 「이미 끝났습니다」 |
| `needAdmin` | 사용자, 설정 | 웹 로그인과 관리자 표시. 관리자가 아니면 404 |

- 차례는 Host 확인, 상태 확인, 지금의 확인이다. 토큰보다 상태를 먼저 본다. 401을 주면 컴퓨터가 「다시 로그인하세요」로 잘못 안내한다.
- 막는 답은 길의 종류에 맞춘다. 화면은 HTML, OAuth는 `temporarily_unavailable`, `/v1`과 `/mcp`는 새 코드 `not-ready`다. 지금 세 곳에 흩어진 거절 함수(`web.go:139`, `oauth.go:389`, `remote.go:66`)를 `turnAway(need)` 하나로 모은다.
- `/healthz`는 늘 200이고 `{"ok":true,"state":"setup","left":212}`다. `state`는 `setup`, `closed`, `halted`(멈춤), `open`(사용 중), `unknown`(상태를 읽지 못함)이고 `left`는 `setup`일 때만 있는 남은 초다. 코드는 넣지 않는다.
- `not-ready`의 HTTP 상태는 503이다. 설정이 끝난 뒤의 `/setup`은 `/login`으로 넘기고 「이미 설정이 끝났습니다」를 알림으로 보인다.

#### 관리자를 하나만 만들기

`func (a *Accounts) FirstAdmin(in FirstAdmin, until time.Time) (User, error)`

1. 처리하는 쪽이 코드를 고정 시간으로 견준다. 틀리면 비밀번호를 재지 않는다.
2. 이름과 비밀번호 규칙을 보고 해시를 잰다.
3. 쓰기 트랜잭션에서 `users`가 비었는지와 `until`을 다시 본다. 해시를 기다리는 사이 5분이 지난 요청도 여기서 막힌다.
4. 계정, 공간, `admin=1`, 가입 방식을 함께 적는다.

명령이 쓰는 `AddUser`도 같은 트랜잭션에서 `users`가 비었으면 `admin=1`로 만든다. `admin`을 적는 곳은 `FirstAdmin`, `AddUser`, `SetAdmin`, 올리기뿐이다. `SignUp`은 적지 않고, 활성 관리자가 없으면 거절한다. 쓰기 트랜잭션은 시작할 때 잠금을 잡으므로(`internal/sqlitedb/sqlitedb.go`의 `_txlock=immediate`) 프로세스가 달라도 한 줄만 관리자가 된다.

### 3. 관리자의 길과 메서드

모두 `admin.go`에 둔다. 첫 줄에서 `adminOf(tx, token)`을 부른다. 웹 로그인이 살아 있고 `state='active'`이며 `admin=1`인지 그 트랜잭션에서 읽는다.

| 메서드 | 받는 것 | 안에서 다시 확인하는 것 |
| --- | --- | --- |
| `Approve` | 토큰, 계정 id | 대상이 `waiting`. 말과 주소를 비운다. 계정 수 한계는 보지 않는다 |
| `Deny` | 토큰, 계정 id 여럿 | 모두 `waiting`인 줄만 지운다 |
| `Invite` | 토큰, 이름 | 이름이 비었는지. 계정과 비밀번호 코드를 함께 만든다 |
| `LinkFor` | 토큰, 계정 id, 관리자 비밀번호, 주소 | 대상이 `active`이고 관리자가 아님. 비밀번호를 확인한 뒤 바뀌지 않았는지(`stillChecked`) |
| `Stop`, `Resume` | 토큰, 계정 id | 자기 자신이 아님. 마지막 관리자가 아님 |
| `ChangeSettings` | 토큰, 설정 | 값의 범위 |
| `ChangePassword`(`logins.go`) | 토큰, 지금·새 비밀번호, 주소 | 관리자가 아니어도 된다. 지금 로그인만 남기고 나머지를 끝낸다 |

- 명령이 쓰는 `SetDisabled`, `SetAdmin`, `DeleteUser`, `SaveSettings`는 계정 id만 받는다. 웹과 명령은 같은 안쪽 함수(`setState(tx, …)`)를 부른다. 「마지막 관리자」 규칙은 이 안쪽에만 둔다. 대상이 활성 관리자이고 그 변경으로 1명 이상이던 활성 관리자가 0명이 될 때만 거절한다. 관리자가 0명인 옛 서버에서는 계정을 멈추고 지울 수 있어야 한다.
- 중지할 때는 웹 로그인과 아직 쓰지 않은 코드 세 종류를 지운다. 지금의 `SetDisabled`(`accounts.go:548`)는 지우지 않아서, 다시 사용하면 옛 웹 로그인이 살아난다.
- 비밀번호 링크의 수명은 `NewPasswordCode`가 트랜잭션 안에서 정한다. 비밀번호가 없으면 24시간, 있으면 30분이다. `ChangePassword`는 그 계정의 `password_codes`와 `auth_codes`를, `SetAdmin(on)`은 `password_codes`를 지운다. 지우지 않으면 앞서 만든 링크로 비밀번호를 다시 바꾸거나 관리자 계정에 들어갈 수 있다.
- 화면의 이름, 관리자 여부, 대기 건수는 `guardPage`가 요청에 실어 `newView`가 꺼낸다. 지금은 화면마다 `v.User`를 적어서 연결 목록에만 이름이 있다(`web_pages.go:211`).
- 만든 링크는 POST의 답 화면에 바로 보인다. 주소에 실어 넘기지 않는다.

`TestSource`(`access_test.go:368`)에 다음을 더한다.

- 확인하지 않는 메서드 목록에 `SetAdmin`, `DeleteUser`, `SaveSettings`.
- `inTx`와 `db`를 쓸 수 있는 파일에 `admin.go`, `settings.go`, `signup.go`.
- `setState`, `dropUser`는 `accounts.go`, `admin.go`, `upkeep.go`에서만.
- `FirstAdmin`은 `web_setup.go`에서만.

`user delete`의 차례는 이렇다.

1. 사람의 확인을 먼저 받는다.
2. 쓰기 트랜잭션 안에서 `state='stopped'`와 마지막 관리자 규칙을 다시 본다.
3. 같은 트랜잭션에서 공간 폴더의 이름만 `spaces/.gone-<id>`로 바꾸고 줄을 모두 지운 뒤 커밋한다. 커밋하지 못하면 이름을 되돌린다.
4. 커밋한 뒤에 `.gone-<id>`를 지운다.

도중에 멈춘 `.gone-*`은 `serve`가 켤 때와 다음 `user delete`가 정리한다. 계정 줄이 남아 있으면 이름을 되돌리고, `audit`에 그 공간을 지웠다는 기록이 있으면 지운다. 둘 다 없으면(계정 DB를 잃은 서버) 건드리지 않는다. 정리도 쓰기 트랜잭션 안에서 한다. 되돌릴 자리에 폴더가 이미 있으면 어느 쪽도 지우지 않고 기록에 알린다. 멈춤의 판정은 `.gone-*`을 자료로 세지 않는다.

웹의 길은 다음과 같다. 보는 것은 `GET`, 바꾸는 것은 `POST`다.

| 길 | 하는 일 |
| --- | --- |
| `/users`, `/users/new`, `/users/{id}` | 목록, 추가, 한 사람 |
| `/users/{id}/approve`, `/deny`, `/link`, `/stop`, `/resume`, `/users/deny-all` | 한 가지씩. 거절, 링크, 중지, 모두 거절은 `GET`이 확인 화면이다 |
| `/settings` | 가입 방식, 계정 수(1~10,000), 용량(10~100,000MB). 0은 받지 않는다 |
| `/account` | 비밀번호 바꾸기 |

### 4. 주소

#### 한 규칙

`internal/cloudapi/address.go`에 주소의 한 꼴(소문자, 기본 포트 뺌)과 `Exposed()`(암호화되지 않고 자기 컴퓨터도 아님)를 둔다. 다음 넷이 이것을 부른다.

- `public.go:48`, `consent.go:89`
- `internal/cloud/client.go:76`, `internal/cloud/login.go:78`

`CleanURL`이 지금 받는 길 붙은 주소(`https://x/y`)는 계속 받는다. 공개 주소는 전처럼 길을 받지 않는다. 받는 범위는 줄이지 않는다.

#### 정하는 한 곳

```go
func Look(dir string) (Standing, error)  // 읽기 전용. 버전, 계정 수, 저장한 주소
func Decide(o AddressOptions, now Standing, find func() (netip.Addr, bool)) (Decision, error)
type Decision struct { Listen string; Public *PublicURL; From string; Was string }
```

위에서부터 맞는 줄을 쓴다.

| 경우 | 공개 주소 | `--listen`이 없을 때 듣는 곳 |
| --- | --- | --- |
| `--public-url`이 `https`나 `localhost` | 준 주소 | `127.0.0.1:8377`(0.28.0과 같다) |
| `--public-url`이 그 밖의 `http` | 준 주소 | 모든 주소의 그 포트 |
| 계정이 있고, 버전 1·2이거나 `address_from=none`이다 | 없음 | `127.0.0.1:8377`(0.28.0과 같다) |
| 저장한 주소가 사람이 준 것 | 저장한 주소 | 위 두 줄의 규칙 |
| 그 밖 | 찾은 IP. 못 찾으면 `localhost` | 그 IP의 8377 |

- 계정이 0개면 `address_from`과 상관없이 첫 설정으로 간다.
- `Look`은 파일이 없을 때만 새 서버로 본다. 그 밖의 오류면 켜지 않고 까닭을 보인다.
- 계정이 있고 전에 찾은 IP로 돌던 서버는 IP를 못 찾아도 `localhost`로 내려가지 않는다. 10초 동안 다시 찾고, 그래도 없으면 까닭을 남기고 코드 1로 끝낸다. 부팅 때 망보다 먼저 켜진 서버를 systemd와 Docker가 다시 켠다.
- 찾은 IP가 앞과 다르면 `Decision.Was`에 옛 주소를 담아 기록에 알린다. 연결한 컴퓨터에서 `orbit-mem login <새 주소>`를 하라고 적는다.
- `--public-url none`은 저장한 주소를 지우고 0.28.0처럼 화면 없이 돈다.
- `--listen`을 주면 늘 그대로 듣는다. 주소를 찾을 때는 듣는 곳을 따른다. 자기 컴퓨터면 `localhost`, 한 IP면 그 IP, 모든 주소면 찾은 IP다. 포트는 실제로 잡은 것이다.
- `--tls-cert`가 있으면 찾은 주소의 앞은 `https`다.
- 찾기는 UDP 소켓을 바깥 주소로 맞추고 자기 주소를 읽는다. 패킷은 나가지 않는다.
- 켤 때마다 쓴 주소를 `settings`에 적는다. `user password` 명령이 다른 프로세스에서 링크를 만들려면 이 값이 필요하다.
- 0.28.0의 동작이 바뀌지 않는 조건은 셋째 줄이다. 이때는 화면이 없고, Host를 보지 않고, `X-Forwarded-For`도 전처럼 다룬다.

#### Host와 손님의 주소

- 공개 주소가 자기 컴퓨터면 `localhost`, `127.0.0.1`, `[::1]`을 같은 이름으로 본다. 이때 `/v1`의 Host는 전처럼 보지 않는다.
- 공개 주소의 꼴(`https`, `http`, 없음)이 앞과 달라지면 켤 때 기록에 경고한다.
- `/healthz`는 이 기계(루프백)에서 왔고 Host가 자기 컴퓨터의 이름이면 답한다. 이미지의 건강 검사가 쓴다.
- 그 밖의 `http` 공개 주소면 모든 길이 Host를 본다. `https`이거나 없으면 0.28.0과 같다.
- `remoteAddr`(`http.go:186`)를 `Server`의 메서드로 바꾼다. 부르는 곳은 여섯이다.

| 조건 | `X-Forwarded-For` |
| --- | --- |
| `--trusted-proxy`가 있다 | 그 주소나 대역에서 온 것만 믿는다 |
| 공개 주소가 `http` | 믿지 않는다 |
| 그 밖 | 0.28.0과 같다(사설·자기 컴퓨터에서 온 것을 믿는다) |

### 5. 용량과 디스크

#### 재고 거절하는 곳

「모든 쓰기 길에서 지켜야 할 것」은 한 문장이다. 저장이나 고침이 끝났을 때 쓰는 크기가 용량을 넘거나 디스크가 1GB보다 적게 남으면, 그 트랜잭션은 되돌려진다.

- `memory.Store`에 `Room func(used int64) error`를 더한다. 없으면 보지 않는다. 로컬 제품은 바뀌지 않는다.
- `Store.inTx`(`internal/memory/revert.go:318`)가 커밋 앞에서 크기를 재어 부른다. 지키는 기억을 보는 자리(`keepGuarded`)와 같은 곳이다.
- `ImportWith`는 트랜잭션을 따로 연다(`internal/memory/transfer.go:89`). 커밋 앞에서 같은 함수를 부른다.
- 도구 길은 `host.Service`가 저장소를 스스로 연다. `host.Options`에 `Room`을 더해 `setUp`(`internal/host/ops.go:161` 언저리)이 넘긴다. JSON 계약은 그대로다.
- 서버는 `spaces.write`와 `spaces.call`에서 `Room`을 만든다. 용량은 `Accounts.LimitOf(id)`가 준다. 관리자는 제한 없음이다. 디스크는 `spaces.free` 함수 칸으로 재고, 시험이 바꿔 끼운다.
- 빈자리를 재는 코드는 `internal/pack`에 이미 있다(`machine_unix.go`, `machine_windows.go`). 작은 패키지로 옮겨 둘이 함께 쓴다.

#### 통과시킬 것

- 완전히 지우기: `Forget`은 `inTx`를 쓰지 않아 저절로 지난다(`internal/memory/forget.go:136`).
- 치우기: 고침의 입력이 `action=remove`, id, `expectedVersion`, 500자 이하의 `reason`뿐일 때 용량을 보지 않는다. 그 밖의 칸이 하나라도 있으면 저장과 똑같이 본다. 뺄 것이 아니라 받을 것을 적은 목록으로 확인한다. 용량을 보지 않을 때도 디스크의 빈자리가 100MB보다 작으면 거절한다. 500자 제한은 서버의 이 예외에만 있고 로컬 제품의 치우기는 바뀌지 않는다.
- 서버 자신의 일(`maintain`): `Room`을 걸지 않는다. 하루 사본만 디스크를 보고, 빈자리에서 그 DB의 크기를 뺀 값이 1GB보다 클 때만 만든다. 사람이 시킨 백업은 한다.

#### 기록

`RecordEvent`(`internal/memory/events.go:68`)와 `host.fail`은 `inTx`를 지나지 않고 바로 쓴다.

- `RecordEvent`도 `Room`을 본다. 거절되면 그 사건만 버리고 부른 일은 그대로 끝낸다. 찾기가 실패하지 않는다.
- 서버는 도구를 부르는 요청의 `host`, `session`, `agent`가 각각 256바이트를 넘으면 400으로 거절한다. 계약의 꼴은 바뀌지 않는다.

#### 오류와 답

| 길 | 답 |
| --- | --- |
| 도구(`/v1/call`, `/mcp`) | 지금의 도구 오류. 까닭이 글로 간다. 0.28.0 컴퓨터도 그대로 보인다 |
| `/v1/import` | 422와 새 코드 `full`. 0.28.0은 모르는 코드면 글을 보인다(`internal/cloud/client.go:149`) |
| 화면 | 가입 폼의 알림, 관리자 화면의 띠 |

읽기 전용일 때처럼 컴퓨터에 대신 저장하지는 않는다. 그 길은 `ErrReadOnly`에만 있다(`internal/mcpserver/server.go:1021`).

#### `cloud push`가 먼저 견주기

- 새 길 `GET /v1/room`(`needRead`): `{"used":…,"limit":…,"left":…}`. 제한이 없으면 `limit`이 0이다.
- 컴퓨터의 차례는 이렇다.
  1. 받기를 한 번 해서 사본을 맞춘다.
  2. 남은 자리를 묻는다. 제한이 없으면 3을 건너뛴다.
  3. 서버에 없는 기억만 임시 DB에 `ImportWith`로 넣고 쓰는 크기를 잰다. 빈 DB의 크기(약 389KB)를 빼고 10%를 더한다. 1,500건에 0.6초였다.
  4. 넘으면 하나도 보내지 않는다.
- 0.28.0 서버는 이 길이 없어 404다. `ErrNotServer`면 모르는 것으로 보고 전처럼 보낸다.
- 어림이 틀려 도중에 막힐 수 있다. 컴퓨터의 기억은 모두 보낸 뒤에만 빼므로(`internal/cloud/push.go:119-143`) 기억은 잃지 않는다. 다만 지금의 `importIn`은 연결과 고정의 오류를 버리고 200으로 답한다. 용량과 디스크의 오류만은 돌려주어 컴퓨터가 빼지 않게 한다.

### 6. 가입

새 파일 `signup.go`의 `SignUp(name, password, note, address)`다. 싼 확인부터 한다.

1. 가입 방식. 받지 않음이면 404.
2. 이름, 비밀번호, 말의 규칙. 여기서 떨어지면 세지 않는다.
3. 시도 제한. 주소마다 1시간 10번을 먼저 보고, 지난 것만 전체 60번에 센다.
4. 이미 있는 이름인지, 계정 50개, 대기 100개, 한 주소의 대기 5개, 디스크.
5. 가입끼리의 자리 하나를 잡고, 그다음 로그인과 나눠 쓰는 자리 둘 가운데 하나를 잡아 해시를 잰다. 각각 5초까지 기다린다.
6. 쓰기 트랜잭션에서 1과 4를 다시 보고 적는다.

- 가입은 로그인의 자리를 하나까지만 쓰므로 로그인용이 늘 하나 남는다(기준 25).
- 시도 횟수는 메모리에 둔다. 지금의 `limiter`를 그대로 쓴다. 서버를 다시 켜야 풀리는데 그것은 손님이 할 수 없다. DB에 두면 주소가 남는다.
- 대기 요청의 수는 DB에서 센다. 다시 켜도 이어져야 한다.
- 비밀번호 규칙은 `newPassword(name, text)`에 모은다. 8~128자, 아이디와 다름, 흔한 것 아님을 본다. 첫 설정, 가입, 링크, 내 계정이 함께 쓴다. 로그인은 `normalPassword`로 꼴만 맞춘다.
- 승인 대기는 `judge`(`logins.go:281`)가 비밀번호가 맞을 때만 `ErrWaiting`으로 알린다. 실패로 세지 않는다. 웹, `orbit-mem login`, 앱이 모두 이 길을 지난다.
- 첫 컴퓨터의 「읽기·쓰기」는 `consentLogin`(`oauth.go:307`)에서 정한다. 컴퓨터이고, 이어 가는 연결이 아니고, `u.Devices==0`일 때다.
- 30일 지난 요청은 돌보기가 지운다.

### 7. 컴퓨터 쪽

#### `login <새 주소>`

1. 주소를 고르고, 암호화되지 않으면 알리고 묻는다. 아직 아무것도 보내지 않았다.
2. 새 주소의 로그인 안내를 읽는다.
3. 브라우저로 로그인한다. 요청에 지금의 연결 id를 싣는다. 옛 토큰은 보내지 않는다.
4. 모르는 연결이면 서버가 비밀번호 확인 뒤 `access_denied`로 돌려보낸다(`oauth.go:314-318`). 컴퓨터는 아무것도 바꾸지 않는다.
5. 폴더를 잠근 뒤에 코드를 토큰으로 바꾼다. 연결 id와 계정이 같을 때만 `account.json` 하나를 바꾼다.

고칠 곳은 둘이다. `login_cmd.go:81`의 막음을 없애고, `Dir.LogIn`(`internal/cloud/login.go:441`)의 「같은 서버」 확인을 주소를 옮기는 때에만 풀고 `URL`도 바꾼다. 고른 것, 사본, 권한 파일은 건드리지 않는다. 「끊고 다시 연결하세요」라고 안내하던 글(`login_cmd.go:95`)도 `login <새 주소>`로 고친다.

#### 로그인 뒤의 물음

- 지금은 로그인을 기다리는 쪽이 자기 버퍼로 입력을 읽고(`login_cmd.go:215`), 다른 물음도 저마다 새 버퍼를 만든다(`cloud_cmd.go:91`, `221`). 앞에서 읽어 둔 줄이 사라진다.
- 명령 하나에 줄 읽기 하나(`typed`)를 둔다. `http` 물음, 주소 붙이기, 무엇을 둘지의 물음이 같은 통로에서 받는다. 통로는 로그인의 시간 제한이 아니라 명령이 끝날 때까지 산다.
- 묻기 전에 이미 온 줄은 버린다. 늦게 붙인 주소가 답이 되지 않는다. 모르는 답은 다시 묻고, Enter는 3이다.
- 1과 2는 `cloudChoose`와 `cloudPush(yes=true)`를 부른다. `yes`를 주어야 `saidYes`가 입력을 또 읽지 않는다.
- 이 폴더의 제품을 모르면 원격 저장소로, 그것도 없으면 2번을 빼고 묻는다.

### 8. 고칠 것과 그대로 둘 것

고칠 것은 위에 적은 것 말고 셋이다.

- `web_pages.go`에 화면을 더 쌓지 않는다. `web_setup.go`, `web_signup.go`, `web_admin.go`로 나눈다.
- 길을 더하는 작업은 `access_test.go`의 길 표와 요청 목록도 고친다.
- `main.go`의 머리 주석과 `docs/server.md`의 「가입 화면은 없다」.
- 0.29.0의 명령은 버전 2 파일을 열지 않는다. 지금 규칙 그대로다.

그대로 둘 것은 공간을 여는 네 길, `Identity`, 토큰과 허락의 규칙, `limiter`, 기억 DB 스키마 9, 호스트 계약, 함께 주는 Caddy 구성이다.

과한 설계로 보고 뺀 것:

- 가입 방식의 인터페이스, 역할 표, 설정의 알림이나 캐시
- 상태를 DB에 저장하기, 5분을 재는 별도 고루틴
- 시도 횟수 표

모자란 설계로 보고 더한 것:

- 거절 답 한 곳, 크기 재기 한 곳, 주소 규칙 한 곳, 마지막 관리자 규칙 한 곳

## 작업

### T1: 계정 DB 버전 3

- 역할: orbit-code:worker-deep. 리뷰: orbit-code:reviewer
- 파일: `accounts.go`, `grants.go`, `logins.go`, 새 `settings.go`·`admin.go`, `internal/sqlitedb`, `cmd/orbit-mem-server/main.go`, `internal/i18n/locales/*/server.json`, `access_test.go`(TestSource), `testdata/`에 버전 2 고정본
- 끝 기준: 버전 1과 2의 `server.db`가 한 번에 3이 되고, 대기·중지 계정이 로그인과 토큰의 모든 길에서 막힌다.
- 두 번에 나눠 커밋하고 따로 리뷰한다: (가) 올리기, 상태, 설정, 비밀번호 규칙. (나) `FirstAdmin`, `AddUser`의 첫 관리자, 관리자 메서드, 삭제, 명령, `LimitOf`.
- 할 것
  - 구조 1과 3의 메서드 전부, 구조 2의 `FirstAdmin`과 `AddUser`, 구조 5의 `LimitOf(id)`. 화면과 길은 T4와 T6이 더한다.
  - 비밀번호 규칙 `newPassword(name, text)`(8~128자, 아이디와 다름, 흔한 것 아님)와 `normalPassword`. 흔한 것은 되풀이, 이어지는 글자, 손으로 적은 약 100개다.
  - `NewPasswordCode`의 수명(비밀번호가 없으면 24시간, 있으면 30분). `user password`는 저장한 주소를 알면 코드와 링크를, 모르면 코드와 지금의 안내를 보인다.
  - 명령 `user admin <이름> on|off`, `user delete <이름>`(이름을 다시 치게 묻고, `--yes`로 건너뛴다), `signup open|request|closed`. `user list`에 관리자와 상태를 보인다.
  - 관리자가 없는 버전 3 DB면 `serve`가 켤 때마다 안내 한 줄을 남긴다.
- 시험: AC-28(토큰과 로그인의 몫), 29(명령), 30, 31(메서드), 32, 33. 버전 1에서 바로 올린 꼴이 새로 만든 꼴과 같다. 0.28.0의 웹 로그인, 컴퓨터 토큰, 앱 토큰이 올린 뒤에도 통한다. 15자 규칙으로 정한 비밀번호와, 새 규칙이 막는 옛 비밀번호로 로그인된다. 활성 관리자 1명이 0명이 되는 변경은 모두 거절하고, 관리자가 0명인 서버에서는 멈추고 지울 수 있다. `FirstAdmin`과 `AddUser`를 두 프로세스로 동시에 불러도 관리자가 하나다. 확인을 묻는 사이 다시 사용한 계정은 지워지지 않는다. 지우는 도중 멈춘 폴더가 정리된다. 비밀번호를 바꾸거나 관리자가 되면 앞서 만든 링크가 죽는다. 중지했던 계정의 옛 웹 로그인이 올린 뒤 다시 사용해도 살아나지 않는다. AC-19(명령).
- 명령: `go test ./internal/sqlitedb`, `make test-affected PKG='./internal/server ./cmd/orbit-mem-server ./internal/i18n'`

### T2: 주소 규칙

- 역할: orbit-code:worker. 리뷰: orbit-code:reviewer. T1과 함께
- 파일: 새 `internal/cloudapi/address.go`, 새 `internal/server/address.go`, `public.go`, `consent.go`, `internal/cloud/{client,login}.go`
- 끝 기준: `Decide`와 주소 규칙의 표 시험이 통과하고, 지금의 시험이 하나도 바뀌지 않는다.
- 할 것: 구조 4의 「한 규칙」과 `Look`, `Decide`, IP 찾기. `Look`은 버전 1·2·3을 모두 읽는다. 버전 3의 `settings` 표와 `state` 칸은 구조 1의 SQL을 그대로 믿고, 시험은 그 SQL로 만든 파일을 쓴다. `http`는 아직 열지 않는다. 거절은 `address.go`가 아니라 부르는 두 쪽(`public.go`, `internal/cloud/client.go`)에 두어, T4와 T7이 자기 쪽만 고치게 한다.
- 시험: `Decide`의 모든 줄, 계정 0개에 `address_from=none`, `Look`의 오류, 쓰던 서버가 IP를 못 찾을 때, 주소의 꼴(대문자, 기본 포트, IPv6, 길이 붙은 것), 지금 받던 주소가 모두 그대로 받아지는 것
- 명령: `make test-affected PKG='./internal/cloudapi ./internal/cloud ./internal/server'`

### T3: 용량과 디스크

- 역할: orbit-code:worker-deep. 리뷰: orbit-code:reviewer. T1 뒤
- 파일: `internal/memory/{store,revert,transfer}.go`, `internal/host/{service,ops}.go`, `internal/pack`의 빈자리 재는 코드를 옮길 작은 패키지, `spaces.go`, `import.go`, `upkeep.go`, `http.go`, `routes.go`, `internal/cloudapi/api.go`, `server.json`
- 끝 기준: 넘치는 저장과 고침이 어느 길로 와도 되돌려지고, 찾기·읽기·치우기·완전히 지우기는 된다.
- 할 것: 구조 5(컴퓨터 쪽 견주기는 T7). 파일에 `internal/memory/events.go`, `internal/host/service.go`의 기록, `access_test.go`를 더한다. `GET /v1/room`. 1GB보다 작으면 켤 때 기록에 알린다. 하루 사본을 건너뛰면 기록에 남긴다.
- 시험: AC-23, 24(화면 띠 빼고). 도구 표의 모든 쓰는 도구와 `/v1/import`를 용량이 찬 계정으로 부른다. 찬 계정의 찾기가 기록성 쓰기(`internal/memory/metric.go`) 때문에 실패하지 않는다. 치우기에 다른 칸이나 긴 까닭을 실으면 거절한다. 찬 계정과 읽기 전용 연결로 긴 `session`을 여러 번 보내도 DB가 늘지 않는다. 받기 도중 연결을 넣다가 용량이 차면 422다. 로컬 제품에서는 아무것도 재지 않는다. 저장 한 번에 더해지는 시간이 5ms보다 작다(벤치마크로 한 번 재서 보고하고 시험에는 넣지 않는다).
- 명령: `go test ./internal/memory -run '<이 작업이 더하거나 고친 시험의 이름>'`, `go test ./internal/pack`, `make test-affected PKG='./internal/host ./internal/server ./internal/cloudapi ./internal/i18n'`

### T4: 첫 설정과 서버의 상태

- 역할: orbit-code:worker-deep. 리뷰: orbit-code:reviewer. T2, T3 뒤
- 파일: 새 `gate.go`·`web_setup.go`, `routes.go`, `http.go`, `web.go`, `web_pages.go`, `oauth.go`, `remote.go`, `upkeep.go`, `public.go`, `web/{setup,closed}.html`과 로그인·비밀번호 화면, `style.css`, `cmd/orbit-mem-server/{serve,main}.go`, `internal/cloudapi/api.go`(`not-ready`), `{server,web}.json`
- 끝 기준: 빈 폴더로 켜 나온 링크로 관리자를 만들고, 5분이 지나면 닫히며, 동시에 보내도 관리자가 하나다.
- 할 것: 구조 2, 구조 4의 듣기·Host·손님 주소·`--trusted-proxy`, 서버 쪽 `http` 열기와 두 화면의 알림(자기 컴퓨터와 `https`에는 없음), `/password?code=`가 코드를 받아 폼에 싣기, 첫 설정을 마친 「연결 관리」의 연결 방법 안내. 링크 줄은 `serve`의 표준 출력에 한 번만 쓴다. 코드 넣는 칸과 멈춤 화면도 만든다. 로그인 화면에는 「비밀번호를 잊었으면 관리자에게 링크를 받으세요. 관리자는 서버에서 user password 명령으로 만듭니다.」를 넣는다. 파일에 `access_test.go`를 더한다.
- 리뷰의 첫 항목: 코드, 5분, 「계정이 없다」를 같은 트랜잭션에서 보는가.
- 시험: AC-1~5, 7~12, 14, 15, 13의 화면 알림. 상태마다 모든 길을 부르는 표. 첫 설정과 `user add`를 두 프로세스로 동시에. 닫힌 서버를 다시 켜면 첫 설정. 벽시계를 돌려도 5분이 그대로. 계정을 읽지 못할 때 상태가 바뀌지 않는다. AC-6은 프로그램이 끝나지 않는 것까지만 여기서 보고 실제 Docker는 T9가 본다. AC-36과 37은 이 작업의 화면 몫. 폼의 아이디와 비밀번호 칸이 비밀번호 관리자에게 맞는 `autocomplete`를 가진다.
- 명령: `make test-affected PKG='./internal/server ./cmd/orbit-mem-server ./internal/i18n'`

### T5: 가입

- 역할: orbit-code:worker-deep. 리뷰: orbit-code:reviewer. T4 뒤
- 파일: 새 `signup.go`·`web_signup.go`, `logins.go`, `oauth.go`, `consent.go`, `routes.go`, `upkeep.go`, `web/{signup,login,consent}.html`, `{server,web}.json`
- 끝 기준: 가입 방식 셋이 표대로 되고, 한계마다 하나 넘는 요청이 거절된다.
- 할 것: 구조 6. 허락 화면의 가입 링크, 가입을 마친 뒤 「처음 하던 연결을 다시 하세요」, 첫 컴퓨터의 「읽기·쓰기」. 바로 가입을 마치면 로그인된 채로 「연결 관리」가 열린다. 가입 요청을 마치면 로그인 화면에 알림이 나온다. 파일에 `access_test.go`를 더한다.
- 시험: AC-19, 20, 22, 24의 가입 거절, 25, 34의 서버 몫, 36과 37의 이 작업 몫. 활성 관리자가 없는 서버의 가입은 거절된다. 한계 표의 줄마다 하나씩. 대문자만 다른 아이디. 가입 20개를 함께 보내는 동안의 로그인. 받지 않음으로 바꾸는 순간 도착한 가입은 적히지 않는다. 앱의 첫 연결은 읽기 전용이 먼저다.
- 명령: `make test-affected PKG='./internal/server ./internal/i18n'`

### T6: 관리자와 내 계정 화면

- 역할: orbit-code:worker. 리뷰: orbit-code:reviewer(인증을 꼭 본다). T5 뒤
- 파일: 새 `web_admin.go`, `web.go`, `web_pages.go`, `routes.go`, `spaces.go`(계정마다 쓴 크기를 읽는 함수), `access_test.go`, `web/{layout,users,user,link,settings,account}.html`, `style.css`, `web.json`
- 끝 기준: 관리자가 아니면 사용자와 설정의 모든 길이 404이고, 승인부터 중지까지 웹에서 된다.
- 할 것: 구조 3의 길과 화면, 로그인한 화면의 메뉴와 대기 건수, 디스크 알림 띠, 요청의 「모두 거절」. 확인이 필요한 일(중지, 거절, 비밀번호 링크)은 지금의 「연결 해제」처럼 확인 화면을 거친다.
- 시험: AC-19(웹에서 바꾸기), 21, 24(띠), 26~31. 관리자 표시를 뺀 뒤 남은 로그인. 다른 관리자의 링크 만들기. AC-36, 37의 이 작업 몫.
- 명령: `make test-affected PKG='./internal/server ./internal/i18n'`

### T7: 컴퓨터

- 역할: orbit-code:worker. 리뷰: orbit-code:reviewer. T2, T3 뒤, T4와 함께
- 파일: `cmd/orbit-mem/{login_cmd,cloud_cmd,tty}.go`, `internal/cloud/{client,login,push}.go`, `{cloud,cli}.json`
- 끝 기준: 주소를 옮겨도 연결이 이어지고, 연결 뒤의 물음에 답하면 기억이 서버로 간다.
- 할 것: 구조 7, 구조 5의 `cloud push`가 먼저 견주기, 컴퓨터 쪽 `http` 열기와 `login`·`connect`의 물음과 `--allow-http`. 읽기 전용으로 연결했을 때의 안내.
- 시험: AC-13, 18, 23의 `cloud push`, 34, 35. 연결 번호나 계정이 다른 답이면 아무것도 바꾸지 않는다. 로그인을 기다리며 친 줄이 다음 물음의 답이 되지 않는다. 0.28.0 서버(`/v1/room` 없음)로 보내기. 훅의 받기는 묻지 않는다. 용량이 찼다는 답을 받은 `memory_save`가 까닭을 답하고 로컬에 저장하지 않는다.
- 여기서는 컴퓨터 쪽만 본다. 실제 `http` 서버와의 연결과 AC-34의 처음부터 끝까지는 T9가 본다.
- 명령: `make test-affected PKG='./internal/cloud ./internal/mcpserver ./cmd/orbit-mem ./internal/i18n'`

### T8: 설치와 안내

- 역할: orbit-code:infra-ops(`deploy/`), 이어서 orbit-code:writer(문서). 리뷰: orbit-code:reviewer. T4, T6, T7 뒤
- 파일: 새 `deploy/start.sh`, `deploy/compose.ip.yaml`, 그 시험 `scripts/start_test.sh`, `deploy/{compose,compose.behind-proxy}.yaml`, `Dockerfile`, `orbit-mem-server.service`, `docs/server.md`, `README.md`, 버전 파일 셋
- 끝 기준: `start.sh`가 첫 설정 중, 닫힌 뒤, 끝난 뒤에 맞게 답하고, 안내서의 명령이 그대로 돈다.
- 할 것: 설계 「설치 스크립트」. 상태는 `docker compose exec -T orbit-mem-server wget -qO- http://127.0.0.1:8377/healthz`로, 링크는 `docker compose logs`의 마지막 링크 줄로 읽는다. IP는 8377번 포트를 여는 구성, 도메인은 지금의 Caddy 구성, 80·443번을 쓰는 웹 서버가 있으면 `compose.behind-proxy.yaml`이다. 묻지 않고 돌릴 수 있게 `sh deploy/start.sh <주소>`도 받는다. 안내서는 첫 설정, 가입, 관리자, 도메인 붙이기, `http`의 위험, 질의 문자열을 기록에서 지우는 법, 관리자와 서버를 돌리는 사람이 볼 수 있는 것, `docker run`으로 켤 때 `--public-url`이 꼭 필요한 것, 올리기(옛 서버를 먼저 멈추기, 1GB, 관리자, 되돌리기)를 고친다. `scripts/start_test.sh`는 `Makefile`의 `release-check`에 넣는다.
- 시험: `sh scripts/start_test.sh`(가짜 `docker`로 세 상태와 주소 고르기), `scripts/release.sh --check-versions`, `go run ./cmd/orbit-mem plugin build --repo .` 뒤 `make test-affected PKG=./internal/memplugin`

### T9: 처음부터 끝까지

- 역할: orbit-code:qa. 화면은 진행자가 브라우저로 본다. T8 뒤
- 끝 기준: 아래 확인이 모두 통과하고, 통과하지 못한 것은 고친 뒤 다시 확인한다.
- 확인: 실제 Docker로 AC-6, 16, 17, 25, 36. 같은 망의 다른 기기에서 IP 링크를 열어 AC-12. IP로 된 `http` 서버에 연결해 저장하고 받은 뒤 도메인 이름을 붙여 옮기기로 AC-13, 18, 34. AC-32는 명령을 도중에 멈춰 본다. 0.27.0과 0.28.0 릴리스 파일로 만든 서버와 연결한 컴퓨터를 올려 AC-33. 새 화면을 다섯 폭, 두 언어, 밝고 어두운 화면에서 AC-37. `make test-light`와 바꾼 패키지의 무거운 시험으로 AC-38. 릴리스 전 전체 검사는 합치기를 승인받은 뒤 `make release-check`로 한 번 돈다.

## 기준과 작업

| 기준 | 작업 | 기준 | 작업 |
| --- | --- | --- | --- |
| 1~5, 7~11 | T4(규칙은 T1) | 23 | T3, T7 |
| 6 | T4, T9 | 24 | T3, T5, T6 |
| 12, 14, 15 | T4(규칙은 T2) | 25 | T5, T9 |
| 13 | T4, T7, T9 | 26, 27, 29~31 | T6(메서드는 T1) |
| 16, 17 | T8, T9 | 28 | T1, T6 |
| 18, 35 | T7(18은 T9도) | 32, 33 | T1, T9 |
| 19 | T5, T6(명령은 T1) | 34 | T5, T7, T9 |
| 20, 22 | T5 | 36, 37 | T4~T6, T9 |
| 21 | T6 | 38 | 모두, T9 |

## 더 지킬 것

꼭 있어야 할 시험은 다음과 같다.

- 상태마다 모든 길을 부르는 표 시험: 로그인, `/v1`, `/mcp`, 갱신, 코드 세 종류.
- 첫 설정과 `user add`를 두 프로세스로 동시에 돌리기.
- 5분이 지난 서버를 다시 켜도 멈춤이 아니라 첫 설정이 나오기.
- 쓰는 도구와 받기를 모두 용량이 찬 계정으로 부르기.
- 버전 1에서 바로 올린 꼴이 새로 만든 꼴과 같기. 지금 시험이 있다(`accounts_upgrade_test.go:136`).

### 되돌리기 어려운 위험(심한 순서)

1. **남이 관리자가 된다.** 첫 설정의 코드, 5분, 「계정이 없다」를 트랜잭션 안에서 함께 봐야 한다. T4 리뷰의 첫 항목이다.
2. **대기나 중지 계정이 들어온다.** `disabled_at`을 지워 막는다. 새 질의가 `state`를 빠뜨리는 것은 표 시험이 잡는다.
3. **`server.db` 올리기.** 0.28.0은 버전 3을 열지 못한다. 사본으로 돌아가면 그 뒤의 계정과 연결이 사라진다.
4. **`user delete`.** 기억 폴더를 지우면 되돌릴 수 없다. 중지한 계정만 받고, 이름을 다시 치게 묻는다.
5. **올린 뒤 저장이 멈춘다.** 빈자리가 이미 1GB보다 작은 서버는 올리자마자 모든 저장이 막힌다. 승인된 설계의 「바뀌는 기존 동작」에 없다. 켤 때 기록에 크게 알리고 올리기 안내의 첫 줄에 적는다.
6. **손님이 모두 한 주소로 보인다.** Docker Desktop처럼 주소를 바꿔 넘기는 환경의 `http` 구성에서는 시도 제한을 함께 쓰게 된다. 안내서에 적는다. 실제 환경에서 확인하지 않았다.

### 기준과 다른 점

1. **기준 14(「모든 길에서 421」)**: `/healthz`는 이 기계에서 왔고 Host가 자기 컴퓨터의 이름일 때도 답하게 한다. 컨테이너 안에서 부르는 Docker 건강 검사와 `start.sh`가 여기에 기댄다. 공개 주소가 자기 컴퓨터(`localhost`)면 `/v1`의 Host는 0.28.0처럼 보지 않는다. 그 밖의 Host는 421이다. 답에는 상태만 있다.
2. **저장한 주소**: 문서는 「첫 설정 때 쓴 주소」인데, 「마지막으로 켤 때 쓴 주소」로 둔다. 도메인을 붙인 뒤 옵션을 빼도 도메인이 남고, `user password`의 링크도 맞는다.
3. **「사본이 있으면 멈춤」**: 계정이 0개인 사본은 뺀다. 그러지 않으면 계정 없이 돌던 0.28.0 서버가 멈춤으로 간다.
4. **`user delete`의 안내**: 「14일까지」에 올리기 전 사본은 저절로 지워지지 않는다는 말을 더한다.