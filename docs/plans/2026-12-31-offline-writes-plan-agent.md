# 서버가 끊겨도 저장하기, 갈라진 기억 합치기 — 일꾼용 상세

사람이 읽는 계획은 `2026-12-31-offline-writes-plan.md`다. 여기에는 구조, 이름, 값, 시험만 적는다. 설계 문서는 저장소에 없으므로, 진행자가 맡길 때마다 그 작업이 기대는 절과 수용 기준을 원문으로 붙인다. 설계의 수용 기준 번호를 AC-n으로 부른다. 줄 번호는 0.29.1(`b85e41c7`) 기준이고, 폴더 없이 적은 파일은 그 작업이 다루는 패키지 안의 것이다.

## 모두에게

- 시험을 먼저 쓴다. 저장소 `AGENTS.md` 「시험」의 층과 `testtier.Heavy` 표지를 따른다. 끝 기준은 아래 작업마다 적은 시험과 `make test-light`다. `internal/memory`를 고친 작업은 무거운 시험을 `-run`으로 좁힌다. 무거운 시험은 `~/.agents/scripts/test-slot -- <명령>`으로 돌린다. 종료 코드 75는 돌지 않은 것이다.
- 시험 전에 `export TMPDIR=$(cd "$TMPDIR" && pwd -P)`를 한다. 성능 시험(`Benchmark*`)은 돌리지 않는다.
- 설치된 orbit-mem과 `~/.orbit`의 데이터를 쓰거나 고치지 않는다. 시험은 임시 폴더에서 한다.
- 주석과 문서는 한국어, 내보내는 이름의 주석은 영어(지금 코드의 방식)다. 사람과 AI에게 보이는 글은 `internal/i18n/locales/{ko,en}`에 둘 다 넣는다.
- 「판」 대신 「버전」이라고 쓴다. 개인 환경 이야기와 실제 도메인, 실제 기억 id를 코드, 주석, 문서, 시험에 쓰지 않는다. 예시 주소는 `mem.example.com`이다.
- 옛 버전과 맞추는 코드를 넣지 않는다. 기억 DB의 스키마는 9, 호스트 계약은 3 그대로다. 새 표, 칸, 색인을 기억 DB에 더하지 않는다.
- 새 인터페이스와 층을 만들지 않는다. 시험에서 바꿔 끼울 것은 지금처럼 함수 칸으로 둔다.
- 기록(log)과 오류 글에 기억의 글을 넣지 않는다.
- 새 Go 의존성을 더하지 않는다.
- 커밋은 `<type>: <영어 명령형>`에 한글 본문을 쓴다. 경로를 명시해 넣는다.

## 말

| 이 문서 | 뜻 |
| --- | --- |
| 사본 | `cloud/memory.db`. 서버에서 온 것만 있다 |
| 보낼 목록 | `cloud/waiting.db` |
| 미리 본 파일 | `cloud/ahead-<번호>.db`. 사본을 복사해 기다리는 쓰기를 돌린 것 |
| op | 쓰기 하나의 id. 그 쓰기가 만드는 첫 원장 줄의 id와 같다(`l-` + 16진수 12자) |
| 바탕(`seen`) | 쓰는 순간 이 컴퓨터가 갖고 있던 기억의 내용과 고친 때 |
| 결과(`mine`) | 미리 본 파일에서 돌린 뒤의 내용. 바로 보내는 쓰기의 첫 시도에는 없다 |
| 이름을 댄 기억 | 요청의 `id`, `supersedes`, `links`, `unlink`와, 되돌릴 변경이 다룬 기억 |

## 함정

코드를 읽다 찾은 것이다. 해당 작업의 지시에 꼭 넣는다.

| 함정 | 근거 | 다루는 법 | 작업 |
| --- | --- | --- | --- |
| 줄을 남기지 않는 쓰기가 있다(바뀐 것 없는 고침, 이미 된 pin·연결, 같은 제목에 같은 글). 원장 id만으로는 두 번 적용을 못 막는다 | `store.go:1439`, `core.go:182`, `links.go:143` | `save_requests`에 `op:<op>`를 같은 트랜잭션에서 적는다 | T2 |
| `save_requests`는 30일 뒤 지워진다 | `tidy.go:66` | `op:`로 시작하는 줄은 지우지 않는다. 「30일 정리에 맡긴다」는 주석도 고친다 | T2 |
| 키가 있는 저장을 다시 보내면 `changeTx`에 닿기 전에 `replay`로 끝나고, `replay`가 연결을 다시 건다. 그사이 남이 뗀 연결이 되살아난다 | `mcpserver/server.go:731-741,1079-1118`, `links.go:110` | `Late`가 있으면 키보다 op를 먼저 보고 연결을 다시 걸지 않는다 | T2 |
| 저장과 고침 뒤에 표시를 닫고 사용자 말로 쌍을 푸는 일이 다른 트랜잭션이다. 그사이 꺼지면 다시 보내도 `이미 적용됨`이라 빠진다. 연결이 하나라 트랜잭션 안에서 `inTx`를 부르면 멈춘다 | `store.go:541-572,1312,1467-1487`, `audit.go:893` | 트랜잭션을 받는 꼴로 바꿔 같은 트랜잭션에 넣는다 | T4 |
| 바탕에 든 기억만 견주면, 쓰기가 자리 규칙으로 밀어낸 본 적 없는 기억을 놓친다 | `seat.go:35-85` | 돌린 뒤 실제로 건드린 기억을 한 번 더 본다(구조 2의 뒤 확인) | T2 |
| 바뀐 것 없는 고침은 원장 줄이 없어 바탕이 비고, 옛 글이 남의 새 글을 덮는다 | `store.go:1439-1446` | 이름을 댄 기억의 바탕을 돌리기 전에 읽는다 | T2, T10 |
| 앞 버전 되살리기는 번호로 한다. 서버의 같은 번호는 다른 글일 수 있다 | `revert.go:1873-1885` | 결과가 `mine`과 다르면 `mine`으로 적는다 | T6 |
| 원장의 `at`에 쓴 때를 넣으면 되돌리기가 잘못 거절된다 | `revert.go:1635` | 원장, `save_requests`, 표시의 `at`은 서버의 지금이다. 쓴 때는 `notes.made`에 둔다 | T2 |
| `inTx`는 세션 묶음도 쓴다. 여기에 op 확인을 두면 엉뚱한 쓰기가 적용된 것으로 적힌다 | `bundle.go:22,104` | `inTx`를 감싼 `changeTx`에 둔다 | T2 |
| 한도가 지나도 `host.Service`는 계산을 계속한다. 부른 쪽이 `Late`를 함께 읽으면 경합이다 | `host/service.go`의 `timeout` | 시간 초과면 `Late`를 읽지 않고 `Retry`로 답한다 | T2, T7 |
| 같은 제목이면 합쳐서 알려 준 기억 id가 사라진다 | `store.go:681-716,813` | 바탕에 있던 기억에만 합친다 | T5 |
| 밀린 글을 버전 이력에 넣고 멈추면 「지금 버전의 스냅숏이 지금 글」이 깨지고 되돌리기가 틀린다 | `revert.go:1043,1057` | 밀린 글을 N+1에, 지금 값을 N+2에 적는다 | T5 |
| 그 두 버전 때문에 글이 바뀐 때가 N+2로 밀려, 더 나중 글이 진다 | 이력을 거꾸로 훑는 `standingTx` | N+1의 `action`을 `split_lost`로 적어 건너뛰고, N+2의 고친 때는 N의 것을 지킨다 | T5 |
| 표시의 id가 무작위라 미리 본 파일과 서버의 것이 다르다 | `audit.go:111` | `f-` + `OpLine`과 같은 방법으로 만든다 | T5 |
| 표시를 닫는 함수 둘이 종류를 가리지 않는다 | `audit.go:172,202` | `kind='conflict'` 조건을 더한다 | T5 |
| 완전히 지울 때 원장의 `notes`는 남는다 | `forget_audit.go:191` | 밀린 글을 `notes`에 두지 않는다. 버전 이력에만 둔다 | T5 |
| `mine`은 컴퓨터가 보낸 글이라 도구의 검사를 지나지 않는다 | `mcpserver/server.go`의 저장과 고침 | `ScreenEntry`, `CheckClaim`, 크기, 쓰기 규칙을 같은 함수로 지나게 한다 | T5 |
| 되돌리기는 버전 번호가 다르면 거절한다 | `revert.go:1688-1701` | 번호가 달라도 내용이 그 변경 뒤와 같으면 된다 | T6 |
| 도구 층이 오류를 글로 펴서 「나중에 될 거절」과 「끝내 안 될 거절」을 못 가린다 | `server.go:381`, `mcpserver/tools.go:91` | `Late.Err`에 글로 펴기 전의 오류를 남긴다 | T2, T7 |
| 적용된 고침의 답을 잃고 그 기억이 완전히 지워진 뒤 다시 보내면, 답을 만들다 「없는 기억」이 된다 | `store.go`의 `Get` | `already`는 결과 없이도 성공이다 | T2, T7 |
| 사본의 원장 101번과 미리 본 101번은 다른 줄이다. 세션이 「101까지 봤다」고 적으면 서버의 101번을 못 듣는다 | `changes_store.go:202-227` | 원장의 끝 자리는 복사할 때의 끝에서 멈춘다 | T8 |
| 세션 표시를 미리 본 파일에 적으면 새로 만들 때 잃는다 | `bundle.go`, `supersede.go:153-202` | 세션 상태는 사본에 적는 연결을 따로 둔다 | T8 |
| 다른 프로세스가 먼저 받았거나 처음부터 다시 받는 중이면 답을 사본에 못 넣는다. 그때 줄을 지우면 방금 알려 준 기억이 사라진 것으로 보인다 | `replica.go:269`, `cloud/write.go`의 `take` | 사본의 자리가 그 답의 끝에 닿은 뒤에 지운다. 그 전에는 `sent`로 두고 계속 얹는다 | T9 |
| 첫 받기는 30분까지 `sync.lock`을 쥔다 | `cloud_cmd.go:34` | 보내기는 `send.lock`을 따로 쓴다 | T9 |
| 도구의 한도는 5초인데 쓰기는 10초씩 두 번, 모르는 id를 찾는 받기는 10초를 기다린다 | `cloud/write.go:21,88,119` | 도구에서 부르는 모든 요청은 3초, 끊긴 뒤 1분은 묻지 않는다 | T9, T10 |
| 서버는 본문을 1MB에서 끊는다. 큰 세션 되돌리기는 `seen`과 `mine`으로 넘을 수 있다 | `cloudapi/api.go:53`, `server/http.go:124` | 목록에 넣을 때 보낼 크기를 재어 거절한다 | T3, T10 |
| 같은 이름의 DB를 다시 만들면 남은 `-wal`이 섞일 수 있다 | SQLite | 만들 때마다 새 번호를 쓴다 | T10 |
| 다시 돌려 얻은 바탕으로 처음 바탕을 바꾸면, 그새 도착한 남의 글이 「본 글」이 되어 표시 없이 덮인다 | 구조 6의 `unseen` | 줄에 처음 적은 `seen`은 바꾸지 않는다. 사본이 쓴 때보다 나아갔으면 `mine`만 `Carry`로 만든다 | T10 |
| 사본에는 `op:` 줄이 없다. 서버가 적고 답만 잃은 줄의 결과를 받기가 먼저 가져오면, 미리 본 파일에서 같은 id를 또 넣다 실패한다 | `schema9.go`의 `changeSources` | 원장에 그 op의 줄이나 `notes.op`가 있어도 적용된 것으로 본다 | T2 |
| 답의 `Changes.Next`는 첫 쪽의 끝이라 내 쓰기보다 앞일 수 있다 | `replica.go`의 `Changes` | 쓴 뒤의 `Clock()`을 답에 따로 싣는다 | T7 |
| 자리는 고친 때가 큰 쪽이 이긴다. 시계가 느린 컴퓨터는 방금 받은 기억을 미리 본 파일에서 못 이긴다 | `seat.go:66` | 고친 때의 하한은 바탕에 든 기억의 고친 때 가운데 가장 늦은 것이다. 서버와 미리 본 파일이 함께 쓴다 | T2, T10 |
| 상대 날짜를 고친 글이 아니라 원래 글을 보낸다 | `mcpserver/cloud.go:274-287` | 고친 제목과 본문을 보낸다 | T10 |
| 거절된 고침 위의 줄은 `seen`과 `mine`에 거절된 글을 지니고 있다 | 구조 5 | 그대로 보낸다. 사용자가 본 모습이다. 서버의 지금과 다르면 갈라진 쓰기로 정한다. 공통 글은 `Basis.At`으로 찾는다 | T5, T10 |
| `clear()`가 폴더의 파일을 말없이 지운다 | `cloud/cloud.go:193` | 보낼 것이 있으면 먼저 멈춘다 | T11 |
| 「바뀐 것」은 앞서 시작한 제 세션의 변경을 뺀다. 갈라진 쓰기는 대개 그 세션의 것이다 | `changes_store.go:96`, `changes.go:90` | 갈라짐 줄은 원장이 아니라 열린 표시에서 읽는다 | T12 |
| 정리는 여러 번 나눠 보고한다. 순번만 보면 제 앞 보고가 바꾼 기억도 「재료 뒤에 바뀜」이 된다 | `cleanup.md` 순서 3, `schema9.go`의 `changeSources` | 그 실행의 것이 아닌 원장 줄이 있는지로 가린다 | T13 |
| 정리의 한도는 같은 트랜잭션에서 예약해 동시에 온 보고까지 막는다. 남은 수를 건네기만 하면 두 배가 된다 | `learn_report.go:791,810` | 보내기 전에 항목의 최대 비용을 예약하고, 답이 오면 쓰지 않은 만큼 돌려준다 | T13, T14 |
| 교정(`correction`)의 대상도 이 컴퓨터의 기억만 본다 | `learn_report.go:877` | 사본의 기억도 대상으로 받는다. 사건은 지금처럼 이 컴퓨터에 적는다 | T14 |
| 정리는 `add`를 고른 곳과 상관없이 이 컴퓨터에 쓴다 | `learn_report.go:366` | 새 기억은 `Takes`가 정한 곳으로 보낸다 | T14 |
| 정리의 `saved`는 이 컴퓨터의 표에서만 읽고, 원장의 `at`은 도착한 때라 끊긴 채 저장한 것이 빠진다 | `learn_material.go:546-551` | 사본의 원장에서 그 세션이 만든 기억을 더하고, `notes.made`가 있으면 그 때로 견준다 | T15 |

## 구조

### 1. 판정 규칙

`internal/memory/judge.go`. DB도 시각도 모르는 순수 함수다. 서버와 미리 본 파일이 같은 것을 부른다.

타입과 서명은 `judge.go`가 정본이다(이미 있다). 뜻만 적는다.

- `Content`: 기억의 값. 만료일(`ExpiresAt`), 재검토일(`ReviewDue`), 치운 까닭(`StaleReason`)도 든다.
- `Basis`: `Content`와 그 기억의 고친 때(`At`, 서버가 준 값).
- `Standing`: 서버의 지금과, 묶음마다 지금 값이 된 때(`TextAt`, `PlaceAt`, `StateAt`, `CadenceAt`). `TextAt`은 같은 글로 다시 저장한 때도 친다. `Expired`는 날이 지나 치워진 것이다.
- `Edit`: 내 결과와 쓴 때(`At`), 저장이나 되살리기인지(`Restates`), 덮어도 되는지(`MayOverwrite`).
- `Verdict`: 남길 값(`Write`), 밀린 내 글을 이력에 남길지(`KeepMine`), 밀린 서버 글의 버전(`LostTheirs`), 확인만 버릴지(`Drop`), 되살리는지(`Revives`).
- `Judge(base Content, now Standing, edit Edit) Verdict`, `ContentOf(Memory) Content`, `SameText(a, b Content) bool`, `Carry(seen, before, after Content) Content`(더 새 사본에서 돌린 결과를 쓴 때의 바탕으로 옮긴다).

| 묶음 | 칸 | 둘 다 바꿨을 때 |
| --- | --- | --- |
| 글 | 제목, 본문 | 나중 것. 다른 쪽은 밀린 글 |
| 자리 | 종류, 범위, 폴더, 주제 | 나중 것. 앞의 값은 이력에만 |
| 상태 | 상태, 대체한 기억 | 아래 표 |
| 핵심 | pin | 나중 것 |
| 재검토 | 주기, 재검토일 | 나중 것. 확인(`reviewed`)은 글이 바탕과 같을 때만 |
| 모음 | 태그, 별칭, 도구 | 더한 것과 뺀 것을 모두. 한도를 넘으면 서버의 것을 먼저 |

- 같은 때면 서버의 것을 둔다.
- `MayOverwrite`가 거짓이면(믿을 수 없는 출처) 서버의 값을 하나도 바꾸지 않는다. 지금의 쓰기 규칙이 정한 값을 받는다.
- 묶음마다의 때는 부르는 쪽이 버전 이력을 거꾸로 훑어 구한다(`standingTx`). 스냅숏에 고친 때가 있다(`store.go:1091`).

상태의 규칙은 설계의 「한쪽이 치우거나 대체했을 때」 표 그대로다. 구현에서 헷갈리는 것만 적는다.

- 되살리는 것은 글을 고친 것, 다시 저장, 앞 버전으로 되살리기뿐이다. 다시 저장과 되살리기는 글이 바탕과 같아도 되살린다(`Restates`). 태그, pin, 연결만 바꿨으면 치워진 채 적용한다.
- 한쪽이 새 기억으로 대체했고 다른 쪽이 옛 기억의 글을 고쳤으면 때와 상관없이 새 기억이 현재값이다. 고친 글은 옛 기억의 이력에 적고, 새 기억에 표시를 단다.
- 날이 지나 저절로 치워진 기억은 되살리지 않는다. 치운 원장 줄의 종류로 가린다.
- 완전히 지운 기록이 있으면 아무것도 만들지 않는다.
- 서버에 없고 지운 기록도 없으면 `mine` 전체로 그 id의 기억을 만든다. 그 기억의 글을 고치거나 되살리는 줄만 그렇다. 이름만 댄 줄은 그 부분만 빼고, 치우기는 아무것도 만들지 않는다. `mine`이 없으면(바로 보낸 고침) `unseen`으로 답해 다시 보내게 한다.

### 2. 늦은 쓰기

`internal/memory/late.go`.

```go
type Late struct {
    Op, Memory string               // 이 쓰기의 첫 원장 줄 id, 새 기억의 id
    Recorded   func() time.Time     // 서버의 지금. Store.Now는 쓴 때다
    First      bool                 // 미리 본 파일의 첫 실행: 견주지 않고, 아래 셋을 채운다
    Named      []string             // 이름을 댄 기억
    Seen       map[string]Basis
    Mine       map[string]Content
    Touched    []string             // 나온 값: 이름을 댄 것과 실제로 건드린 기억, 변경의 id
    Splits     []string             // 쓰는 순간 이 컴퓨터에 보이던 갈라짐 표시의 id
    Outcome    string               // 나온 값: applied | already | split | dropped | unseen
    Notes      []LateNote           // 나온 값
    Err        error                // 나온 값: 글로 펴기 전의 오류
}
type LateNote struct { Kind, Memory string } // forgotten | core_full | kept_removed | kept_said. 기억의 글은 넣지 않는다
// Store.Late *Late
func (s *Store) changeTx(fn func(tx *sql.Tx) error, ...) error
func OpLine(op, of string) string // "l-" + hex(sha256(op+"|"+of))[:12]
```

`changeTx`의 차례다. 모두 한 트랜잭션이고, `Late`가 없으면 지금의 `inTx`와 같다.

1. op가 이미 적혔으면 아무것도 쓰지 않고 `already`로 끝낸다. `op:` 줄이 있거나, 원장에 그 op의 줄이나 `notes.op`가 그 op인 줄이 있으면 적힌 것이다. 답은 지금 상태로 만들고, 기억이 없어졌으면 결과 없이 성공이다.
2. 앞 확인: `Seen`의 기억마다 지금의 내용이 같은지 본다.
3. SAVEPOINT를 두고 `fn`을 돌린다.
4. 뒤 확인: 이 변경이 실제로 건드린 기억(op로 적힌 원장 줄의 `Before.Memories`. 자리에서 밀려난 기억도 든다. `fn`이 끝나면 `changeSet`은 닫혀 있다)에 `Seen`에 없거나 `Seen`과 다른 것이 있는지, `Mine`이 있으면 결과가 `Mine`과 같은지 본다.
5. 하나라도 어긋나면: `Mine`이 있으면 SAVEPOINT로 되돌리고 갈라진 쓰기(3절)로 적는다. 없으면 트랜잭션 전체를 되돌리고 `unseen`으로 끝낸다. 아무것도 적히지 않았고 op도 남지 않는다.
6. op를 적고 커밋한다.

`First`이면 2와 4를 건너뛴다. 이름을 댄 기억의 바탕을 `fn` **전에** 읽고, 끝나면 건드린 기억까지 합쳐 `Seen`, `Mine`, `Touched`를 채운다. 바뀐 것이 없어 원장 줄이 없는 고침도 이름을 댄 기억의 바탕과 결과를 갖는다.

고침 요청에 대상의 바탕이 없으면 서버는 틀린 요청으로 거절한다. 「본 적 없음」과 「바탕을 안 실음」을 섞지 않는다.

- `changeTx`로 바꿀 곳은 여덟이다: `store.go:582`, `store.go:1257`, `links.go:341`, `core.go:180`, `lifecycle.go:315`, `revert.go:658`, `revert.go:694`, `revert.go:1878`. 정리(`learn_report.go:239`)는 op 확인과 적기(1, 6)만 하는 `onceTx`를 쓴다. T2가 만들고 T13이 부른다. 저장 도구가 저장 뒤에 따로 거는 연결(`mcpserver/server.go`의 `applyLinks`, `links.go:110`)은 저장과 같은 `changeTx` 안으로 옮긴다.
- id가 생기는 곳: 기억 `store.go:730`, 원장 `ledger.go:245`, 표시 `audit.go:111`. 한 op가 줄을 여럿 남기면 첫 줄은 op, 다음 줄은 `OpLine(op, 되돌리는 줄의 id 또는 차례)`다. 세션 되돌리기는 모든 줄을 `OpLine`으로 만들고 줄마다 `notes.op`에 op를 적는다. 출처와 연결의 id는 무작위로 둔다. 도구가 그 id를 받지 않는다.
- 쓴 때는 `Store.Now`로 준다. 만료일, 재검토일, 본 날, 상대 날짜가 여기를 따른다.
- 재검토일과 만료일은 견주지 않는다(시계에서 나온다). 남의 확인은 서버의 값끼리 본다. 쓴 때 = 지금 − max(0, 보낸 때 − 고친 때). 지금보다 늦지 않고, 바탕에 든 모든 기억의 고친 때 가운데 가장 늦은 것보다 이르지 않다. `func MadeAt(now, sent, made int64, seen map[string]Basis) int64` 하나에 두고 서버, 미리 본 파일, 정리가 함께 부른다. `Basis.At`에는 서버가 준 때만 넣는다: 기다리는 줄이 이미 바꾼 기억이면 사본의 값, 아직 보내지 않은 새 기억이면 0이다.
- 재검토일은 뒤로 가지 않는다. 남이 더 늦게 확인했으면 늦은 쪽을 둔다.
- 이름을 댄 기억을 얻는 함수는 도구 층에 하나 둔다: `func (t Tools) Named(name string, args json.RawMessage) ([]string, error)`. 컴퓨터가 바탕을 읽을 때와 서버가 `mine`의 id를 확인할 때 함께 쓴다.

`host.Options`에 `Late *memory.Late`를 더하고 `host/ops.go`의 `setUp`이 `Store.Late`와 `Store.Now`에 넣는다. 서버와 컴퓨터가 같은 권한으로 돌리게 `host.DeviceOptions(device string, person bool) Options`를 두고 `server.runTool`이 그것을 쓴다.

### 3. 갈라진 쓰기와 표시

`internal/memory/split.go`가 이미 다른 일을 하므로 파일은 `late_write.go`와 `split_flag.go`로 둔다.

- `func (s *Store) writeJudgedTx(tx, late, …)` 하나가 갈라진 쓰기를 모두 적는다. 읽고, `Judge`를 부르고, 쓰고, 표시를 달고, 원장 한 줄을 쓴다. 쓰기는 `writeSeatTx`를 지나 자리, 핵심, 색인의 규칙이 그대로 선다.
- 저장: 바탕에 없던 같은 제목의 기억에는 합치지 않는다. 바탕에 있던 기억에 합쳐진 저장은 그 기억의 고침(`mine`)으로 판정한다. 저장을 다시 돌리지 않는다. 글이 같으면 내 기억을 먼저 있던 기억에 대체된 것으로 만들고, 그 id로 오는 뒤의 고침은 남은 기억에 적용한다. 글이 다르고 주제가 없으면 둘 다 현재값이고 표시를 달지 않는다. 같은 주제면 나중 것이 현재값이고 표시를 단다.
- 지목한 대체(`supersedes`)의 옛 기억을 남이 고쳤으면 대체하고, 그 글을 새 기억에 표시한다.
- 완전히 지운 기억을 잇거나 지목했으면 그 부분만 빼고 저장한다.
- 핵심이 가득 차면 pin 없이 저장하고 `Late.Notes`에 적는다.
- 연결은 `removed_at`과 쓴 때를 견줘 나중 것을 따른다.
- `mine`에는 이름을 댄 기억, 새 기억, 같은 주제나 지목으로 대체된 기억만 받는다. 다른 id가 있으면 거절한다. 치우기만 하는 요청이면 `mine`의 글을 보지 않고 상태만 쓴다(용량 확인을 지나치지 않게).
- 되돌리기와 앞 버전으로 되살리기는 `mine`(되돌린 내용)을 같은 함수로 적는다. 연결과 출처는 이미 있는 `undoLinksTx`, `undoSourcesTx`를 쓴다.
- 내 글이 졌으면 그 쓰기의 출처를 기억에 붙이지 않는다. 밀린 글의 버전 스냅숏에 함께 둔다.

표시는 `audit_flags`에 `kind='split'`이다.

| 칸 | 값 |
| --- | --- |
| `memory_id` | 지금 현재값인 기억 |
| `other_id` | 밀린 글이 다른 기억에 있으면 그 id, 같은 기억이면 빈 값 |
| `note` | `{"lost":7,"base":5,"baseOf":"m-…"}`. 밀린 글과 공통 글의 버전. 공통 글이 없으면 `base`가 0 |

```go
type Split struct { ID, Memory string; Lost, Base OtherText; At int64 }
type OtherText struct { Title, Body string; At int64; Connection string; UserWords bool }
func (s *Store) OpenSplits(ids []string) (map[string][]Split, error) // 기억마다 새것부터 셋까지. ids가 nil이면 모두
func (s *Store) SplitCount() (int, error)
```

- 닫는 때: `Late.Splits`에 그 표시가 있는 글 고침이나 확인, 현재값이 아니게 됨, 밀린 글을 이어 고친 글이 옴(새 표시가 공통 글을 물려받는다), 정리의 `resolve`(8절). 앱의 글 고침과 확인은 늘 닫는다.
- 세션 시작의 갈라짐 줄은 열린 표시에서 읽는다(T12). 원장의 「바뀐 것」에는 따로 싣지 않는다.
- 되돌리기의 확인은 버전 번호 대신 내용으로 한다: 지금 내용이 그 변경 뒤의 내용과 같으면 된다.

### 4. 서버 계약

`internal/cloudapi/api.go`.

```go
const PathWrite = "/v1/write"
type WriteIn struct {
    Request json.RawMessage           // 계약 3의 call 요청
    Person  bool
    At      memory.Position
    Op, Memory string
    MadeAt, SentAt int64              // 둘 다 이 컴퓨터의 시계(ms)
    Seen    map[string]memory.Basis
    Mine    map[string]memory.Content
    Splits  []string
}
type WriteOut struct {
    CallOut
    Outcome string                    // applied | already | split | dropped | unseen
    Retry   bool                      // 줄을 두고 나중에 다시 보낸다
    Why     string
    Notes   []memory.LateNote
    Through memory.Position           // 쓴 뒤의 Clock(). 사본이 여기에 닿으면 이 쓰기가 들어온 것이다
}
```

- 쓴 때는 `memory.MadeAt`으로 구한다.
- `unseen`은 바탕이 달라졌는데 `Mine`이 없어 아무것도 쓰지 않았다는 답이다. 컴퓨터는 미리 본 파일에서 돌려 `Mine`을 얻은 뒤 같은 op로 한 번 더 보낸다. 요청에서 결과를 짐작하는 규칙을 따로 만들지 않는다.
- `Retry`인 오류: 용량(`ErrFull`), 디스크(`ErrDiskLow`, `ErrNoMeasure`), 시간 초과, SQLite 잠금, 서버 안의 오류. 그 밖의 도구 오류는 끝내 안 될 거절이다.
- 권한과 용량은 `/v1/call`과 같은 자리(`spaces.call`)에서 본다. `spaces.call`에 `Late`를 넘기고 따로 된 길을 만들지 않는다.
- `op`와 `memory`의 꼴을 확인한다(`^l-[0-9a-f]{12}$`, `^m-[0-9a-f]{12}$`). 이미 있는 다른 기억의 id면 거절한다.
- 시간 초과면 `Late`의 나온 값을 읽지 않고 `Retry`로 답한다.
- 앱(`remote_tools.go`)은 지금처럼 `Late` 없이 쓴다.
- `/v1/call`은 T9가 끝날 때 없앤다. 그 자리는 「이 컴퓨터의 orbit-mem을 0.30.0 이상으로 올리세요」를 메시지로 주는 거절(`CodeRefused`) 하나로 남긴다.

### 5. 보낼 목록

`internal/cloud/waiting.go`. `cloud/waiting.db`, 0600, `synchronous=FULL`.

```sql
CREATE TABLE writes (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  op TEXT NOT NULL UNIQUE, memory TEXT, device TEXT NOT NULL,
  kind TEXT NOT NULL,            -- tool | learn
  request TEXT, person INTEGER, made_at INTEGER,
  at_epoch TEXT, at_seq INTEGER, -- 쓴 때의 사본 자리. 다시 적지 않는다
  seen TEXT, mine TEXT, splits TEXT,
  touches TEXT,                  -- 다루는 기억과 변경의 id 목록
  key_hash TEXT, args_hash TEXT,
  state TEXT NOT NULL,           -- waiting | sent | refused | done
  epoch TEXT, through INTEGER,   -- 답의 Through. sent일 때
  tries INTEGER, tried_at INTEGER, failing_since INTEGER, why TEXT, answer TEXT, ended_at INTEGER);
CREATE TABLE notices (id INTEGER PRIMARY KEY, kind TEXT, args TEXT, at INTEGER, told_at INTEGER);
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT);  -- rev, away_at, early
```

- 한도: 기다리는 줄 1,000건, 글 50MB. 넘으면 오류다.
- 넣을 때 보낼 본문의 크기를 잰다. `cloudapi.MaxBody`를 넘으면 오류다.
- 겹침: `touches`가 하나라도 같은 앞의 `waiting` 줄이 있으면 그 줄 뒤에 선다. 세션 되돌리기는 모든 줄과 겹친다. `kind=learn`은 겹침을 만들지 않고, 도구의 줄을 모두 보낸 뒤에 나간다. 정리가 고치려던 기억을 그새 사용자가 고쳤으면 정리의 항목이 버려진다.
- 거절은 어느 줄의 `seen`, `mine`도 바꾸지 않는다. 거절된 줄이 만든 새 기억(`memory`)이나 변경(`op`)의 id가 `touches`에 있는 뒤의 `waiting` 줄은 함께 거절된다. 그렇게 거절된 줄이 만든 것에도 이어서 적용한다. `*`는 여기서 겹침으로 보지 않는다. `retry`는 이들을 함께 돌린다. 만든 줄이 돌아오지 못하면 딸린 줄도 거절된 채 둔다.
- 줄에 `subject`(요청의 글이 누구의 것인지)와 `turn`(목록이 줄을 바꾼 횟수)을 둔다. 완전히 지운 기억이 `subject`면 줄을 통째로 지운다. 정리의 묶음은 그 기억을 다루거나 만드는 항목만 뺀다.
- `sent`는 서버가 적었지만 사본에 아직 없는 줄이다. 사본의 epoch가 `epoch`와 같고 자리가 `through` 이상이거나, epoch가 바뀐 뒤 받기가 끝났으면 `done`으로 옮기거나 지운다.
- `done`은 다른 프로세스가 대신 보냈을 때 주인이 답을 읽어 가는 동안만 글을 지닌다(10분). 부른 쪽의 키가 있던 줄은 글을 비우고 해시만 30일 둔다. `sent.json`이 하던 일이다. 키가 없으면 바로 지운다.
- `refused`는 `ended_at`에서 30일 뒤 지운다.
- 줄은 `device`(연결 id)로 가린다. 지금 연결의 것이 아니면 보내지 않는다.
- 같은 키로 다시 온 저장: 기다리는 줄이 있으면 그 줄의 답을 준다. 인자의 해시가 다르면 지금의 충돌 오류다.

### 6. 보내기

`internal/cloud/send.go`.

- `func (d Dir) Drain(ctx, wait time.Duration) (Drained, error)`: `send.lock`을 쥐고 `waiting` 줄을 차례로 보낸다. 답이 오면 줄을 `sent`로 바꾸고, 사본에 `ApplyChanges`를 한 **다음에** 지운다. 사본에 못 넣었거나 답에 더 있음(`More`)이 있으면 받기를 부르고 `sent`로 둔다.
- `unseen`이면 답의 바뀐 것을 사본에 넣기 **전에** 미리 본 파일에서 돌려 `mine`과 `touches`를 얻고, 같은 op로 한 번 더 보낸다. 바뀐 것은 그 뒤에 넣는다.
  - 줄에 처음 적은 `seen`과 `made_at`은 바꾸지 않는다.
  - 사본의 자리가 줄의 `at_epoch`, `at_seq`와 같으면 새로 건드린 기억의 바탕을 `seen`에 더한다. 그때 이미 갖고 있던 것이기 때문이다.
  - 자리가 다르면 아무것도 더하지 않고, 돌리기 전과 뒤를 `Carry`로 처음 바탕에 옮겨 `mine`을 만든다. 서버가 갈라진 쓰기로 적는다.
  - 돌리다 도구가 거절하면 줄을 `refused`로 두고 알린다.
- 미리 본 파일을 만들 수 없으면, 바로 보낸 쓰기는 줄을 지우고 「그새 다른 곳에서 바뀌었으니 다시 읽고 고치라」는 오류로 답하고, 기다리던 줄은 두고 다음에 다시 한다.
- 기다리는 시간: 도구가 부른 첫 시도 3초, 뒤에서 30초, 정리의 묶음 60초. `send.lock`을 기다리는 시간도 도구에서는 합쳐 3초다.
- 끊긴 것(`away`): 이어지지 않음, 시간 초과, `ErrNotServer`, `ErrServer`, 서버 앞의 5xx, `CodeNotReady`, 421, 429. 멈추고 `away_at`을 적는다. 1분 동안 도구는 서버에 묻지 않는다.
- `Retry`면 그 줄과 겹치는 뒤의 줄만 건너뛰고 계속한다.
- 401이면 멈추고 줄을 둔다. 읽기 전용이면 줄을 두고 알린다.
- 한 줄만 `ErrServer`로 24시간 넘게 실패하고 그사이 다른 줄이 성공했으면 `refused`로 바꾼다.
- 바로 보낸 쓰기를 서버가 거절하면(용량 포함) 줄을 지우고 오류를 돌려준다. 미리 본 파일에 돌렸던 것이면 파일을 새로 만든다.
- 답의 `Outcome`과 `Notes`를 `notices`에 옮긴다: 거절됨, 완전히 지워 버림, 핵심이 차서 못 올림, 치워진 채 둠. 세션 시작의 `cloudNote()`(`cloud_cmd.go:47`)가 한 번 읽고 `told_at`을 적는다.
- 부르는 곳: 쓰기 직후, `cloud sync`(보내기 → 받기), 훅이 띄우는 `cloud sync --auto`, 목록이 비지 않은 동안 MCP 프로세스의 1분 고루틴 하나. 목록이 비면 끝난다.

### 7. 미리 본 파일

`internal/cloud/ahead.go`와 `internal/memory/open.go`.

- `cloud/ahead.json`: `{file, epoch, seq, rev}`. 바꿔치기로 쓴다(`config.ReplaceFile`). `ahead.lock`을 쥔 프로세스 하나만 만들거나 고친다. 서버를 기다리는 동안 쥐지 않는다.
- 만들기: 사본을 `VACUUM INTO`로 새 번호에 복사 → 원장, 출처, 버전, 연결, 표시의 줄 번호 합과 최댓값이 원본과 같은지 확인 → `waiting`과 `sent`의 줄을 차례로 `host.Service`로 돌림(`DeviceOptions`, `Late`. 바탕과 결과가 있으면 서버와 같은 확인을 거친다) → `ahead.json`을 바꾼다. 어긋나면 버리고 새로 만든다.
- 새 쓰기는 가리키는 파일의 위치와 `rev`가 맞으면 이어서 돌린다. 아니면 새로 만든다.
- 새 쓰기는 `Late.First`로 돌리고, `Seen`, `Mine`, `Touched`와 사본의 자리를 줄에 적은 뒤 `rev`를 올린다. 이미 `seen`이 있는 줄을 다시 돌릴 때는 구조 6의 규칙을 따른다.
- 정리의 묶음(`kind=learn`)은 돌리지 않는다.
- 여는 함수는 `func (d Dir) OpenView() (*memory.Store, memory.SchemaInfo, error)` 하나다. `ahead.json`이 없거나 `waiting`과 `sent`의 도구 줄이 없으면 사본을 연다. `mcpserver.Cloud`에 `Open func() (*memory.Store, memory.SchemaInfo, error)`를 두고 `host/ops.go:99`와 `mcpserver/cloud.go:97`이 그것을 부른다. `push.go`와 받기는 늘 사본을 연다.
- `Store`에 세션 상태의 연결 `state`를 둔다. 기본은 `db`와 같고, 미리 본 파일을 열 때만 사본의 연결이다. 바꿀 함수: `SaveSessionBundleAt`, `SessionBundle`, `SessionBundleAt`, `putBundle`, `MarkSession`, `SessionMarks`, `ResetSession`, `DropDelegations`, `ChangeSeenOf`, `SetChangeSeen`, `MarkSessionLedgerRow`, `SessionLedgerRow`. 사본의 `meta`를 읽고 쓰는 `StateMeta`, `SetStateMeta`도 이 연결을 쓴다. 지금의 `Meta`, `SetMeta`는 그대로 `db`를 쓴다.
- 미리 본 파일의 `meta`에 `ahead.ledger`(복사할 때의 원장 끝)를 적는다. 묶음을 만든 자리(`LedgerHead`, `LedgerRowBefore`)는 거기까지만 본다. 「바뀐 것」(`ChangesFor`, `CoreChanges…`)은 사본에서 읽는다. `TouchedBySession…`은 미리 본 파일을 읽어 세션이 제 저장을 남의 것으로 듣지 않는다.
- `func (s *Store) Unsent(id string) bool`: 그 기억이나 변경을 `ahead.ledger` 뒤의 줄이 다뤘는지. 찾기, 읽기, 명령의 「아직 보내지 않음」이 이것을 쓴다.
- 훅은 파일을 만들지 않는다. 디스크가 모자라 못 만들면 저장과 고침은 이름을 댄 기억과 `SavesOver`가 준 기억의 바탕만 실어 목록에 남고, 답이 「찾기에는 아직 나오지 않는다」고 말한다. 되돌리기와 앞 버전으로 되살리기는 결과를 만들 수 없어 오류로 답한다.
- 안 쓰는 번호의 파일은 받기가 지운다. 못 지우면 다음에 지운다.

### 8. 정리

메모리 쪽(`internal/memory/learn_report.go`)을 둘로 나눈다.

```go
type LearnApply struct {
    Run      string          // 원장의 근거에 적을 실행 id
    Since    Position        // 재료를 읽기 전의 자리
    Changes, CoreDown int    // 예약한 몫
    Evidence func(host, session string) int64 // 근거 세션의 마지막 말(0이면 모름)
}
type LearnUsed struct { Changes, CoreDown int }
func (s *Store) ApplyLearn(items []LearnItem, o LearnApply) (LearnReportResult, LearnUsed, error)
```

- `LearnReport`는 표, 자리, 한도, 교정을 맡고 기억을 바꾸는 항목은 `ApplyLearn`에 넘긴다. 서버도 `ApplyLearn`을 부른다. 한 트랜잭션, 항목마다 SAVEPOINT, 원장 한 줄은 지금과 같다.
- `Late`가 있으면 op 확인과 op 적기만 한다. 바탕 판정은 하지 않는다. 다시 온 요청에는 「이미 적용됨」과 원장 id만 준다.
- `Since`: 자리 뒤에 적힌 원장 줄(`changed`의 `kind='ledger'`, `seq > Since.Seq`) 가운데 그 기억을 대상으로 하고 이 실행의 것이 아닌 줄이 있으면 `stale`로 거절한다. 이 실행의 줄은 `basis`(`learnBasis`)로 가린다. 트랜잭션 처음에 그런 기억의 id를 한 번에 읽어 둔다. epoch가 다르면 있던 기억을 바꾸는 항목을 모두 거절한다.
- 자리의 축: 사본의 것은 `ReplicaPosition`, 이 컴퓨터의 것은 `Clock()`(`schema9.go:149`)이다. 사본 안의 `changed` 표는 다른 축이라 읽지 않는다. 자리는 재료를 읽기 **전에** 읽는다.
- `Evidence`: 항목이 세션을 댔고, 대상 기억이나 같은 주제의 현재 기억의 글이 그 세션의 마지막 말보다 나중에 바뀌었으면 `newer`로 거절한다. 글의 때는 1절의 `TextAt`이다. 태그나 주제만 바뀐 것은 막지 않는다.
- 한도: `LearnReport`가 적용 전에 한 문장으로 `learn_runs`에서 몫을 예약한다. 몫은 항목의 최대 비용이다. 바뀌는 기억은 `merge`가 흡수할 수, `supersede`가 2, 나머지가 1이다. 답의 `LearnUsed`만큼만 남기고 돌려준다. 답이 없으면 예약한 만큼 쓴 것으로 둔다. 핵심은 항목마다 세지 않고 남은 몫을 통째로 예약한다: 이 컴퓨터의 항목을 먼저 적용하고 쓰고 남은 몫을 서버에 주며, 항목은 핵심을 실제로 내릴 때만 거절한다. 최대로 세면 보통 고침 여섯 개부터 막힌다.
- 새 항목 `resolve`: `{kind, memoryId, split, title?, body?, keep?}`. `keep`이면 그대로 두고 닫는다. 아니면 기계 확인을 지난 글을 적고 닫는다. 새 기억이 이겼는데 밀린 고침이 더 나중이면 `keep`을 거절한다(`keep_not_allowed`).

`resolve`의 글도 저장과 같은 입구 검사와 1,000자 한도(규칙·결정)를 지난다. 넘치면 `too_long`으로 거절하고, 정리 에이전트가 빠진 내용을 `add`와 `link`로 보고한다.

기계 확인은 `internal/memory/merge_check.go`의 순수 함수다.

```go
func MergeKeeps(base, now, lost, merged string) error
```

- 값: 수, 웹 주소, 파일 경로, id(`x-` + 16진수, UUID), 코드 낱말(역따옴표 안의 글, 숫자·`_`·`.`·대소문자 섞임이 있는 영문 낱말).
- 같은 값으로 볼 것: 자릿수 쉼표, `12월 31일`과 `12-31`과 `2026-12-31`(해가 한쪽에 없으면 달과 날로 견준다), 주소 끝의 `/`.
- `now`의 값이 모두 `merged`에 있고, `merged`에 새로 생긴 값은 모두 `lost`에 있고 `base`에 없다.

보내기:

- `POST /v1/learn`: `{op, madeAt, sentAt, run, since, items[{item, memory, evidenceAt, folder}], changes, coreDown}`. `memory`는 `add`와 `supersede`가 만들 새 기억의 id이고 컴퓨터가 정한다. 답은 항목마다의 결과와 쓴 한도, 바뀐 것이다. 서버는 `op`로 두 번 적용을 막고, 원장 줄의 id는 op다. 적용된 것이 없어도 `op:` 줄은 남는다. 본문이 1MB를 넘으면 넘는 항목부터 `too_large`로 거절하고 나머지를 보낸다.
- 보낼 목록의 `kind=learn` 한 줄이다. 답을 못 받았으면 정리 에이전트에게 「서버에 아직 보내지 못했다. 이어지면 적용되고, 그 전에는 되돌릴 수 없다」고 답한다.
- 항목이 갈 곳: 대상이 사본에만 있으면 서버, 새 기억은 `Takes(scope)`, 나머지는 이 컴퓨터. 합치기와 잇기의 두 기억이 다른 곳에 있으면 거절한다(`other_space`).

재료:

- `splits`를 첫 쪽의 맨 앞에 둔다: 표시 id, 기억 id, 공통 글, 지금 글, 밀린 글, 각각의 때와 연결. 셋까지. `learn_shown`에 센 것이 3이면 더 주지 않는다.
- 중복 후보와 주제 없는 기억은 이 컴퓨터와 사본을 따로 구해 더 닮은 것부터 섞는다. 한도(10짝, 30개)는 합쳐서 그대로다. 본 것의 기록은 이 컴퓨터의 `learn_shown`에 둔다.
- `saved`에 사본의 원장에서 그 세션이 만든 기억을 더한다. 때는 `notes.made`가 있으면 그것이다.
- 재료를 읽기 전의 사본과 이 컴퓨터의 자리(`Position`)를 `learn_runs.counts`의 `at`에 둔다. 첫 쪽의 것을 쓴다.

도는 때:

- `LearnSkips`를 없앤다. 쓰는 연결의 세션도 읽는다.
- 서버에 두는 것이 있으면 최근 10분 안에 받기가 성공했고 그 뒤 끊긴 기록이 없을 때만 시작한다.
- `waiting.db`의 `meta.early`에 이 컴퓨터가 만든 갈라짐의 표시 id를 적는다. 있으면 24시간과 5개를 보지 않고 때가 된 것으로 친다. 시작하면 지운다. 표 하나가 살아 있으면 지금처럼 기다린다.

`internal/memplugin/source/agents/cleanup.md`에 `splits`를 읽는 법과 `resolve`, 새 거절 까닭을 더한다. 고친 뒤 `go run ./cmd/orbit-mem plugin build --repo .`를 돌린다.

### 늘 지킬 문장과 시험

| 문장 | 시험 | 작업 |
| --- | --- | --- |
| 저장했다고 답한 쓰기는 서버가 답할 때까지 목록에 있다 | 다섯 자리에서 멈추고 다시 연 뒤 끝이 같은지 본다 | T9, T10 |
| 한 쓰기는 한 번만 적용된다 | 쓰기의 모든 종류를 두 번 보낸다. 완전히 지운 뒤와 40일 뒤에도 보낸다 | T2, T7 |
| 갈라져도 두 글이 모두 있다. 덮인 글마다 표시나 닫은 기록이나 알림이 있다 | 컴퓨터 셋의 쓰기를 무작위로 섞는다. 주제 옮기기, 바뀐 것 없는 고침, 되살리기, 되돌리기를 넣는다. 씨앗을 출력해 다시 돌릴 수 있게 한다 | T6 |
| 받은 적 없는 글을 표시 없이 덮지 않는다 | 아래 「이름 붙은 차례」 다섯과 위의 무작위 시험. T10은 보내기와 받기를 섞은 무작위 시험을 더한다 | T2, T5, T6, T10 |
| 미리 본 결과가 서버의 결과와 같다 | 무작위 쓰기를 미리 본 파일과 서버에 돌려 글, 상태, 핵심, 태그, 연결, id를 견준다. 세 시간 빠르고 느린 시계도 넣는다 | T10 |
| 사본에는 서버에서 온 것만 있다 | 기다리는 것이 있는 채로 받고 서버와 견준다(`replica_test.go:119`의 견주기를 다시 쓴다) | T10 |
| 「바뀐 것」은 서버에 적힌 것만 말한다 | 끊긴 동안 세션을 열고, 다른 컴퓨터의 변경이 온 뒤 한 번 듣는지 본다 | T8, T12 |
| 완전히 지운 글은 목록과 미리 본 파일에 없다 | 지운 뒤 두 파일의 바이트에서 글을 찾는다 | T11 |
| 다른 계정으로 보내지 않는다 | 연결을 바꾸고 보내기를 돌린다 | T9 |

이름 붙은 차례다. 구조 검토가 찾은 것이고, 해당 작업의 첫 실패 시험으로 쓴다.

1. 주제로 옮기기: B가 주제 T로 새 기억 H를 저장했고 A의 사본에는 없다. A가 기억 M의 주제를 T로 고친다. H의 글이 표시 없이 밀리면 실패다(T2, T5).
2. 바뀐 것 없는 고침: 끊긴 A가 M을 지금과 같은 글로 고치고, 그사이 B가 M을 Z로 고친다. A의 줄이 온 뒤 Z가 옛 글로 덮이면 실패다(T2, T5).
3. 되살리기: 끊긴 A가 M을 두 번 고치고 앞 버전으로 되살린다. 그사이 B가 M을 핵심에 올렸다 내려 번호가 어긋난다. A가 받은 답과 서버의 글이 다르면 실패다(T6).
4. 다시 보내기 전에 받기: A가 M(글 A0)을 A1로 고쳐 바로 보냈고 서버의 M은 이미 Z다. `unseen`을 받은 뒤, 다시 보내기 전에 다른 프로세스가 Z를 받는다. Z가 표시 없이 덮이면 실패다. 디스크가 없어 `mine` 없이 남은 줄, 줄을 넣은 직후 꺼진 줄로도 본다(T10).
5. 주제로 옮기기 뒤의 받기: 차례 1에서 `unseen`의 답이나 받기가 H를 사본에 먼저 넣는다. H가 표시 없이 밀리면 실패다(T10).

## 작업

| 작업 | 역할 | 앞 작업 | 묶음 |
| --- | --- | --- | --- |
| T1 판정 규칙 | `orbit-code:worker` | 없음 | A |
| T2 늦은 쓰기를 한 번만 적기 | `orbit-code:worker-deep` | T1 | B |
| T3 보낼 목록 | `orbit-code:worker` | 없음 | A |
| T4 저장 뒤의 일을 같은 트랜잭션으로 | `orbit-code:worker-deep` | T2 | C |
| T5 갈라진 저장과 고침, 표시 | `orbit-code:worker-deep` | T4 | D |
| T6 갈라진 되돌리기, 되살리기, 연결 | `orbit-code:worker-deep` | T5 | E |
| T7 서버의 `/v1/write` | `orbit-code:worker-deep` | T6 | F |
| T8 미리 본 파일을 읽는 저장소 | `orbit-code:worker` | T5 | E |
| T9 보내기 | `orbit-code:worker-deep` | T3, T7 | G |
| T10 끊긴 동안의 저장 | `orbit-code:worker-deep` | T8, T9 | H |
| T11 명령과 연결 바꾸기 | `orbit-code:worker` | T10 | I |
| T12 보이는 글과 알림 | `orbit-code:worker` | T10 | I |
| T13 정리의 적용을 나누고 합치기를 더함 | `orbit-code:worker-deep` | T5 | E |
| T14 정리의 결과를 서버로 | `orbit-code:worker-deep` | T11, T12, T13 | J |
| T15 정리의 재료와 도는 때 | `orbit-code:worker` | T14 | K |
| T16 문서와 버전 0.30.0 | `orbit-code:writer` | T15 | L |
| T17 처음부터 끝까지 확인 | `orbit-code:qa` | T16 | M |

모든 작업의 리뷰는 `orbit-code:reviewer`다. T17은 코드를 바꾸지 않으므로 리뷰하지 않는다. 노력은 역할의 기본값이다. 같은 묶음의 구현 일꾼은 저마다 worktree를 쓴다: {T1, T3}, {T6, T8, T13}, {T11, T12}.

### T1 판정 규칙

- 파일: `internal/memory/judge.go`, `judge_test.go`(새로)
- 끝 기준: `Judge`가 구조 1의 묶음 표와 설계의 두 표를 지킨다. DB를 열지 않는다.
- 시험: 묶음마다 「나만·남만·둘 다·아무도」 × 「내가 나중·남이 나중·같은 때」의 표 시험. 상태 규칙의 줄마다 하나. `Carry`가 바뀐 묶음만 옮기는지. `go test ./internal/memory -run 'TestJudge'`
- 기준: AC-22~26, 28의 규칙

### T2 늦은 쓰기를 한 번만 적기

- 파일: `internal/memory/late.go`(새로), `store.go`, `idem.go`, `ledger.go`, `links.go`, `core.go`, `lifecycle.go`, `revert.go`, `tidy.go`, `internal/mcpserver/{server,tools}.go`, `internal/host/{ops,service}.go`, `internal/server/http.go`(`DeviceOptions`를 쓰는 한 줄)
- 끝 기준: `Late`를 준 쓰기는 준 id와 때로 적히고, 두 번 불러도 한 번만 적용된다. 바탕이 다르면 아무것도 쓰지 않고 `unseen`이다. `Late`가 없으면 지금과 같다.
- 결정: `Mine`이 있을 때의 갈라진 쓰기는 이 작업에서 `unseen`으로 둔다. T5와 T6이 채운다. 저장이 건드릴 기억을 미리 구하는 `func (s *Store) SavesOver(in SaveInput) ([]string, error)`(같은 제목의 현재값, 같은 주제의 현재값, 지목한 기억)를 여기서 만든다.
- 시험: 쓰기의 종류(새 저장, 같은 제목, 키와 연결이 있는 저장, 고침, 바뀐 것 없는 고침, 치움, pin, unpin, reviewed, 잇기, 떼기, restore, 변경 되돌리기, 세션 되돌리기)마다 두 번 부르기. 완전히 지운 뒤, `save_requests`를 정리한 뒤, 40일 뒤에 다시 부르기. 첫 시도 뒤 남이 연결을 뗀 저장. `save_requests` 없이 원장 줄만 있는 DB(사본)에서 다시 부르기. 쓴 때와 서버의 지금이 다른 저장의 만료일, 재검토일, 원장의 때. 이름 붙은 차례 1과 2가 `unseen`이 되는지. `go test ./internal/memory -run 'TestLate'`, `go test ./internal/mcpserver ./internal/host ./internal/server`
- 기준: AC-7, 9, 14, 15의 서버 쪽

### T3 보낼 목록

- 파일: `internal/cloud/waiting.go`, `waiting_test.go`(새로)
- 끝 기준: 구조 5의 상태, 차례, 겹침, 한도, 키, 지우는 때, 번호로 읽기, 다시 보내기로 돌리기, 모든 줄에서 한 기억의 글 빼기, `notices`, `meta`를 지키고, 처음 적은 `seen`과 쓴 때의 자리를 바꾸지 못하게 하는 저장소. 네트워크와 `mcpserver`를 부르지 않는다. T1의 타입을 쓰지 않고 `seen`과 `mine`을 JSON으로만 다룬다.
- 시험: 두 연결이 동시에 넣기, 겹침의 차례, 정리 줄의 차례, 거절된 새 기억과 변경을 다루는 줄이 함께 거절되는 것, 거절 뒤 다른 줄의 `seen`과 `mine`이 그대로인 것, 1,000건과 50MB와 1MB, 번호를 다시 쓰지 않는 것, 파일의 권한 0600, 30일과 10분(시각을 넣어 준다). `go test ./internal/cloud -run 'TestWaiting'`
- 기준: AC-11, 16, 21, 53, 55, 60의 목록 쪽

### T4 저장 뒤의 일을 같은 트랜잭션으로

- 파일: `internal/memory/{store,audit,supersede,core}.go`
- 끝 기준: `settleConflictsAfterQuote`, `SupersedeAs`, `inheritPin`, `FlagConflict`, `closeFlagsOf`, `closeOtherPlaceFlagsOf`가 하던 저장과 고침 뒤의 일이 그 쓰기와 같은 트랜잭션에서 끝난다. 보이는 동작과 원장의 줄은 지금과 같다.
- 시험: 커밋 직전에 멈추는 갈고리로 「모두 되거나 모두 안 되거나」를 본다. 지금 있는 시험이 그대로 통과. `go test ./internal/memory -run 'TestLate|TestOpenConflicts|TestViewer|TestGuarded|TestSave|TestUpdate|TestAudit'`
- 기준: AC-7의 일부

### T5 갈라진 저장과 고침, 표시

- 파일: `internal/memory/late_write.go`, `split_flag.go`(새로), `late.go`, `store.go`, `seat.go`, `supersede.go`, `audit.go`, `forget.go`
- 끝 기준: 바탕과 다른 저장, 고침, 치움, 핵심, 확인이 구조 3대로 적히고, 표시가 달리고 닫힌다.
- 시험: 설계의 두 표의 줄마다 두 차례(내가 먼저, 남이 먼저)로 보낸 결과가 같은지. AC-30의 A, A1, A2, B. 이름 붙은 차례 1과 2. 진 글을 이력에 넣은 뒤 온 더 나중 글이 이기는지. `mine`에 비밀 값, 너무 긴 글, 다루지 않은 id를 실은 요청. 완전히 지운 뒤 밀린 글이 DB의 어느 칸에도 없는지. `go test ./internal/memory -run 'TestLate|TestSplit|TestSeat|TestForget|TestOpenConflicts|TestViewer'`
- 기준: AC-22~30, 33, 35

### T6 갈라진 되돌리기, 되살리기, 연결

- 파일: `internal/memory/{late_write,late,revert,links}.go`
- 끝 기준: 되돌리기, 앞 버전으로 되살리기, 잇고 떼기가 바탕이 달라도 구조 3대로 적힌다. 되돌리기의 확인이 버전 번호가 아니라 내용이다.
- 시험: 이름 붙은 차례 3. AC-34. 연결을 한쪽은 잇고 한쪽은 떼기. 「늘 지킬 문장」의 무작위 시험(컴퓨터 셋, 쓰기 200개, 씨앗 50개). `go test ./internal/memory -run 'TestLate|TestRevert|TestRestore|TestLink|TestMixed'`
- 기준: AC-10, 31, 34

### T7 서버의 `/v1/write`

- 파일: `internal/cloudapi/api.go`, `internal/server/{http,routes,spaces}.go`, 새 거절 글이 있으면 `internal/i18n/locales/{ko,en}/server.json`
- 끝 기준: `/v1/write`가 구조 4대로 답한다. `/v1/call`은 아직 그대로다.
- 시험: 바뀐 것이 여러 쪽일 때의 `Through`, 권한, 읽기 전용, 용량, 본문 크기, 꼴이 틀린 id, 남의 기억 id, 바탕이 없는 고침, `unseen` 뒤 같은 op로 다시 보내기, `Retry`와 거절의 가름, 시간 초과, 시계가 앞서고 뒤선 컴퓨터, 두 번 보내기, 완전히 지운 뒤의 `already`. 앱의 쓰기가 그대로인지. `go test ./internal/server ./internal/cloudapi`
- 기준: AC-7, 9, 13, 15, 22, 26의 서버 쪽

### T8 미리 본 파일을 읽는 저장소

- 파일: `internal/memory/{open,store,bundle,supersede,changes_store,delegation}.go`와 새 시험. `store.go`는 `Store`의 `state` 칸과 두 연결을 닫는 `Close`만
- 끝 기준: `memory.OpenAhead(replica, ahead string)`이 기억은 미리 본 파일에서 읽고 세션 상태는 사본에 적으며, 「바뀐 것」의 끝 자리를 복사한 때에서 멈춘다. `Unsent`가 있다.
- 시험: 미리 본 파일을 새로 만들어도 세션 표시가 남는지, 서버의 101번 줄이 한 번 들리는지, 이 세션의 저장이 남의 것으로 들리지 않는지. `go test ./internal/memory -run 'TestOpen|TestSession|TestChanges|TestReplica|TestDelegation'`
- 기준: AC-56, 57의 저장소 쪽

### T9 보내기

- 파일: `internal/cloud/{send,write,cloud,client,waiting}.go`, `sent.go`(없앰), `internal/server/{http,routes}.go`와 `internal/cloudapi/api.go`(`/v1/call`을 거절로), `internal/mcpserver/cloud.go`, `cmd/orbit-mem/{cloud_cmd,memory_cmds}.go`, `internal/i18n/locales/{ko,en}/{cloud,server}.json`. 고칠 시험: `internal/server/{access,http,remote,room}_test.go`, `internal/cloud/{access,access_ask,login,sent}_test.go`, `cmd/orbit-mem/cloud_{access_ask,readonly,write}_test.go`(`cloud_write_test.go:228`은 「오류이고 기억 DB와 사본에는 없으며 목록에 줄이 남는다」로 바꾼다)
- 끝 기준: 이어져 있을 때의 모든 쓰기가 목록을 지나 `/v1/write`로 간다. `/v1/call`은 올리라는 거절만 준다. 답을 못 받은 쓰기는 줄을 남기고 지금처럼 오류로 답한다(T10이 성공으로 바꾼다).
- 결정: 바로 보내는 쓰기의 바탕은 사본에서 구한다. 이름을 댄 기억에, 저장이면 `SavesOver`가 준 것을 더한다. `touches`는 이름을 댄 기억과 답의 결과다. `unseen`은 이 작업에서 「다시 읽고 고치라」는 오류로 두고 T10이 다시 보내기로 바꾼다.
- 시험: 다섯 자리에서 멈추기(시험용 갈고리 함수 칸), 답을 잃은 뒤 다시 보내기, 302·HTML·404·500·421·429·401, 두 프로세스가 함께 보내기, 용량 부족 줄을 건너뛰기, 24시간 넘은 한 줄, 48시간 500 뒤의 회복, 늘 4초 걸리는 서버, 연결 id가 다른 줄, 처음부터 다시 받는 사이의 저장(`sent`), 부른 쪽의 키가 서버와 이 컴퓨터에 두 번 남지 않는 것. `go test ./internal/cloud ./internal/server`, `go test ./cmd/orbit-mem -run 'TestCloud'`
- 기준: AC-5의 보내기, 7, 8, 9, 13, 15, 19, 20, 49, 50의 옛 요청

### T10 끊긴 동안의 저장

- 파일: `internal/cloud/{ahead,send,write,waiting}.go`, `internal/mcpserver/{cloud,server}.go`, `internal/host/ops.go`, `cmd/orbit-mem/{cloud_cmd,memory_cmds,tool_cmd}.go`의 여는 곳, `internal/i18n/locales/{ko,en}/cloud.json`. 뜻이 바뀌는 시험: `cmd/orbit-mem/cloud_write_test.go:228`(성공으로 답하고 이어지면 적용된다)
- 끝 기준: 끊긴 동안 아홉 가지 쓰기가 5초 안에 성공으로 답하고, 바로 보이고, 이어지면 한 번씩 적용된다. `unseen`이면 미리 본 파일에서 돌려 다시 보낸다.
- 결정:
  - 도구의 줄이 `waiting`이면 새 쓰기는 먼저 미리 본 파일에서 `First`로 돌려 `seen`, `mine`, `touches`를 얻는다. 겹치지 않으면 바로 보내고, 겹치면 그 뒤에 선다.
  - 기다리는 것이 있는 채로 읽기 전용이 됐으면, 아직 보내지 않은 새 기억의 고침과 치우기는 목록에서 받는다. 새 저장은 이 컴퓨터에 한다.
  - 용량 때문에 기다리는 기억을 고친 것이면, 답에 서버의 용량이 부족해 기다린다고 적는다.
- 시험: AC-1~6, 10~12, 14, 16~18, 21을 명령과 MCP 두 길에서. 이름 붙은 차례 4와 5. 「미리 본 결과 = 서버의 결과」 무작위 시험. 사람용 계획의 「놓치기 쉬운 것」 1~4. 읽기 전용이 된 뒤와 용량이 찬 뒤의 고침. 거절된 고침 위의 고침. `go test ./internal/cloud ./internal/mcpserver ./internal/host`, `go test ./cmd/orbit-mem -run 'TestCloud|TestOffline'`
- 기준: AC-1~6, 10~12, 14, 16~18, 21, 51, 55, 56

### T11 명령과 연결 바꾸기

- 파일: `cmd/orbit-mem/{cloud_cmd,login_cmd,thin_cmds,ops_cmds,backup_cmd,update_cmd,revert_cmd,why_cmd,ledger_cmd}.go`, `internal/cloud/{cloud,login,push,write,waiting,ahead}.go`, `internal/i18n/locales/{ko,en}/{cli,cloud,update}.json`
- 끝 기준: 설계의 「연결을 바꾸거나 끊을 때」와 명령 표를 지킨다. 세션 시작의 `cloudNote()`가 못 보낸 것, 거절된 것, 버린 건수, 못 올린 핵심, 치워진 채 둔 글을 말한다.
- 결정: `Keep`은 `OpenView`에서 읽고, 거절된 새 저장은 그 요청의 글로 이 컴퓨터에 저장한다. `Forget`(`cloud/write.go:186`)은 그 기억을 다루는 줄을 뺀 뒤 미리 본 파일을 새로 만든다. 받기도 `forgotten`을 받으면 모든 줄에서 그 글을 뺀다. `waiting.db`에는 `VACUUM`을 돌려 지운 글이 파일에 남지 않게 한다. 줄이 넘치면 거절, 못 보낸 것, 나머지의 차례로 남긴다.
- 시험: AC-47~50, 52~54, 59~61의 명령마다 하나. 지운 글을 두 파일의 바이트에서 찾기. `go test ./cmd/orbit-mem -run 'TestCloud|TestDisconnect|TestForget|TestDoctor|TestUninstall|TestBackup'`, `go test ./internal/cloud`
- 기준: AC-25와 29의 알림, 47~50, 52~54, 59~61

### T12 보이는 글과 알림

- 파일: `internal/mcpserver/{view,server}.go`(읽기 쪽), `internal/inject/{notice,conflict,cloud}.go`, `internal/i18n/locales/{ko,en}/memory.json`
- 끝 기준: 갈라진 기억이 읽기, 찾기, 회상, 세션 시작에 설계의 「갈라진 기억이 보이는 법」대로 나온다. 기다리는 기억에 「아직 보내지 않음」이 붙는다.
- 결정: 세션 시작의 갈라짐 줄은 `OpenSplits(nil)`에서 읽는다. 이 컴퓨터가 이미 알린 표시의 id를 `SetStateMeta`로 사본의 `split.told`에 둬서 한 번만 말한다. 정리가 돌지 않는 컴퓨터(`autoLearn` 꺼짐, Claude Code가 아님)에서는 「곧 합칩니다」를 쓰지 않는다. `Unsent`로 기다리는 기억을 가린다.
- 시험: 갈라진 쓰기를 한 바로 그 세션을 이은 다음 세션에서 한 줄이 나오는지. `go test ./internal/inject ./internal/mcpserver`. 훅의 글자 한도와 도구 설명의 크기 시험이 그대로 통과.
- 기준: AC-4의 표시, 32, 57, 58

### T13 정리의 적용을 나누고 합치기를 더함

- 파일: `internal/memory/{learn_report,learn_material,learn_pairs,learn_view}.go`, `merge_check.go`(새로)와 시험
- 끝 기준: `ApplyLearn`이 표 없이 돌고, 구조 8의 `Since`, `Evidence`, 한도, op, `resolve`를 지킨다. 표가 있는 `LearnReport`의 결과는 새 거절 말고는 지금과 같다.
- 시험: `MergeKeeps`가 거절할 것 다섯과 통과할 것 다섯(쉼표, 날짜, 지금 글에서 뺀 옛 값, 주소, 역따옴표). 재료 뒤에 남이 바꾼 기억, 같은 실행의 앞 보고가 바꾼 기억, 대화보다 나중에 바뀐 기억, 태그만 바뀐 기억, 같은 묶음에서 두 번 고친 기억. 핵심이 아닌 기억을 열 번 고쳐도 핵심 한도에 걸리지 않는지. 동시에 온 보고 둘이 50개를 넘지 않는지. 1,000자를 넘는 `resolve`. `resolve` 뒤 되돌리기. 지금 있는 `TestLearn*`이 그대로 통과. `go test ./internal/memory -run 'TestLearn|TestMerge'`
- 기준: AC-39~43의 규칙

### T14 정리의 결과를 서버로

- 파일: `internal/cloudapi/api.go`, `internal/server/{http,routes,spaces}.go`, `internal/cloud/{send,write,waiting}.go`, `internal/mcpserver/{learn_tools,cloud}.go`, `internal/memory/learn_report.go`(교정의 대상), `internal/i18n/locales/{ko,en}/learn*.json`
- 끝 기준: 정리의 항목이 갈 곳에 나뉘어 적용되고, 서버의 것은 `/v1/learn`으로 한 번만 적용된다.
- 시험: 한 묶음에 서버와 이 컴퓨터의 항목이 섞인 보고, 답을 잃은 보고, 끊긴 보고, 모두 거절된 보고를 다시 보내기, 한도를 합쳐 세고 돌려주기, 다른 컴퓨터가 되돌린 항목, 서버 기억을 겨눈 교정, 1MB를 넘는 보고, 읽기 전용, 요청 본문에 대화 기록이 없는지. `go test ./internal/server ./internal/cloud ./internal/mcpserver`, `go test ./internal/memory -run 'TestLearn'`
- 기준: AC-41~46의 보내기

### T15 정리의 재료와 도는 때

- 파일: `internal/memory/{learn,learn_reads,learn_material,learn_pairs,store}.go`, `internal/host/ops.go`, `internal/cloud/{send,write,choice,waiting}.go`, `internal/mcpserver/{learn_tools,cloud}.go`, `cmd/orbit-mem/memory_cmds.go`, `internal/memplugin/source/agents/cleanup.md`와 만든 결과, `internal/i18n/locales/{ko,en}/learn*.json`
- 끝 기준: 기억을 모두 서버에 두어도 정리가 시작되고, 재료에 서버의 기억과 갈라짐이 나온다.
- 시험: 앞당기기 한 번, 같은 갈라짐은 세 번까지, `autoLearn` 꺼짐, 끊긴 동안 시작하지 않음, 어제 끊긴 채 저장한 기억이 `saved`에 있는지, 두 곳의 중복 후보, 읽지 않은 세션이 쌓인 채 올린 뒤의 첫 재료. `go test ./internal/host ./internal/cloud ./internal/mcpserver`, `go test ./internal/memory -run 'TestLearn'`, `go test ./internal/memplugin`
- 기준: AC-36~38, 40, 46

### T16 문서와 버전

- 파일: `README.md`, `docs/server.md`, 버전 파일 셋(`internal/version/version.go`, `plugin/.claude-plugin/plugin.json`, `.claude-plugin/marketplace.json`)과 만든 플러그인
- 끝 기준: 「서버에 닿지 않으면 저장하지 않는다」는 글이 남아 있지 않고, 새 명령, 올리는 차례, 되살린 서버의 연결, 정리가 서버로 보내는 것이 적혀 있다. `scripts/release.sh --check-versions`가 통과한다.
- 시험: 문서의 명령을 임시 서버에서 돌려 본다. `make test-light`

### T17 처음부터 끝까지 확인

만든 실행 파일로 임시 서버와 컴퓨터 폴더 셋을 띄워 본다. 코드를 바꾸지 않는다.

1. AC-1~22, 25, 26, 29, 47~53을 실제 프로세스로. 서버를 끄고, 멈추고(`SIGSTOP`), 앞에 502를 내는 중계를 둔다. 컴퓨터의 프로세스를 `SIGKILL`로 죽인다.
2. 쓰는 사람의 하루: 끊긴 채 저장 열 개와 고침 다섯, 세션을 닫았다 열기, 다른 컴퓨터의 고침, 이어진 뒤 두 컴퓨터가 같은지.
3. 정리의 첫 실행: 이 컴퓨터의 기억 DB와 대화 기록을 임시 폴더에 복사하고, 임시 서버에 올린 뒤 정리 한 번을 끝까지 돌린다. 바뀐 기억의 목록과 버려진 항목의 까닭을 적는다. 설치된 orbit-mem과 실제 서버에는 닿지 않는다. 끝나면 복사본을 지운다.
4. 기다리는 것이 900건일 때의 시간(AC-17)과 사본을 복사해 여는 시간을 적는다.
5. `make release-check`(릴리스 전에 한 번).

## 기준과 작업

| 기준 | 작업 |
| --- | --- |
| 1~3, 6, 12, 17, 18, 51 | T10 |
| 4 | T10, T12 |
| 5 | T9, T10 |
| 7 | T2, T4, T7, T9 |
| 8, 19, 20 | T9 |
| 9, 15 | T2, T7, T9 |
| 10 | T6, T10 |
| 11, 16, 21 | T3, T10 |
| 13 | T7, T9 |
| 14 | T2, T10 |
| 22, 26 | T1, T5, T7 |
| 23, 24, 28 | T1, T5 |
| 25 | T1, T5, T11 |
| 27, 30, 33, 35 | T5 |
| 29 | T5, T11 |
| 31, 34 | T6 |
| 32, 58 | T12 |
| 36~38 | T15 |
| 39 | T13 |
| 40 | T13, T15 |
| 41~43 | T13, T14 |
| 44, 45 | T14 |
| 46 | T14, T15 |
| 47, 48, 52, 54, 59, 61 | T11 |
| 49, 50 | T9, T11 |
| 53, 60 | T3, T11 |
| 55 | T3, T10 |
| 56 | T8, T10 |
| 57 | T8, T12 |
