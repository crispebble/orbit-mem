# 기억을 보는 웹 화면과 유리 모양 — 일꾼용 상세

사람이 읽는 계획은 `2027-01-02-memory-web-plan.md`다. 여기에는 구조, 이름, 값, 시험만 적는다. 설계의 수용 기준 번호를 AC-n으로 부른다.

## 모두에게

- 시험을 먼저 쓴다. `AGENTS.md` 「시험」의 층과 `testtier.Heavy` 표지를 따른다. 끝 기준은 바꾼 패키지의 시험과 `make test-light`다. `internal/memory`를 고친 작업은 무거운 시험을 `-run`으로 좁힌다.
- 주석과 문서는 한국어, 내보내는 이름의 주석은 영어(지금 코드의 방식)다. 사람에게 보이는 글은 `internal/i18n/locales/{ko,en}`에 둘 다 넣는다. 「판」 대신 「버전」이라고 쓴다.
- 기억의 글, 찾는 말, 폴더 경로를 기록(log), 주소, 오류 글에 넣지 않는다.
- 화면의 자리, 크기, 문구는 승인된 시안을 따른다. 시안과 설계가 다르면 설계가 앞선다. 시안은 `style="--c:…"`로 색을 칠하지만 제품의 보안 설정은 `style` 속성을 막는다.
- 새 인터페이스를 만들지 않는다. 새 패키지는 `internal/memview` 하나다.
- 시험과 시안에는 지어낸 기억만 쓴다. 예시 주소는 `mem.example.com`, `192.168.0.10`이다.
- 줄 번호는 3bf0a568 기준이고, 작업은 0.30.1(053c1b83)에서 시작한다. 그사이 바뀐 곳이 있으니 이름으로 다시 찾는다.

## 바뀔 축

| 바뀔 것 | 근거 | 고른 것 | 고르지 않은 것과 까닭 |
| --- | --- | --- | --- |
| 웹에서 되는 일 | 설계 「바뀌는 축」 | `channelTable`의 `web` 줄 | 화면마다 검사: 새 화면이 빠뜨린다 |
| 화면의 수 | 같은 표 | 템플릿 하나씩, 틀과 부품은 공통 | 조각 템플릿을 따로 두기: 스크립트가 있을 때와 없을 때의 HTML이 갈라진다 |
| 모양의 값 | 같은 표 | `style.css` 맨 위의 변수 | 화면마다 값 |
| 선의 종류 | 같은 표 | 그래프 자료의 `lines` 묶음 | 선마다 종류 칸: 자료가 커진다 |
| 묶는 법과 줄의 종류 | 묶음이 이미 다섯 가지다 | `memview`의 순수 함수 | 기억 저장소에 두기: 날과 시간대가 원장의 규칙이 된다 |

## 구조

### 1. 공간을 여는 길: `internal/server/spaces.go`

```go
session func(token string) (User, error) // spaces의 새 칸 = Accounts.Session. 비어 있으면 거절한다

func (s *spaces) readOwn(token string, f func(st *memory.Store) error) error
func (s *spaces) writeOwn(token, mark string, f func(st *memory.Store, who memory.Who) error) error // 표시가 다르면 ErrOtherAccount
func (s *spaces) roomOwn(token string) error // nil, ErrFull, ErrDiskLow, ErrNoMeasure
```

- 셋 다 `session(token)`으로 계정을 얻고 `User.Space`를 연다. 이 질의가 재확인이다. 만료, 중지, 로그아웃이 한 조건에 들어 있다(`logins.go:646`).
- `readOwn`은 `openReady`를, `writeOwn`은 `room`, `with`, `low`를 쓴다. `who`는 여기서만 만든다: `Actor` 사람, `Channel` `web`, `Connection` `WebConnection(u.ID)`.
- 인자에 계정과 공간이 없다. 화면이 남의 것을 말할 방법이 없어야 한다.
- `mark`는 화면을 만들 때의 계정 표시다. `accountMark(userID) string` 하나가 계정 id의 SHA-256 앞 12자리로 만들고, 틀과 모든 쓰기 폼의 숨은 칸에 넣는다. `writeOwn`은 로그인한 계정의 것과 다르면 아무것도 바꾸지 않고, 화면은 지금 계정으로 다시 나온다. 한 컴퓨터가 두 계정에 기억을 옮기면 두 계정에 같은 id와 버전의 기억이 있다. 그래서 「남의 id는 없으니 404」만으로는, 다른 계정으로 로그인한 탭의 옛 폼이 지금 계정의 기억을 바꾼다.
- `Identity`에 공간과 권한을 채우지 않는다. 채우면 웹 로그인이 `read/write/call`까지 연다.

### 2. 쓰기 규칙: `internal/memory/rules.go`, `ledger.go`

- `ChannelWeb = "web"`, `OpChoose = "choose"`를 더한다.
- `channelTable[ChannelWeb]`는 `OpRevert`와 `OpChoose`만 참이다. 나머지 통로에서 `OpChoose`는 거짓이다.
- `trustTable`의 두 줄에도 `OpChoose`를 넣는다. 믿을 수 없는 쪽은 `{false, false, false}`다. `Trust`가 빈 글은 넘기기 전에 바깥 글로 바꾼다. 표는 빈 값을 AI의 글로 본다.
- `Who.channel()`은 `Connection`이 `web:`으로 시작하면 늘 `ChannelWeb`이다. `Channel`을 빠뜨려도 터미널의 권한이 되지 않는다.
- `setPin`은 웹 통로일 때만 거절한다. 통로를 적지 않은 자동화(`--actor automation`)는 하루 정리의 통로가 되고 표에서는 핵심을 올리지 못하지만, 지금은 표를 보지 않아 된다. 그것을 줄이지 않는다. `Link`, `LinkSaved`, `Unlink`, `Relink`, `Reviewed`, `FlagConflict`, `ResolveFlag`, `Acknowledge`, `Decide`, `AutoApply`는 첫머리에서 `checkWrite(who, OpEdit, "")`를 본다. 다른 네 통로는 고치기가 모두 되므로 지금과 같다.
- 고르기의 변경 종류는 `ChangeChoose = "choose"`다. 그대로 두기와 바꾸기 둘 다 이것이다.
- 새 오류 `ErrSplitSettled`, `ErrChangedSince`와 그 글(`locales/{ko,en}/memory.json`)은 이 작업이 한꺼번에 넣는다. T11과 T12가 같은 파일을 고치지 않게 하려는 것이다.
- `UpdateInput`에 안쪽 칸 `op`를 더하고 `permitted`가 비어 있지 않으면 그것으로 표를 본다.

통로로 갈리는 다른 곳은 다음과 같다.

| 곳 | 할 일 |
| --- | --- |
| `internal/memory/changes.go:192` `tellableChange` | 그대로. 웹의 변경은 세션에 알리지 않는다. 시험 한 줄 |
| `internal/metrics/tracking.go:841`, `849`, `857` | 그대로 |
| `internal/mcpserver/view.go:403` | 그대로. 이미 「웹에서」라고 한다 |
| `cmd/orbit-mem/ledger_cmd.go:86` | 웹의 변경이면 「웹에서」를 적는다 |
| `internal/memory/policy_test.go:22` | 열 하나, 줄 하나 |

### 3. 변경 기록 읽기: `internal/memory/ledger_read.go`

```go
type LedgerHead struct{ ID string; At int64; Kind, Actor, Channel, Session, Host, Connection, RevertOf, RevertedBy, Op string }
func (s *Store) LedgerHeads() ([]LedgerHead, error) // 적힌 차례, 옛것부터. 바뀌기 전 값과 글은 읽지 않는다

type ChangeStanding struct { // memory.Standing은 judge.go에 이미 있다
	Live bool
	Last LedgerHead
	With []string // 늘 함께 움직이는 다른 첫 변경
}
func Standings(heads []LedgerHead) map[string]ChangeStanding // 첫 변경 id마다. 순수 함수

type LedgerChange struct {
	LedgerEntry
	After    map[string]Memory // 그 줄이 남긴 버전. 완전히 지운 기억은 없다
	Reasons  map[string]string // 그 버전에 적힌 까닭(치운 까닭이 여기 있다). 완전히 지운 기억은 없다
	Linked   []Link            // 뗀 것도 든다
	Imported bool              // 서버로 옮길 때 생긴 연결과 핵심
	Stuck    error             // 되돌릴 수 없는 까닭. 되돌릴 수 있으면 nil
}
func (s *Store) LedgerChanges(ids []string) ([]LedgerChange, error)
func (s *Store) LedgerAbout(memoryID string) ([]LedgerChange, error) // 새것부터
```

- 첫 변경은 `RevertOf`가 빈 줄이다. 그 줄에서 시작한 되돌리기의 사슬에서 끝줄이 `Last`이고, 첫 변경이 지금 살아 있으면 `Live`다.
- `Op`는 늦은 쓰기가 남긴 `notes`의 `NoteOp`다(`late.go:100`). 늦게 온 세션 되돌리기가 갈라지면 첫 줄이 모든 기억의 값을 들고 나머지 줄은 비어 있다(`late_revert.go:118`). 한 줄씩 다시 적용하면 화면의 줄과 실제가 어긋난다. 그래서 사슬의 어디에서든 `Op`가 같은 되돌리기를 나눠 가진 첫 변경들을 `With`로 묶고, 그 뒤의 되돌리기와 다시 적용도 늘 함께 한다.
- `With`로 묶인 것들은 한 덩어리다. 하나라도 되돌릴 수 없거나, `Live`가 서로 다르거나, 화면의 묶음이 서로 다르면 모두 되돌릴 수 없는 것이다. 까닭은 「끊겨 있던 컴퓨터가 함께 되돌린 변경이라 여기서 되돌릴 수 없습니다」이고, 단추를 두지 않고 개수에서도 뺀다. 그 기억은 이력에서 되살린다. 일부만 움직이면 다른 묶음의 기억이 말없이 바뀌거나, 성공했다고 하고 아무것도 바뀌지 않는다.
- 되돌릴 수 없는지와 `Live`는 `memory`의 함수 하나(`blockStuck`, `ledger_read.go`)가 정하고 화면(`LedgerChange.Stuck`)과 `RevertChanges`가 함께 쓴다. 덩어리 때문에 막힌 것은 `ErrMovesTogether`다. 묶음이 다른지는 `memview`의 함수 하나가 정하고 화면과 `web_undo.go`가 함께 쓴다.
- 종류가 `revert`인데 `RevertOf`가 빈 줄이 있다(`late_revert.go:141`). 이미 되돌려진 것을 늦게 온 쓰기가 또 되돌린 것이다. 첫 변경으로 친다. 그 줄이 아무것도 바꾸지 않았으면 화면에는 「이미 되돌린 것을 되돌리려 했습니다」로 보이고 단추를 두지 않는다. 그사이 다시 적용된 글을 바꿨으면 「앞의 글로 되돌렸습니다」로 보이고 다른 줄처럼 되돌릴 수 있다.
- `LedgerChanges`는 `ledgerLinesTx`, `versionSnapshotTx`, `linkByID`를 쓴다.
- `Imported`는 연결이면 `OriginRef`가 `import: `로 시작할 때, 핵심이면 바로 앞 버전의 까닭이 `import: `로 시작하고, 그 연결이 줄의 연결과 같고, 그 버전이 생긴 지 1분 안일 때다.
- `Stuck`은 `sessionLineRefusal`(`revert.go:2480`)과 같은 규칙을 쓴다. 되돌리기와 화면의 단추가 다른 답을 내면 안 된다.

### 4. 함께 되돌리기와 되살리기: `internal/memory/revert_changes.go`, `revert.go`

```go
type SeenChange struct{ First, Last string } // 첫 변경과, 화면이 본 그 사슬의 끝줄
type ChangesRevert struct{ Changes []SeenChange; Redo bool }
type ChangesReverted struct {
	RevertResult
	Already bool          // 이미 그렇게 되어 있다. 오류가 아니다
	Stuck   []StuckChange // 되돌릴 수 없어 뺀 것: Change, Why
	Passed  []string      // 이미 앞의 글이라 지나친 첫 변경
}
func (s *Store) RevertChanges(in ChangesRevert, who Who) (ChangesReverted, error)
func (s *Store) RestoreSeen(id string, version, seen int, who Who) (VersionRestore, error)
```

- 트랜잭션 안에서 사슬의 끝줄이 `Last`와 같은지 먼저 본다. 모두 이미 바라는 상태면 `Already`, 하나라도 다르면 `ErrChangedSince`이고 아무것도 바꾸지 않는다.
- `Changes`에 한 덩어리(`With`)의 일부만 있으면 `ErrChangedSince`다. 저장소가 말없이 더하지 않는다. 더하면 화면이 보지 못한 것을 견주지 못한다.
- 변경이 하나면 끝줄로 `Revert`(`revert.go:839`)의 길로 간다. 둘 이상이면 `revertPlanned`(`:867`)와 `undoPlan`으로 세션 되돌리기와 같은 계산을 한다. 하나에 세션의 길을 쓰면 이미 돌아온 기억을 지나쳐 배우는 정리의 거절이 사라진다(`:2397`의 주석).
- 사슬은 첫 변경들에서 `revert_of`를 따라가는 재귀 질의로 읽는다. 끝줄까지의 걸음 수가 짝수면 살아 있는 것이다.
- 세션 되돌리기의 거절 가운데 「다른 세션이 다시 적용했다」(`Revived`)만 뺀다. 화면을 연 뒤에 다른 세션이 다시 적용한 것은 `Last`가 달라서 걸린다.
- 이미 앞의 글이라 지나친 줄은 `Passed`로 알린다. 말없이 빠지면 「모두 다시 적용」이 나오지 않고 단추가 계속 남는다.
- `RestoreSeen`은 `RestoreVersion`의 본문을 옮긴 것이다. 지금 함수는 `seen=0`으로 부른다. 지금 버전이 `seen`과 다르면 `ErrVersionConflict`이고, 비교는 트랜잭션 안에서 한다.
- `RevertConflict`에 `Back bool`을 더한다. 이미 앞의 글로 돌아와 있다는 뜻이다. `Confirmed`는 근거만 더해진 것(`SameSession`이면 다른 세션이 아니라 같은 세션이 다시 확인한 것), `Target`이 0이면 되살릴 버전이 없는 것이다.
- 묶음의 기억이 모두 이미 앞의 글이면 `ErrNothingToRevert`다.

### 5. 두 글 고르기: `internal/memory/split_choose.go`

```go
type SplitChoice struct{ Mark, Memory string; Lost bool; Seen int } // Lost면 밀린 글로 바꾼다
func (s *Store) ChooseSplit(in SplitChoice, who Who) (changeID string, err error)
```

- 그대로 두기: `openSplitsTx`, `noteBeforeTx`, `settleSplitTx(splitKept)`, `finishChangeTx`를 한 트랜잭션에서 한다. 변경 기록이 남는다.
- 바꾸기: `lostTextTx`로 글을 읽고 `believedText`로 본 뒤 `update`(`merges: true`, `op: OpChoose`)와 `settleSplitTx(splitMerged)`를 한 트랜잭션에서 한다.
- 글은 인자로 받지 않는다. 지금 글이 바깥 글이어도 밀린 글이 바깥 글이면 거절한다. `mergeSides`(`learn_splits.go:28`)는 그때 허용하므로 쓰지 않는다.
- 밀린 글이 제 출처를 가졌으면(`writtenTextTx`의 `sourced`) 그 버전의 출처를 고침에 함께 붙인다. 내가 한 말을 고르면 「내가 한 말」로 남아야 한다. AI의 글을 고르면 지금 고치기와 같이 앞의 출처가 남는다.
- 닫힌 표시는 `ErrSplitSettled`, 버전이 다르면 `ErrVersionConflict`다.

### 6. 보이는 것으로 바꾸기: `internal/memview`

DB, 공간, 계정을 열지 않는다. 가벼운 시험으로 끝난다.

| 파일 | 함수 |
| --- | --- |
| `groups.go` | `Groups(heads []memory.LedgerHead, loc *time.Location) []Group`, `Page(groups []Group, after string, n int) []Group` |
| `rows.go` | `Rows(c memory.LedgerChange, st memory.ChangeStanding, say Say) []Row`. 종류는 `saved`, `edited`, `replaced`, `merged`, `removed` |
| `words.go` | `Diff(a, b string) []Piece`, `Around(ps []Piece, n int) []Piece`. `Piece{Text, Mark}`의 `Mark`는 `same`, `added`, `gone` |
| `places.go` | `Places(ms []memory.Memory, pairs, names map[string]string) []Place`. `Place{ID, Name, Kind, Under, Color}` |
| `graph.go` | `GraphOf(ms, links, places, around) Graph` (T14) |

- `type Say func(key string, args ...any) string`이고 서버가 `view.T`를 넘긴다.
- `pairs`는 적용 대상의 키(`project:` 뒤의 글. 폴더는 `@<기기>/…`)에서 제품 이름으로, `names`는 연결 id에서 이름으로 가는 표다. `Accounts.ProductPairs`가 같은 꼴을 준다.
- 묶음의 키는 차례로 고른다: 배우는 정리면 그 변경, 세션이 있으면 세션, 아니면 통로와 연결과 `loc`의 날.
- 되돌린 줄은 묶음을 만들지 않는다. 묶음의 때는 첫 변경 가운데 가장 새것이다.
- 합침은 통로가 `learn_report`이고, 대신한 기억이 그 줄에서 새로 생긴 것이 아니거나 둘 이상을 대신했을 때다.
- 한 변경이 같은 일을 여러 기억에 했으면 한 줄로 모은다. `Imported`인 것도 한 줄로 모은다.
- 변경 하나가 줄을 여럿 내면(저장하면서 이은 것) 되돌리기 단추는 첫 줄에만 있다. 나머지 줄의 `Block`은 `same`이고 그 변경의 줄 수는 `Row.Parts`다.
- 적용 대상의 `ID`와 `Under`는 `Identify(space, places)`가 채운다. `Lookup`인 줄의 제목은 읽어서 `LookedUp`으로 채운다.
- 화면과 단추가 함께 쓰는 차례: `Standings`(모든 줄) → `Groups`(`through`까지) → `Page` → `LedgerChanges` → `Held` → `Rows` → `Fold` → `Bulk` → `SeenHash`. `through`는 첫 쪽을 만든 때의 원장 마지막 줄이다.
- 낱말 차이는 앞뒤의 같은 부분을 먼저 자르고, 남은 두 쪽의 낱말 수를 곱해 100만을 넘으면 통째로 바뀐 것으로 본다.
- `Place.ID`는 공간 id와 적용 대상의 SHA-256 앞 6자리다. 색은 제품이 처음 생긴 차례 × 137.5°로 정한 `#rrggbb`이고, 저장소는 제 제품의 옅은 색이다.
- 저장소의 이름은 원격 주소의 마지막 이름이고, 겹치면 앞의 이름까지 붙인다. 폴더는 폴더 이름과 컴퓨터 이름이다.

### 7. 길, 틀, 머리글

| 일 | 파일(`internal/server/`) |
| --- | --- |
| 모든 기억, 기억 하나, 찾기의 차례 | `web_memories.go`, `searches.go` |
| 바뀐 것 | `web_changes.go` |
| 되돌리기, 되살리기, 고르기 | `web_undo.go` |
| 그래프 | `web_graph.go` |
| 돌아올 주소, 첫 화면 | `web_return.go` |
| 틀 | `web/app.html`(사이드바가 있는 화면), `web/layout.html`(로그인 쪽) |
| 템플릿 | `web/memories.html`, `changes.html`, `graph.html`, 함께 쓰는 `memory.html` |
| 모양 | `web/style.css`(값, 틀, 부품), `web/memory.css`(기억 화면 셋) |
| 스크립트 | `web/app.js`, `web/graph.js` |
| 글 | `internal/i18n/locales/{ko,en}/web_memory.json` |

| 길 | `need` | 만드는 작업 |
| --- | --- | --- |
| `GET /memories`, `POST /memories`(찾기와 거르기), `GET /memories/{id}` | `needMemory` | T8 |
| `GET /changes`, `GET /changes/{change}/{id}` | `needMemory` | T9 |
| `POST /changes/{change}/undo`, `/redo`, `POST /memories/{id}/restore`, `/split` | `needMemory` | T13 |
| `GET /graph`, `GET /graph.json`, `POST /graph/find` | `needMemory` | T14 |
| `GET /memory.css`, `/app.js`, `/graph.js` | `needAsset` | T8, T10, T15. 스크립트 태그도 그 파일을 만드는 작업이 넣는다 |
| `PUT /v1/products` | `needWrite` | T4 |

- `needMemory`는 `needWeb`과 같은 확인을 지난다. `guardPage`가 이것일 때만 보안 설정 끝에 `; script-src 'self'; connect-src 'self'`를 붙인다. 스크립트 태그도 이때만 낸다. 화면이 스스로 켜는 깃발은 두지 않는다.
- 꾸밈 파일 넷은 처리 함수 하나가 준다. 내용의 해시를 `ETag`로 내고 `Cache-Control: no-cache`다.
- `returnTo(raw string) string`은 받은 글을 쓰지 않는다. 아는 길, id의 꼴, `in`, `through`, `after`만 읽어 주소를 새로 만들고, 아니면 첫 화면이다.
- 첫 화면은 `firstPage(token)` 하나가 정한다. `/`, 로그인 성공, 이미 로그인한 `/login`이 함께 부른다.
- 메뉴의 7일 수(화면의 줄 수)와 두 글의 수는 `withViewer` 한 곳에서 읽고, 실패하면 수 없이 낸다. 연결 관리는 기억 DB 없이도 나와야 한다. 센 수는 DB의 순번(`memory.Clock`)과 7일이 지나는 때로 기억해 둔다(`menu_counts.go`). 줄의 수는 `memview.Rows`가 있어야 세므로 T9가 넣고, T6은 수 없는 메뉴를 만든다.
- 기억 화면의 오류는 `showServerError`에 그대로 넘기지 않는다. 오류 글에 기억의 글이 들 수 있다(`http.go:439`). `memory.Fault(err)`나 오류의 종류만 기록한다.
- 연결 이름은 `Accounts.Devices`에서 읽는다. `ConnectionNames`는 해제한 연결을 뺀다.

### 8. 화면과 `app.js`의 약속

서버는 늘 화면 전체를 만들고 스크립트가 필요한 부분만 꺼낸다.

| 약속 | 내용 |
| --- | --- |
| 자리 | `data-part="nav"`, `"list"`, `"memory"`, `"notice"` |
| 바꾸는 것 | 링크와 폼의 `data-swap="list notice"`. 없으면 브라우저의 보통 이동이다 |
| 요청 | 머리글 `Orbit-Script: 1`. 로그인이 없으면 303 대신 401과 빈 본문이다 |
| 401 | `/login?notice=ended&next=<지금 길>`로 화면 전체를 옮긴다 |
| 쓰기의 답 | 성공은 303 뒤의 화면, 거절은 409와 까닭이 든 같은 화면. 둘 다 부분만 끼운다 |
| 부분이 없는 답, 끊김 | 아무것도 지우지 않고 `notice`에 미리 둔 글을 보인다 |
| 계정 | 틀과 모든 답에 계정 표시(구조 1)가 있다. 답의 표시가 화면의 것과 다르면 부분을 끼우지 않고 화면 전체를 새로 연다. `sessionStorage`의 키는 표시로 시작하고, 다른 표시의 것은 지운다 |
| 차례 | 부분마다 번호와 `AbortController`. 마지막 번호의 답만 끼운다 |
| 이력 | 기억 열기는 `pushState`, 쓰기와 찾기는 `replaceState`. 찾은 말, 거르기, 스크롤은 `history.state.key`로 찾는 `sessionStorage`에만 둔다 |
| 돌아옴 | 새로 읽힌 화면이면 저장한 폼을 다시 보내고 자리를 되돌린다. 브라우저가 옛 화면을 그대로 꺼냈으면(`pageshow`의 `persisted`) 부분을 다시 받는다 |
| 초점 | 같은 `id`가 있으면 그것, 없으면 그 부분의 제목(`tabindex="-1"`). `aria-live`인 틀은 바꾸지 않고 안의 글만 바꾼다 |
| 스크롤 | `data-scroll`인 칸은 목록을 바꿔도 두고, 새 찾기면 맨 위로 간다 |
| 글 | `<div hidden id="words" data-failed="…">`에 템플릿이 `{{.T "web.…"}}`로 넣는다. 스크립트 안에 글을 두지 않는다 |

- `app.js`는 `window.orbitMem`에 둘을 내놓고 `graph.js`는 그것만으로 서버에 묻는다. 401, 계정 표시, 끊김, 부분 꺼내기를 한 곳에서 한다.
  - `load(path, part)`: 화면을 받아 `data-part`가 `part`인 요소를 준다. 로그인이 끝났거나 계정이 다르면 화면 전체를 옮기고, 실패하면 `notice`에 글을 넣고 `null`을 준다.
  - `json(path, form)`: 자료를 받아 준다. `form`이 있으면 POST다. 실패와 계정은 위와 같다. 204는 `null`이다.
- 링크의 `data-swap`이 가리키는 자리가 지금 화면에 하나라도 없으면 브라우저의 보통 이동이다(그래프에서 적용 대상을 누를 때).
- 찾기 폼의 숨은 칸 `near`는 기본이 1이고, 치는 동안만 스크립트가 비운다. `near=1`이면 서버가 처음부터 비슷한 말까지 찾는다. 비었으면 낱말이 맞는 것을 찾고, 하나도 없을 때만 비슷한 말까지 찾는다.
- 찾거나 거른 목록에서 연 기억의 「N / M」과 앞뒤는 스크립트가 화면의 목록에서 다시 계산한다. 서버의 답은 처음 목록 기준이다.
- 로그인마다 도는 찾기 하나와 기다리는 찾기 하나를 둔다. 새것은 기다리던 것을 밀어내고, 도는 것은 끝까지 간 뒤 답을 버린다.
- 목록의 「50개 더 보기」는 보일 수(`n`)를 보내 처음부터 다시 만든다.
- 묶음은 `변경 id, all=1, through=<첫 쪽을 연 때의 마지막 줄 id>, seen=<본 것의 해시>`를 폼으로 보낸다. `seen`은 단추가 다룰 첫 변경과 그 사슬의 끝줄을 차례대로 이은 글의 해시다. 되돌릴 수 없는 줄은 뺀다.
- 서버는 `memview.Groups`로 `through`까지의 묶음을 다시 구해 `seen`과 견준다. 모두 이미 바라는 상태면 「이미 되돌렸습니다」, 다르거나 `through`가 없어졌으면 409와 지금의 화면이고 아무것도 바꾸지 않는다. 한 줄의 단추는 그 줄과 `With`의 모든 첫 변경과 끝줄을 보낸다.
- 이렇게 하는 까닭: 화면을 연 뒤에 다른 세션이 되돌렸던 것을 다시 적용하거나, 서버의 시간대가 바뀌어 하루의 경계가 달라지면, 같은 단추가 사람이 보지 못한 변경을 되돌린다.
- 쪽은 `?through=<줄 id>&after=<앞쪽 마지막 묶음의 가장 새 첫 변경 id>`다. 그 줄이 없으면 첫 쪽이다.

### 9. `GET /graph.json`

```json
{"places":[{"id":"3fa2c1","name":"bookmark-web","kind":"repo","under":"a81c09","color":"#7fb2ff"}],
 "memories":[{"id":"m-…","title":"…","kind":"fact","in":0,"made":0,"at":0,"core":true,"old":true}],
 "lines":[{"kind":"link","of":[[0,5,"까닭"]]},{"kind":"replaced","of":[[3,9,""]]}]}
```

- `in`과 `of`의 앞 둘은 배열의 자리 번호다. `core`와 `old`는 참일 때만 나온다. `kind`는 `all`, `product`, `repo`, `folder`, `unknown`이다.
- `?around=<기억 id>`면 두 걸음 안만 준다. 기억 하나의 작은 그래프가 쓴다.
- 점의 카드는 `/memories/{id}`의 `memory` 부분을 받아 쓴다. 본문을 JSON으로 보내는 길은 두지 않는다.
- `POST /graph/find`는 `{"ids":[]}`를 준다. `/memories`의 찾기와 같은 차례표를 지난다.

### 10. 제품과 저장소의 짝

`internal/cloudapi/products.go`:

```go
const PathProducts = "/v1/products"
const MaxProductPairs = 2000
type ProductPair struct{ Key, Product string } // 원격 키, 또는 보내는 컴퓨터의 폴더 경로
type ProductsIn struct{ Pairs []ProductPair }
func ProductsTag(pairs []ProductPair) string // 정렬한 짝의 해시. 양쪽이 이것만 쓴다
func ValidPair(p ProductPair) bool           // 컴퓨터는 이것으로 거르고 서버는 이것으로 거절한다
// ChangesOut에 더한다: Products *string — 이 연결의 짝의 해시. nil이면 보내지 않는다(읽기 전용)
```

```sql
CREATE TABLE IF NOT EXISTS product_pairs (
  device_id TEXT NOT NULL REFERENCES devices(id),
  key       TEXT NOT NULL,
  product   TEXT NOT NULL,
  at        INTEGER NOT NULL,
  PRIMARY KEY (device_id, key)
);
```

- 서버(`internal/server/products.go`): `Accounts.SetProducts(id Identity, pairs)`가 한 트랜잭션에서 쓰기 권한을 다시 보고 통째로 바꾼다. 제품이 그대로인 짝의 `at`은 바꾸지 않는다. 모두 새로 적으면 짝 하나를 고친 컴퓨터의 옛 짝이 모두 새것이 된다. 키는 온 그대로 두고, `Accounts.ProductPairs(user string) (map[string]string, error)`가 읽을 때 `place.DeviceKey`를 붙인다. 같은 키는 `at`이 큰 것이 이긴다.
- 거절(400, 일부만 받지 않는다): 2,000쌍 초과, 겹친 키, `ValidPair`가 거짓인 짝. `ValidPair`는 `place.ValidName`에 어긋난 이름, 폴더도 원격 키도 아닌 키, `@`로 시작하는 키에 거짓이다. 컴퓨터가 먼저 거르지 않으면, 설정의 이상한 줄 하나 때문에 그 컴퓨터의 짝이 영영 오르지 않고 주고받을 때마다 다시 보낸다.
- 지우기: `revoke`가 같은 트랜잭션에서, `dropUser`는 `devices`보다 먼저 지운다. 외래 키가 켜져 있다.
- 올리기: `accounts.go:366`의 `upgradeFrom2`, `dropLogins`, 관리자 정하기, `upgradeSettings`를 모두 `from < 3`으로 묶는다. 버전 3에서는 `accountsSchema`와 버전만 돌린다.
- 컴퓨터(`internal/cloud/products.go`): 순수 함수 `pairsOf(scopes []string, device string, m place.Map) []cloudapi.ProductPair`와 `func (d Dir) SendProducts(ctx context.Context, m place.Map) error`. 서버가 준 해시는 `SetConnectionNames`처럼 사본에 적는다.
- 부르는 곳은 `cmd/orbit-mem/cloud_cmd.go`의 `cloudSync`와 훅이 띄우는 `sync --auto`에서 `d.Sync`가 성공한 뒤 둘뿐이다. 5초로 자르고 오류는 삼킨다.
- 계정, 사본의 적용 대상, 적어 둔 해시는 `d.lock` 하나를 쥐고 읽고, 보낼 때는 그때 읽은 계정의 토큰을 쓴다. 따로 읽으면 그 사이 다른 계정으로 로그인했을 때 앞 계정의 저장소 이름이 뒤 계정으로 간다.

## 늘 참이어야 하는 것

| 문장 | 지키는 한 곳 | 시험 | 작업 |
| --- | --- | --- | --- |
| 웹 요청은 로그인한 계정의 공간만 연다 | `readOwn`, `writeOwn` | 계정 셋, 모든 `needMemory` 길에 남의 id를 무작위로 넣고 답에 남의 글이 없고 남의 DB가 그대로인지 본다 | T6이 틀을 만들고 T8, T9, T13, T14가 길을 더한다 |
| 다른 계정으로 만든 화면의 폼은 아무것도 바꾸지 않는다 | `writeOwn`의 계정 표시 | 두 계정에 같은 기억을 옮겨 두고, A의 폼을 B의 로그인으로 모든 쓰기 길에 보낸다 | T6이 틀을, T13이 길을 |
| 웹 통로는 되돌리기와 고르기만 쓴다 | `Who.channel`, `channelTable` | 통로 × 동작 표, 저장소의 쓰기 함수마다 웹으로 불러 보기 | T2 |
| 묶음은 모두 되거나 하나도 안 된다 | `revertPlanned`의 트랜잭션 | 세션 셋의 저장, 고침, 대체, 정리, 완전 삭제를 무작위로 섞고, 오류면 DB의 모든 줄이 같은지 본다 | T11 |
| 되돌리고 다시 적용하면 같은 내용이다 | `RevertChanges` | 같은 무작위 입력으로 하나, 모두, 다시 적용을 섞어 되풀이한다 | T11 |
| 사람이 보지 못한 변경은 건드리지 않는다 | `RevertChanges`의 `Last` 비교, `web_undo.go`의 `seen` | 화면을 연 뒤에 무작위로 저장, 되돌리기, 다시 적용, 완전 삭제를 더하고 시간대를 바꾼다. 되돌렸으면 본 것만 바뀌었고, 아니면 아무것도 바뀌지 않았다 | T11, T13 |
| 화면의 줄이 살아 있다고 하면 그 변경의 글이 지금 글이다 | `Standings`의 `With` | 갈라진 늦은 세션 되돌리기를 위의 두 무작위 입력에 섞는다 | T3, T11 |
| 쪽을 이으면 모든 첫 변경이 한 번씩 나온다 | `memview.Groups`, `Page` | 때가 같은 줄과 사이에 든 줄을 무작위로 넣는다 | T5 |
| 바깥 글은 골라도 지금 글이 되지 않는다 | `trustTable`의 `OpChoose` | 밀린 글의 등급 × 지금 글의 등급 | T12 |
| 기억의 글은 글자로만 나온다 | `html/template`, 스크립트의 `textContent` | 무작위 태그 글을 모든 화면에. 템플릿의 `template.HTML`, 스크립트의 `innerHTML`, `outerHTML`, `insertAdjacentHTML`, `document.write`, `createContextualFragment`를 막는 이름 시험. `DOMParser`는 부분을 꺼내는 함수 하나에서만 쓴다 | T8, T9, T10, T15 |
| 스크립트는 기억 화면에만 있다 | `guardPage`의 `needMemory` | 모든 길의 머리글과 `<script` | T6 |
| 찾는 말과 폴더 경로는 주소에 없다 | `returnTo`, `Place.ID` | 답의 `href`, `action`, `Location`을 모두 훑는다 | T6, T8, T9 |

## 함정

| 함정 | 자리 | 작업 |
| --- | --- | --- |
| `Who`에 통로를 비우면 사람은 터미널이 되어 완전 삭제까지 열린다 | `internal/memory/rules.go:61` | T2, T6 |
| `trustTable`에 새 동작을 빠뜨리면 모두 거절된다 | `rules.go:206`, `225` | T2 |
| `ResolveFlag`는 `resolved_by`를 적어 표시를 굳힌다. 되돌려도 열리지 않는다 | `audit.go:156`, `split_settle.go:46` | T12 |
| `By`가 빈 옛 표시는 어떻게 닫아도 다시 열리지 않는다. 고르기 전에 그렇게 알린다 | `split_settle.go:47` | T12, T13 |
| `mergeSides`는 공통 글을 모르면 거절한다. 고르기에 쓰지 않는다 | `learn_splits.go:42` | T12 |
| 충돌의 `Later`는 줄 id다. 때와 연결은 따로 읽는다 | `revert.go:781` | T13 |
| `List`와 `Find`의 기억에는 `Sources`와 `Links`가 없다. 「내가 한 말」은 `Trust == TrustOwner`, 바깥 글은 `memory.Untrusted`로 본다 | `store.go:2365` | T8 |
| `Limit`은 화면의 거르기보다 먼저 자르고 0은 20이다. 모두 받아 거른 뒤 60개로 자른다 | `store.go:2318` | T8 |
| `FindInput.Scope`는 하나만 받는다. 제품을 고르면 그 저장소의 기억도 보여야 한다 | `store.go:2250` | T8 |
| POST의 주소 값은 지워진다. `through`는 폼에 둔다 | `internal/server/web.go:146` | T9, T13 |
| 로그인이 없으면 303이라 `fetch`가 따라가 로그인 화면을 목록에 끼운다 | `web.go:172` | T6, T10 |
| 버전 3에서 앞 버전의 올리기 단계가 돌면 서버가 켜지지 않는다(`duplicate column name: state`). 그 단계를 지나도록 고치기만 하면 관리자 정하기가 돌아 일반 계정이 관리자가 된다 | `accounts.go:366`, `382` | T4 |
| 지금 있는 시험 둘이 웹 연결로 저장하고 고친다. 하나는 실패하고, 하나는 조용히 아무것도 시험하지 않게 된다 | `internal/host/connection_test.go:63`, `internal/cloud/ahead_random_test.go:551` | T2 |
| 사본 이름이 `before-accounts-4-`로 바뀐다. 시험 셋과 `docs/server.md`를 고친다 | `accounts_upgrade_test.go:337`, `admin_test.go:1283` | T4 |
| `productsOf()`는 설정을 못 읽어도 nil이다. 그대로 보내면 서버의 짝이 지워진다. 읽기에 실패했으면 보내지 않는다 | `cmd/orbit-mem/place_cmd.go:21` | T7 |
| `d.Client(a)`로 짝을 보내다 거절되면 새 연결의 상태를 더럽힐 수 있다. `a.Client()`를 쓴다 | `internal/cloud/access.go:122` | T7 |
| 사본의 폴더 범위는 `@<기기>/…`다. `place.FromDevice`로 제 것만 푼다 | `internal/place/place.go:283` | T7 |
| 글 키 시험은 `web/*.html`, `server/*.go`, `web.json`만 본다. `memview`와 `web_memory.json`을 더한다 | `web_test.go:771`, `796` | T8 |
| 인라인 검사는 `<script`를 모두 막는다. `src`만 있는 태그를 기억 화면에서만 허용한다 | `drawing_test.go:150` | T6 |
| 여는 길의 목록 시험과 공간을 여는 파일의 목록 시험에 새 것을 적는다 | `access_test.go:337`, `391` | T6 이후의 모든 화면 작업 |

## 작업

역할은 `orbit-code:`의 이름이다. 작업마다 `reviewer`가 본다. 시험 명령에 `make test-light`가 늘 더해진다.

### T1 유리 모양

- 역할: `designer`. 파일: `web/style.css`, `layout.html`, `app.html`(새로), 지금 있는 템플릿 모두, `drawing.html`, `web_pages.go`의 꾸밈 파일 처리, `web.go`의 템플릿 읽기(`:42`, 화면마다 틀을 고른다).
- 하는 일: 승인된 시안의 값과 틀을 옮긴다. 기능, 주소, 문구, 폼의 이름은 바꾸지 않는다. 사이드바에는 아직 없는 기억 메뉴를 넣지 않는다.
- 시안 폴더에 `real.mjs`를 더한다. 임시 데이터 폴더로 서버를 띄우고, 지어낸 계정을 만들고, 다섯 크기 × 밝게와 어둡게 × Chromium과 WebKit으로 모든 화면을 찍으며 `shoot.mjs`와 같은 검사를 한다.
- 시험: 지금 있는 웹 시험이 고치지 않고 통과한다. 모양 때문에 깨진 시험은 그 까닭을 보고한다. 꾸밈 파일의 `ETag`와 304.
- 명령: `go test ./internal/server`, `node real.mjs`. 화면 시험의 도우미가 무거운 층이라 `make test-light`는 건너뛰고, 이름으로 고르면 가입, 첫 설정, 사용자, 연결 허용의 시험이 빠진다.
- 기준: AC-51(지금 화면), 52, 55.

### T2 웹에서 쓸 수 있는 일

- 역할: `worker`. 파일: `internal/memory/{rules,ledger,core,store,links,lifecycle,audit}.go`, `policy_test.go`, `internal/host/connection_test.go`, `internal/cloud/ahead_random_test.go`, `cmd/orbit-mem/ledger_cmd.go`, `locales/*/{cli,memory}.json`.
- 하는 일: 구조 2.
- 시험: 통로 × 동작 표. `Who{Connection: WebConnection(u)}`로 `Save`, `Update`, 대체, 치우기, `Forget`, `SetPin`, `Link`, `Unlink`, `Reviewed`, `FlagConflict`, `ResolveFlag`를 부르면 모두 `ErrNotAllowed`이고 DB가 그대로다. 다른 통로의 핵심 올리기와 잇기는 지금과 같다. `ledger` 출력에 「웹에서」가 나온다.
- 지금 있는 시험 둘을 고친다. `connection_test.go`의 웹 줄은 다른 연결이 저장한 것을 웹이 되돌리고 그 줄에 `web:u-1`이 남는지 본다. `ahead_random_test.go`의 `app()`은 `DeviceConnection`으로 바꾸고, 고침과 완전 삭제가 실제로 한 번 이상 됐는지 세어 확인한다.
- 명령: `go test ./internal/memory -run 'Policy|Pin|Channel|Link|Reviewed|Flag'`, `go test ./internal/host -run Connection`, `go test ./internal/cloud -run Offline`, `go test ./cmd/orbit-mem -run Ledger`.
- 기준: AC-25(출력), 26.

### T3 변경 기록 읽기

- 역할: `worker`. 파일: `internal/memory/ledger_read.go`, 그 시험.
- 하는 일: 구조 3.
- 시험: 되돌리기와 다시 적용을 무작위로 이은 사슬에서 `Standings`가 글로 본 상태와 같다. 완전히 지운 기억의 줄은 `After`에 없고 `Stuck`이 있다. 쓴 이와 세션이 빈 옛 기록도 나온다. 옮겨 온 연결과 핵심이 `Imported`다. 갈라진 늦은 세션 되돌리기(`late_revert_test.go:292`의 경우를 넓힌다)에서 `With`가 서로를 가리키고, 그 뒤에 되돌리기와 다시 적용을 이어도 그대로다. 한 세션이 제 기억을 고치고 앞 세션의 변경을 되돌린 뒤 늦게 되돌려진 경우(두 차례 모두)와, 묶인 것 하나가 완전히 지워진 경우에 모두 되돌릴 수 없는 것이 된다. `RevertOf`가 빈 되돌리기 줄.
- 명령: `go test ./internal/memory -run LedgerRead`.
- 기준: AC-5, 7, 8, 9, 15, 16, 19의 바탕.

### T4 계정 DB 4와 짝 받기

- 역할: `worker-deep`. 파일: `internal/cloudapi/products.go`, `api.go`, `internal/server/{accounts,admin,products,http,routes}.go`, `testdata/accounts-v3.sql`, `accounts_upgrade_test.go`, `admin_test.go`, `access_test.go`.
- 하는 일: 구조 10의 서버 쪽.
- 시험: 짝 하나를 고쳐 보내면 나머지의 `at`이 그대로다. 버전 1, 2, 3에서 올린 표의 꼴이 새것과 같고, 버전 3의 일반 계정 하나짜리 DB를 올려도 관리자가 생기지 않는다. 버전 3의 설정 값이 그대로다. 사본이 남는다. 읽기 연결의 `PUT`은 거절. 두 연결이 다르게 말하면 나중 것, 한 연결을 해제하면 남은 것. 계정 지우기가 된다. 거절하는 입력은 아무것도 바꾸지 않는다.
- 명령: `go test ./internal/server -run 'Upgrade|Products|DropUser|Revoke|Routes'`, `go test ./internal/cloudapi`.
- 기준: AC-46, 47, 48의 서버 쪽, 54.

### T5 보이는 말로 바꾸기

- 역할: `worker`. 파일: `internal/memview/{groups,rows,words,places}.go`, `locales/*/web_memory.json`.
- 하는 일: 구조 6에서 `graph.go`를 뺀 것.
- 시험: 설계 「바뀐 것」의 두 표를 한 줄씩. 무작위 원장에서 쪽을 이으면 모든 첫 변경이 한 번씩 나온다. 서울과 UTC의 날 경계. 낱말 차이를 이어 붙이면 앞글과 뒷글이 그대로 나온다. 5만 자 두 글의 차이가 0.5초 안에 끝난다. 제품 30개의 색이 모두 다르고 제품이 늘어도 앞의 색이 같다. 이름이 겹치는 저장소. 함께 움직이는 변경(`With`)과 `RevertOf`가 빈 되돌리기 줄.
- 명령: `go test ./internal/memview ./internal/i18n`.
- 기준: AC-5, 6, 7, 8, 9, 13, 49의 계산.

### T6 공간과 문

- 역할: `worker-deep`. 파일: `internal/server/{spaces,web,routes,web_return,web_pages,web_admin}.go`, `web/{app,login,memories}.html`, `locales/*/{web,server}.json`, `access_test.go`, `drawing_test.go`, `web_test.go`.
- 하는 일: 구조 1과 구조 7의 `needMemory`, `returnTo`, `firstPage`, 수 없는 메뉴. 길은 T8부터 저마다 더한다. 시험을 위해 `GET /memories`를 빈 화면으로 먼저 둔다. 글은 `web.json`에 넣는다. `web_memory.json`은 함께 도는 T5가 만든다.
- 첫 화면은 계정에 기억이나 살아 있는 연결이 있으면 `/changes`다. `/changes`가 생기는 T9 전까지는 `/memories`로 둔다.
- 시험: 로그인이 없을 때 303과 401. 돌아올 주소의 나쁜 값(`//evil.example`, `https://evil.example`, `/\evil`, 모르는 길, `%2f%2f`). 로그인 확인과 쓰기 사이에 로그아웃, 중지, 만료가 끼면 쓰지 않는다. 용량이 찼을 때와 디스크를 재지 못할 때의 `roomOwn`. 모든 길의 보안 설정과 `<script`. 기억 DB가 깨져도 `/connections`가 나온다. 두 계정에 같은 기억을 옮겨 두고 A의 표시를 B의 로그인으로 보내면 B의 기억이 그대로다. 로그인 뒤 `/connections`를 기대하던 지금 시험은 새 첫 화면에 맞춘다.
- 명령: `go test ./internal/server`.
- 기준: AC-1, 2, 3, 4의 틀, 23의 틀, 36, 50.

### T7 컴퓨터가 짝을 보내기

- 역할: `worker`. 파일: `internal/cloud/{products,cloud}.go`, `cmd/orbit-mem/{cloud_cmd,place_cmd}.go`.
- 하는 일: 구조 10의 컴퓨터 쪽.
- 시험: 해시가 같으면 요청이 없다. 서버에 기억이 없는 저장소의 이름이 요청에 없다. 설정을 못 읽으면 보내지 않는다. 제품이 둘인 저장소는 뺀다. 2,001개면 최근에 바뀐 기억의 저장소부터 2,000개다. 보내기가 500이나 시간 초과여도 `cloud sync`의 결과와 종료 코드가 같다. 다시 로그인하면 다시 보낸다. 설정에 이상한 줄이 있어도 나머지는 오르고 다음 주고받기에 다시 보내지 않는다. 받기와 보내기 사이에 다른 계정으로 로그인하면 보내지 않는다.
- 명령: `go test ./internal/cloud -run Products`, `go test ./cmd/orbit-mem -run 'CloudSync|Products'`.
- 기준: AC-46, 47, 48.

### T8 모든 기억과 기억 하나

- 역할: `worker`. 노력: `high`. 파일: `web_memories.go`, `searches.go`, `routes.go`, `web/{memories,memory,app}.html`, `memory.css`, `web_test.go`, `access_test.go`, `web_memory.json`.
- 하는 일: 목록, 거르기, 찾기, 기억 하나(출처, 이어진 기억, 이력, 바뀐 곳), 빈 화면과 읽지 못함, 사이드바의 적용 대상. 단추 가운데 쓰는 것은 아직 내지 않는다. `real.mjs`에 지어낸 기억을 넣는 곳을 더한다.
- 시험: 거르기와 순서의 짝마다 맞는 기억만 나온다. 60개 한도가 거른 뒤에 걸린다. 「50개 더 보기」의 빠짐과 겹침. 태그가 든 글, 200자 제목, 띄어쓰기 없는 본문. 기한 지남, 바깥 글 표시. 찾기 셋을 겹쳐 보내면 가운데 것이 돌지 않는다. 찾는 말이 `href`, `action`, `Location`, 기록에 없다. 기억이 없는 계정의 연결 안내(`--no-apps`, `http` 포함). 암호화되지 않은 주소의 안내.
- 명령: `go test ./internal/server -run 'Memories|Memory|Search|Keys'`, `node real.mjs`.
- 길어지면 「목록, 거르기, 찾기」와 「기억 하나」로 나눈다.
- 기준: AC-4, 10, 11, 12, 14, 31, 36, 37, 39, 40, 41, 46, 51, 53, 56.

### T9 바뀐 것

- 역할: `worker`. 파일: `web_changes.go`, `routes.go`, `web/{changes,app}.html`, `memory.css`, `web_return.go`(첫 화면), `web_admin.go`(메뉴의 수), `access_test.go`, `web_memory.json`.
- 하는 일: 묶음, 줄, 8줄과 「나머지 보기」, 쪽, 거르기, 맨 위의 두 글, 바뀐 것 하나. 되돌려진 줄의 표시. 단추는 아직 내지 않는다.
- 시험: 설계의 보기 기준마다 하나. 쪽을 넘기는 사이 새 변경. 없어진 `through`와 `after`. 해제한 연결의 이름. 터미널이 둘인 날. 서버 시간대가 UTC일 때의 표시. 빈 계정의 연결 안내. 못 여는 기억 DB에서 이 화면은 까닭을, 연결 관리는 수 없는 메뉴를 보인다. 메뉴의 수가 화면의 줄 수와 같다.
- 명령: `go test ./internal/server -run Changes`, `node real.mjs`.
- 기준: AC-1, 4, 5, 6, 7, 8, 9, 10, 11, 13, 14, 32, 39, 51.

### T10 `app.js`

- 역할: `worker`. 노력: `high`. 파일: `web/app.js`, `app.html`, `routes.go`, `access_test.go`, 시안 폴더의 `real-flow.mjs`.
- 하는 일: 구조 8. 메뉴 서랍도 여기서 한다.
- 시험: `real-flow.mjs`가 두 엔진에서 본다. 답의 차례를 거꾸로 늦춰도 마지막에 친 말의 결과가 남는다. 로그인을 끝낸 뒤 누르면 화면 전체가 로그인으로 간다. 뒤로 가기에서 찾은 말, 거르기, 자리가 그대로이고 다시 보낼지 묻지 않는다. 뒤로 가서 나온 화면이 지금 상태다. 서버를 끄고 누르면 화면이 남고 알림이 나온다. 키보드의 초점이 사라지지 않는다. 스크립트를 끄고도 같은 길이 모두 된다. A가 찾고 로그아웃한 탭에서 B가 로그인해 뒤로 가도 A가 찾은 말이 나오지 않는다. 다른 탭에서 계정을 바꾼 뒤 옛 탭에서 누르면 화면 전체가 새로 열린다. 「늘 참이어야 하는 것」의 이름 시험(Go).
- 명령: `node real-flow.mjs`, `go test ./internal/server -run 'Scripts|Routes'`.
- 기준: AC-2, 38, 39, 40.

### T11 함께 되돌리기와 되살리기

- 역할: `worker-deep`. 파일: `internal/memory/{revert_changes,revert}.go`, 그 시험. 오류의 글은 T2가 넣어 두었으니 `memory.json`을 고치지 않는다.
- 하는 일: 구조 4.
- 시험: 「늘 참이어야 하는 것」의 둘. 하나만 되돌렸다가 다시 적용한 뒤의 모두 되돌리기. 다른 세션이 그 뒤에 고친 것, 근거만 더한 것, 완전히 지운 것이 섞인 묶음. 다른 세션이 기억 하나를 앞으로 돌려 둔 묶음에서 `Passed`에 그 줄이 있다. 화면이 본 뒤에 다른 세션이 다시 적용했으면 `ErrChangedSince`다. 함께 움직이는 변경 가운데 하나만 부르면 거절되고 아무것도 바뀌지 않는다. 모두 부르면 모두 움직인다. T3의 되돌릴 수 없는 두 경우는 어떻게 불러도 아무것도 바뀌지 않는다. 두 번 부르면 둘째가 `Already`. 둘이 동시에 부르면 한 번만 적용된다. 300줄을 되돌리는 동안의 저장이 기다렸다가 된다. 두 글 표시가 많은 묶음은 느리다고 알려져 있다(300개 2.5초, 600개 13초). 이 길에서도 그런지 한 번 재어 보고하고, 쓰기가 기다리는 5초를 넘기면 고치기 전에 진행자에게 알린다. `RestoreSeen`의 버전 다름.
- 명령: `go test ./internal/memory -run 'RevertChanges|RestoreSeen|RevertSession|RestoreVersion'`.
- 기준: AC-15부터 21까지, 27, 29의 저장소 쪽.

### T12 두 글 고르기

- 역할: `worker-deep`. 파일: `internal/memory/{split_choose,store}.go`, 그 시험.
- 하는 일: 구조 5.
- 시험: 그대로 두기와 바꾸기를 되돌리면 표시가 다시 열린다. 등급의 모든 짝. 밀린 글이 둘인 기억은 하나씩 닫힌다. 이미 닫힌 표시, 버전 다름, 완전히 지운 기억. 내가 한 말인 밀린 글을 고르면 「내가 한 말」이 남고, AI의 글을 골라도 앞의 출처가 사라지지 않는다. 핵심인 기억에서도 같다.
- 명령: `go test ./internal/memory -run 'ChooseSplit|Split'`.
- 기준: AC-29, 33, 34, 35의 저장소 쪽.

### T13 화면에서 바꾸기

- 역할: `worker`. 노력: `high`. 파일: `web_undo.go`, `web_changes.go`, `web_memories.go`, `routes.go`, `web/{changes,memory,memories}.html`, `memory.css`, `access_test.go`, `web_memory.json`, `real.mjs`, `real-flow.mjs`.
- 하는 일: 단추와 폼, 거절할 때의 까닭과 되살리는 길, 누른 뒤의 알림과 다시 적용, 용량과 디스크의 안내, 두 글 고르기. 함께 움직이는 변경이 있는 줄은 「함께 되돌리는 변경 2개」처럼 개수를 적는다. 지나친 것(`Passed`)은 알림에 적고 단추의 개수에서 뺀다.
- 저장소의 쓰기는 `RevertChanges`, `RestoreSeen`, `ChooseSplit`만 부른다. 이름 시험으로 묶는다.
- 기억 화면의 「마지막 변경 되돌리기」는 이 기억에 닿은 첫 변경을 새것부터 보며 고른다. 이 기억이 다른 기억을 대신한 줄도 든다(그 줄의 `Targets`에 없을 수 있다).
  1. 배우는 정리, 옮겨 온 줄, 되돌릴 수 없는 줄이면 멈추고 단추를 두지 않는다. 다만 3에 드는 것이 분명하면 건너뛴다.
  2. 이 기억을 만들었거나, 새 버전을 만들었거나, 이 기억이 다른 기억을 대신했거나, 어느 기억에도 새 버전을 만들지 않았으면(연결, 출처, 표시) 그것이다.
  3. 다른 기억을 쓰면서 이 기억은 연결의 끝으로만 들었으면 건너뛴다. 건너뛰는 것은 이것뿐이다.
  4. 나머지는 멈추고 단추를 두지 않는다. 이력의 「되살리기」가 남는다.
- 까닭: 내 변경인 것을 골라내는 규칙은 조건이 조금만 틀려도 말없이 그 앞의 변경(흔히 저장)을 되돌려 기억을 치운다. 모르면 멈추면 단추가 없을 뿐이다.
- 시험: 함께 움직이는 줄 하나를 누르면 모두 움직이고, 되돌릴 수 없는 덩어리에는 단추가 없다. 설계 「되돌리지 않는 때」의 표마다 하나. 화면을 연 뒤의 변경, 다른 세션의 다시 적용, 완전 삭제, 바뀐 시간대, 없어진 `through`. 다른 계정의 표시로 보낸 모든 쓰기. 다른 사이트에서 온 요청. 로그인이 끝난 뒤 다시 로그인해도 저절로 실행되지 않는다. 배우는 정리의 줄에는 단추가 없고 요청을 직접 보내도 거절된다. 그 사이 완전히 지운 기억.
- 명령: `go test ./internal/server -run 'Undo|Redo|Restore|Choose'`, `node real-flow.mjs`.
- 기준: AC-4, 6, 15부터 24까지, 27부터 30까지, 33, 34, 35, 39, 51.

### T14 그래프의 자료

- 역할: `worker`. 파일: `internal/memview/graph.go`, `internal/server/web_graph.go`, `web/{graph,app}.html`, `routes.go`, `access_test.go`, `web_memory.json`.
- 하는 일: 구조 9.
- 시험: 선의 수가 두 끝이 모두 있는 연결과 대체의 수와 같다. 치운 기억, 완전히 지운 기억, 두 걸음 앞의 옛 기억이 없다. 본문이 답에 없다. 본문에만 있는 말로 찾은 id. `around`. 빈 계정과 못 여는 기억 DB. 남의 기억 id로 부른 `around`.
- 명령: `go test ./internal/memview -run Graph`, `go test ./internal/server -run Graph`.
- 기준: AC-4, 10, 14, 43, 44의 자료.

### T15 그래프 화면

- 역할: `designer`. 파일: `web/graph.js`, `graph.html`, `memory.html`(작은 그래프), `memory.css`, `routes.go`, `access_test.go`, `web_memory.json`, `real.mjs`, `real-flow.mjs`.
- 하는 일: 승인된 시안의 그래프를 옮긴다. 색은 자료의 값과 CSS 변수에서 읽고 `style` 속성을 쓰지 않는다. 24ms, 40초, 움직임 줄이기의 규칙을 지킨다.
- 시험: 누르기, 찾기, 카드, 「기억 열기」, 사이드바와 같은 색, 캔버스를 못 쓸 때의 링크, 기억이 없을 때, 보안 설정 위반 기록 0건. 411 폭에서 찾기, 기억, 그래프로 갔다가 차례로 뒤로 가면 앞 화면과 찾은 말이 그대로다.
- 명령: `node real-flow.mjs`, `node real.mjs`.
- 기준: AC-10, 11, 38, 44, 45, 49, 51.

### T16 문서와 버전

- 역할: `writer`. 파일: `docs/server.md`, `README.md`(화면 이야기가 있는 곳만), 버전 파일 셋.
- 하는 일: 화면 다섯, 첫 화면의 바뀜, 웹에서 되는 일과 안 되는 일, `PUT /v1/products`로 보내는 이름, 계정 DB 4와 돌아가는 법. 버전은 그때 `main`의 다음 부 버전이다.
- 진행자가 함께 고친다: 기획 문서의 「구현 전」 표시, 2026-12-30 로그인 화면의 모양 결정, 설계 문서의 상태.
- 시험: `go run ./cmd/orbit-mem plugin build --repo .` 뒤 `go test ./internal/memplugin`, `scripts/release.sh --check-versions`.

### T17 마지막 확인

- 하는 이: 진행자. 일꾼에게 맡기지 않는다. 임시 데이터 폴더, 임시 서버, 지어낸 기억만 쓴다.
- 컴퓨터 둘을 임시 홈으로 흉내 내 저장, 다르게 고치기, 웹에서 되돌리기와 고르기, 주고받기를 하고 사본이 서버와 같은지 본다(AC-25, 32, 33, 46, 47).
- 스크립트를 끈 브라우저로 모든 길을 지난다(AC-39).
- 기억 5,000개와 변경 5,000줄로 화면과 찾기의 시간을 한 번 잰다(AC-42). 그래프는 CPU를 4배 느리게 한 폴드 크기로 본다(AC-45).
- 버전 3의 계정 DB 사본으로 새 서버를 켠다(AC-54).
- 마지막 수정 뒤 `make test-light`와 바뀐 패키지의 `make test-affected`, 릴리스 전 `make release-check`.

## 기준과 작업

| 기준 | 작업 |
| --- | --- |
| 1 | T6, T9 |
| 2 | T6, T10 |
| 3 | T6 |
| 4 | T6, T8, T9, T13, T14 |
| 5, 7, 8, 9 | T3, T5, T9 |
| 6 | T5, T9, T13 |
| 10 | T8, T9, T14, T15 |
| 11 | T8, T9, T15 |
| 12 | T8 |
| 13 | T5, T9 |
| 14 | T8, T9, T14 |
| 15, 16, 19 | T3, T11, T13 |
| 17, 18, 20, 21 | T11, T13 |
| 22, 24 | T13 |
| 23 | T6, T13 |
| 25 | T2, T17 |
| 26 | T2 |
| 27 | T11, T13 |
| 28, 30 | T13 |
| 29 | T11, T12, T13 |
| 31, 37, 41, 53, 56 | T8 |
| 32 | T9, T17 |
| 33, 34, 35 | T12, T13 |
| 36 | T6, T8 |
| 38 | T10, T15 |
| 39 | T8, T9, T10, T13, T17 |
| 40 | T8, T10 |
| 42 | T17 |
| 43 | T14 |
| 44 | T14, T15 |
| 45 | T15, T17 |
| 46 | T4, T7, T8, T17 |
| 47 | T4, T7, T17 |
| 48 | T4, T7 |
| 49 | T5, T15 |
| 50 | T6 |
| 51 | T1, T8, T9, T13, T15 |
| 52, 55 | T1 |
| 54 | T4, T17 |
