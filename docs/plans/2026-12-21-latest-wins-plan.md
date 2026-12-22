# orbit-mem 2판 — 최신이 이기는 기억: 작업 계획

명세: Atlas 「명세 · orbit-mem 2판 — 최신이 이기는 기억: 승인 관문 걷어내기·되돌리기·저장소 선택」 6판(승인 2026-12-21) — https://atlas.onidot.dev/w/0s471qc3pfgg2/pages/0skk5xtm7g5zp
상태: 승인(2026-12-21, 질문 카드 「승인, 구현 시작」). 3판에 승인 때 결정(P-16 명세대로, T10 실사용 지표)을 반영했다. 저장 위치: 이 저장소 `docs/plans/2026-12-21-latest-wins-plan.md`, 작업 브랜치 `feat/v2-latest-wins`.
기준 코드: main `d01149d`(0.22.0). 경로는 저장소 기준이다.

## 목표

AI가 묻지 않고 기억을 쓰고 고치며 최신 말이 바로 이기고, 모든 변경을 한 번에 되돌릴 수 있는 orbit-mem을 만든다. 저장소는 SQLite·Postgres 중 설정으로 고른다.

## 한눈에

```mermaid
flowchart LR
  T0[T0 기준 측정·전제 확인] --> T2a[T2a 관문 걷어내기]
  T2a --> T1[T1 상태 셋·스키마 8·원장 꼴]
  T1 --> T2b[T2b 새 쓰기 규칙]
  T2b --> T4[T4 상시 핵심 pin·unpin]
  T4 --> T3[T3 되돌리기·모든 경로 원장]
  T3 --> B{{묶음 B}}
  B --> T6[T6 도구·계약 v2·플러그인·CLI]
  B --> T7[T7 정리 에이전트]
  T6 --> C{{묶음 C}}
  T7 --> C
  C --> T5[T5 바뀐 것·주입·회상 순위·갈무리 줄]
  C --> T8[T8 다른 기억 공존·읽기 다리]
  T5 --> T9[T9 설정 정리·줄 수·문서·교차 기준]
  T8 --> T9
  T9 --> T10[T10 실사용 지표 수집]
  T10 --> R1((단계 ① 끝))
  R1 --> S[단계 ② S1~S5: 저장소 포트·Postgres]
```

- 단계 ①(T0~T10): SQLite 그대로. 끝나면 릴리스할 수 있다.
- 단계 ②(S1~S5): 단계 ① 코드 모양에 기대므로 결정 수준으로 적고, 단계 ① 끝에 세부를 다시 써서 보여 드린다.

## 계획에서 정한 설계 결정

| # | 결정 | 까닭 |
| --- | --- | --- |
| P-1 | 원장 꼴은 지금의 `LedgerBefore`(`internal/memory/ledger.go:41-53`: 바꾸기 전 기억 전체·만든 기억·연결·활동·파일·지운 기억)를 늘려 쓴다. 더하는 것: 출처 id 목록, 바꾼 뒤 판, `actor`·`channel`·`session`·`host`·`connection`(이번 판은 `local`) 칸과 `notes`(JSON 칸, 예: `pin_dropped`). 이전 전 원장 줄과 새 줄을 같은 경로로 되돌린다. 파일 대상 줄은 「되돌릴 수 없음」으로 분명히 거절한다 | 판 번호만으로는 판 스냅숏에 연결·출처가 없어(`store.go:969`) 묶음 되돌리기(AC-12)가 깨진다 |
| P-2 | 원장 표는 스키마 8 이전에서 다시 만들어 `proposal_id`를 비울 수 있게 하고, 새 칸은 `NOT NULL DEFAULT ''`. 다시 만들기 전후 줄 수가 다르면 이전 전체를 되돌린다. `schema` 상수도 같이 고친다. 새 코드는 `proposals`에 쓰지 않고 표는 읽기 전용 이력으로 남는다 | SQLite는 NOT NULL을 ALTER로 못 푼다. 옛 프로세스의 열 지정 넣기가 깨지지 않게 |
| P-3 | 옛 상태값은 「스냅숏 JSON → 기억」으로 푸는 함수 하나(`decodeSnapshot`) 안의 `legacyState(old, hasSuccessor)`에서만 바꾼다. 판 이력(`store.go:1512`)·원장 before(`ledger.go:122`, `audit.go:689`)·asof·transfer가 모두 이 함수를 쓴다. 찾기 걸러내기용 옛 `states` 값은 별도 함수 `legacyStateFilter`(stale → {superseded, removed}) | 한 곳이라도 빠지면 옛 상태가 다시 써진다 |
| P-4 | 스키마 8에 `memories` 넣기·고치기 트리거를 두어 새 상태 셋이 아닌 값은 `RAISE(ABORT)`로 막는다. 릴리스 노트와 이전 출력에 「열린 세션을 다시 시작」을 적는다 | 이전 뒤에도 떠 있는 0.22 MCP 서버(`mcpserver/server.go:163`)가 옛 상태로 써서 기억이 보이지 않게 되는 것을 분명한 오류로 바꾼다 |
| P-5 | 「같은 주제 현재값은 하나」를 DB가 지킨다: 칸 `topic_seat`(현재값·휘발 아님·믿을 수 있는 출처인 기억만 `scope|종류 무리|topic`, 나머지는 빈 값)와 빈 값이 아닐 때의 부분 유일 색인. 이전 트랜잭션 끝에 색인을 만들어 겹침이 남으면 이전이 실패한다. 「종류 무리」 함수는 T1에 둔다 | AC-38의 강한 확인, 단계 ② 동시 대체(AC-45 가)도 같은 색인으로 |
| P-6 | 지우는 표는 넷(`confirm_waits`·`utterances`·`utterance_shingles`·`supersede_reverts`)뿐이고, 표 정의(`schema6.go:19-25`, `schema7.go:33`)·`addColumns`의 utterances 칸(`store.go:131-132`)·`utterances_full` 색인(`store.go:158`)에서 함께 뺀다. `transcript_cursors`는 남겨 세션→대화 기록 경로로만 쓰고(위치·발언 칸은 더 쓰지 않음) 기기 id 칸을 더한다. `judgments`·걷어낸 회고 표·어긋남 표시 표는 남긴다 | 명세가 정한 것만 지운다. 정리 재료(`transcript/digest.go:60-70`)가 경로 표에 기댄다 |
| P-7 | 이전 변환은 잠금 안에서 읽은 `v < 8`일 때만 돈다(`backfill6Tx` 선례). 상태값만 바꾸는 대응은 판을 올리지 않고 판 이력도 쓰지 않는다 | 판을 올리면 이전 전 원장 줄이 모두 「뒤에 다시 바뀜」이 되어 되돌릴 수 없다 |
| P-8 | 쓰기 정책은 표 하나 `writePolicy(channel, op, trust)`. channel = 대화·정리 보고·하루 정리·사람 CLI. 원장에는 channel과 actor를 남긴다. 「보고 한 번에 5개」 상한은 보고 실행이 센다 | 명세 10절 표의 줄은 actor만으로 갈리지 않는다(정리 에이전트와 하루 정리는 둘 다 automation). 다음 판의 연결별 쓰기도 channel 줄로 들어온다 |
| P-9 | 정리 보고 한 번 = 변경 하나: 트랜잭션 하나에 항목마다 SAVEPOINT, 거절된 항목만 되돌리고 나머지는 한 원장 줄 | AC-12·29 |
| P-10 | 새 코드의 판단(쓰기 정책, 되돌리기 가능 판정, 바뀐 것 고르기)은 `*sql.Tx`를 모르는 순수 함수로, SQL은 몇 개의 저장 함수에 모은다. 새 쓰기는 `inTx(func(tx) error)` 하나로 감싸고 트랜잭션 안에 DB 밖 부작용을 두지 않는다. 새 패키지는 `Store.DB()`를 직접 쓰지 않는다 | 단계 ②(포트·Postgres 직렬화 재시도)가 옮기는 양을 줄인다 |
| P-11 | 단계 ① 안에서 스키마를 더 바꾸는 일(T5 본 표시, T8 읽기 다리 색인)은 릴리스 전까지 판 8 안에서 더하기만 한다(`schema7.go:21-25` 선례) | 판 번호를 함부로 올리지 않는다 |
| P-12 | 「기억 뜻에 닿는 설정」(`nudgeInterval` 등)은 저장소 메타에 둔다(명세 8절) | 단계 ②에서 다시 옮기지 않게 |
| P-13 | 영구 삭제 거절의 「에이전트 셸」 판정은 `CLAUDECODE=1`·`AI_AGENT`(Claude Code 셸에서 확인)·`CODEX_THREAD_ID`(Codex 소스로 확인, T0) 중 하나가 있을 때 | F-1 전제(명세 22절) |
| P-14 | AC-44(비테스트 Go 줄 수 감소)는 단계 ① 끝에 잰다. 단계 ②는 재서 보고만 한다 | 단계 ②는 포트·Postgres 어댑터가 새로 들어온다. 명세가 시점을 정하지 않아 이렇게 읽었다(승인 때 뒤집을 수 있음) |
| P-15 | 플러그인 파일의 정본은 `internal/memplugin/source/`와 `internal/memplugin/memplugin.go`(훅 목록 `hookEvents`, `:110`)이고 `plugin/`은 생성물이다. 계획의 플러그인 변경은 모두 정본을 고치고 생성 명령으로 `plugin/`을 다시 만든다 | 시험이 생성물과 정본을 대조한다(`memplugin/repo_test.go:12`) |
| P-16 | 이전 때 겹친 현재값 조정은 예외 없이 명세 13절대로 가장 최근 쪽을 현재값으로 둔다. 종류 무리가 다른 열린 어긋남 쌍도 같다(사용자 결정 2026-12-21 「명세 13절대로 최신 쪽」, 사용자 말 결정이 더 최근의 AI 추론 사실에 대체되는 경우도 같고, 원장 줄로 되돌릴 수 있음). 사용자가 전에 되돌렸던 쌍의 수는 T0이 재서 이전 보고에 따로 적는다 | 사용자 결정(2026-12-21 질문 카드 「명세대로 최신 쪽」). 바뀐 것은 알림과 되돌리기로 받친다 |

## 파일

| 파일(정본) | 맡는 것 | 작업 |
| --- | --- | --- |
| `internal/memory/confirm.go`·`utterance.go`·`explicit.go`·`replace.go`·`judgment.go`(지움, 쓰이는 함수는 `keys.go`로), `rules.go`(증거 확정·`guardTx`), `store.go`의 후보 분기, 그 호출처 `internal/host/ops.go`·`internal/inject/conflict.go`·`notice.go`·`internal/mcpserver/confirm.go`·`heard.go`(지움)·`server.go`의 확인 인자·`internal/transcript/read.go`·`session.go`·`internal/metrics/metrics.go`, 해당 시험 | 관문 걷어내기(옛 상태 이름 유지) | T2a |
| `internal/memory/model.go`·`store.go`·상태 상수를 쓰는 파일(`internal/bench` 포함), 새로 `schema8.go`, `open.go`·`backup.go`·`transfer.go`·`asof.go`·`ledger.go`(꼴)·`audit.go`(풀기), `transcript_cursor.go`(경로만) | 상태 셋·이전·원장 꼴·`recordChangeTx` 저장 부분·트리거·`topic_seat` | T1 |
| `internal/memory/rules.go`(정책 표)·`supersede.go`·`savecheck.go`·`screen.go`·`trust.go`·`forget.go`·`store.go`의 저장 경로 | 새 쓰기 규칙 | T2b |
| `internal/memory/core.go`, `supersede.go`의 pin 잇기 | 상시 핵심 | T4 |
| 새로 `internal/memory/revert.go`, 고침 `ledger.go`·`auto.go`·`proposal.go`·`audit.go`·`tidy.go`·`lifecycle.go`(휘발 만료→치움)·`productrename.go`·`placemove.go`·`learn_report.go`(SAVEPOINT 묶음)·`store.go`·`supersede.go`·`core.go`의 원장 호출 | 되돌리기 규칙과 모든 경로의 원장 한 줄 | T3 |
| `internal/mcpserver/server.go` 등(learn_tools 제외), 새로 `contract/host/v2/`, `internal/host/contract.go`·`ops.go`의 호출 경로, `internal/hook/claudecode/`·`internal/hook/hook.go`(옛 stop 받기), `internal/memplugin/memplugin.go`·`source/skills/memory/SKILL.md`·`source/skills/proposals/`(지움), 서버 안내, `cmd/orbit-mem/memory_cmds.go`·`thin_cmds.go`·`core_cmd.go`·`audit_cmd.go`·`host_contract_test.go`, i18n `cli.json` | 도구·계약 v2·v1 받기·플러그인 정본·CLI·역할 분담 지침 | T6 |
| `internal/memory/learn*.go`(SAVEPOINT 부분 빼고 보고 항목), `internal/mcpserver/learn_tools.go`, `internal/memplugin/source/agents/cleanup.md`, `internal/transcript/digest.go` | 정리 에이전트 | T7 |
| `internal/inject/*.go`(`rank.go`·`inject.go` 포함), `internal/host/ops.go`의 알림 부분 | 바뀐 것·주입·회상 순위·`on_demand`·갈무리 줄 | T5 |
| `cmd/orbit-mem/hostmem*.go`·`ops_cmds.go`·`host_cmd.go`·`tidy_cmd.go`의 다시 훑기 자리, 새로 `internal/hostbridge/`, `internal/mcpserver`의 찾기 연결 한 곳, i18n `cli.json` | 다른 기억 공존·읽기 다리 | T8 |
| `internal/config/config.go`·`cmd/orbit-mem/settingsedit.go`·`memory_cmds.go`의 `config set`(:603)·`automode_migrate.go`(지움)·`README.md`, i18n `cli.json` | 설정 정리·문서·줄 수·교차 기준 | T9 |

## 순서와 병렬 묶음

- T0 → T2a → T1 → T2b → T4 → T3: 모두 `internal/memory`의 같은 파일을 겹쳐 만지므로 차례로 한다.
- 묶음 B = {T6, T7}: 서로 다른 파일(T6은 `mcpserver`의 learn_tools 밖·`host` 계약·`hook`·`memplugin`·CLI, T7은 `learn*`·`learn_tools.go`·`source/agents/cleanup.md`·`digest.go`).
- 묶음 C = {T5, T8}: T5는 `inject`·`host/ops.go` 알림, T8은 `hostmem*`·`hostbridge`·찾기 연결 한 곳·하루 정리 자리.
- `cli.json`은 T6·T8·T9가 쓰지만 묶음이 달라 동시에 만지지 않는다.
- T9 → T10 → 단계 ① 끝.

## 모든 작업의 끝 조건에 들어가는 것

- `go vet ./...`(시험 파일까지 컴파일).
- 그 작업이 바꾼 패키지와 그것을 쓰는 패키지의 `go test … -count=1`. T2a·T1은 상태와 지운 API가 거의 모든 패키지에 닿으므로 `go test ./... -count=1`(지금 약 62초)을 돈다. 개인 시험 규칙의 「공유 코드가 바뀌었을 때 앞당겨 돈다」에 해당한다.
- 플러그인 정본을 고친 작업은 생성 명령으로 `plugin/`을 다시 만들고 `go test ./internal/memplugin/... -count=1`을 돈다.

## 작업

### T0 기준 측정·전제 확인
- 역할: orbit-code:qa · 검토: 없음(증거 수집)
- 파일: 없음(결과는 이 계획 「기준값」 절에 진행자가 옮긴다)
- 끝 조건: 아래 값이 명령 출력과 함께 기록됐다.
- 할 일(모두 임시 폴더의 DB 사본에서, 0.22 실행 파일로):
  1. `bench recall` 공개 묶음의 적중률·틀린 회상 수(AC-43 기준).
  2. 상태별 수, 같은 범위·종류 무리·주제 `current` 겹침 묶음 수와 열린 어긋남 쌍 수, 그중 사용자가 자동 대체를 되돌렸거나 보류한 쌍의 수(P-16), pin 목록, `orbit-mem inject session-start` 글자 수.
  3. 원장 줄 수, 파일 대상 원장 줄 수, `supersede_reverts` 줄 수.
  4. Codex 셸에서 에이전트임을 아는 환경변수(Codex 문서·소스).
- 덮는 기준: AC-38·40·43의 기준값, F-1 전제, P-16의 수

### T2a 관문 걷어내기(옛 상태 이름 유지)
- 역할: orbit-code:worker-deep · 검토: orbit-code:reviewer
- 파일: 위 파일 표의 T2a 줄
- 끝 조건: 공통 끝 조건(`go test ./...` 포함) 통과, 지운 파일을 참조하는 코드·시험이 없다.
- 결정: `guardTx`·대화 확인·확인 대기·발언 대조·명시 지시·증거 확정·후보 기한·효과 판정 기록을 걷어낸다. 새 저장은 늘 `confirmed`(이 작업 동안의 임시 값, T1이 `current`로 바꿈). 쓰이는 공통 함수(`claimKey`·`titleKey`·`claimHash`·`changeHash`·`mixHash`·`live`, 정리 보고가 쓰는 `utteranceSaltTx`(`learn_report.go:435`))는 `keys.go`로 먼저 옮긴다. 이 기능을 시험하던 시험은 지우고, 남는 동작은 새 기대값으로 고친다. MCP 도구 스키마의 확인 인자는 이 작업에서 받기만 하고 무시한다(스키마 정리는 T6).
- 덮는 기준: AC-1(사용자 말 없이 고침, 변경 id 부분은 T3), AC-41(사용자 말 대조 관련 코드 제거의 바탕)

### T1 상태 셋·스키마 8·원장 꼴
- 역할: orbit-code:worker-deep · 검토: orbit-code:reviewer
- 파일: 위 파일 표의 T1 줄
- 끝 조건: 공통 끝 조건(`go test ./...` 포함) 통과, 고정 시험 DB가 7→8로 옮겨지고 아래 시험이 통과한다.
- 결정:
  - 상태 `StateCurrent="current"`·`StateSuperseded="superseded"`·`StateRemoved="removed"`, P-3 함수.
  - 대응표(명세 13절): confirmed→current, candidate→current(「AI 추론」 표시), stale+후계→superseded, stale+후계 없음→removed, hidden→removed. 판은 올리지 않는다(P-7).
  - 겹친 현재값: 가장 최근 쪽 `current`, 나머지 `superseded`(P-16, 예외 없음). 조정마다 원장 한 줄(channel 하루 정리, actor automation).
  - 원장 표 재생성(P-1·P-2), `recordChangeTx(tx, Change) (changeID, error)`의 저장 부분, 트리거(P-4), `topic_seat`와 부분 유일 색인(P-5), 종류 무리 함수, 표 정리(P-6), `v < 8` 조건(P-7).
  - 0.22 export jsonl·스키마 7 백업 복구는 같은 대응표로 받는다. 들여오기는 같은 주제 현재값을 둘로 만들지 않게 「최신이 이김 + 원장 줄」을 적용한다.
- 시험: 이전 시험(고정 DB 7→8, 이전 전 원장 줄 되돌릴 자료 보존, 트리거가 옛 상태 쓰기를 막음, `v<8` 두 프로세스가 동시에 열어도 변환 한 번, 원장 줄 수 보존, 유일 색인이 겹침을 막음, export·backup restore), 공통 끝 조건. 실제 DB 사본 이전은 보고용 실행(사본만).
- 덮는 기준: AC-38, AC-40, AC-41(표), AC-39 중 「스키마 7 사본 backup restore」「0.22 export 들여오기」(「이전 전 판으로 restore」는 T3)

### T2b 새 쓰기 규칙
- 역할: orbit-code:worker-deep · 검토: orbit-code:reviewer
- 파일: 위 파일 표의 T2b 줄
- 끝 조건: 공통 끝 조건과 아래 시험 통과.
- 결정: `writePolicy(channel, op, trust)`(P-8). 대체는 같은 범위 + 종류 무리 + 같은 주제(`topic_seat`). 휘발은 대체하지 않고 얹힌다. 서버가 만든 주제로는 대체하지 않고 `near`(0.69)로만 알림. 믿을 수 없는 출처는 대체·pin 불가, 주제 자리 차지 안 함. 정규화 본문이 같으면 판을 안 올림, 다르면 같은 제목이라도 새 판. 규칙의 적용 대상이 비면 폴더 기준 범위로 저장하고 알림. 입구 검사에 Hermes 위협 패턴·보이지 않는 유니코드(모든 쓰기 경로 공통 함수). 사용자 말 휘발의 만료 예외 제거. 오늘 실패한 두 사례를 고정 시험 자료로(사람 말은 같은 꼴의 시험 문장).
- 시험: 공통 끝 조건, `go test ./internal/memory/... -count=1 -run 'Save|Update|Supersede|Screen|Trust|Policy|Volatile|Replay'`
- T2b 검토에서 정함: 응답 `near`는 하한 0.22·상위 3개인 기존 동작을 그대로 둔다(명세 6절 「near 줄과 비슷함 점수는 남김」). 명세 10절의 0.69는 「비슷한 현재 기억이 있으면 near에 반드시 보인다」의 문턱으로 읽는다. 대화 AI 영구 삭제의 사용자 말 예외(`forget.go:194`)는 T6에서 MCP `memory_forget`을 걷어낼 때 닫는다(정책 표와 맞춤).
- T2a 검토에서 넘어온 것: (N-2) 같은 주제의 AI 저장 뒤 pin된 사용자 규칙이 상시 핵심에서 사라지지 않는다(새 쪽이 대체하며 pin을 잇는다) 시험. (N-5) `confirmsReview`(`store.go:1147`)가 모든 수정·다시 저장을 확인으로 센다.
- 덮는 기준: AC-2~8, AC-9 중 저장소 수준 재생(도구 호출 재생은 T9)

### T4 상시 핵심 pin·unpin
- 실행 중 바뀜(2026-12-21): AI pin·unpin(T2a), 「확정만」→current(T1), 믿을 수 없는 출처 pin 거절·대체 때 pin 잇기·`Unpinned` 알림(T2b)이 앞 작업에서 끝났다. 남은 `pinIfFits`와 AC-20·21·24 시험 확인은 T3에 합쳐 한 번에 한다.
- 역할: orbit-code:worker · 검토: orbit-code:reviewer
- 파일: 위 파일 표의 T4 줄
- 끝 조건: 공통 끝 조건과 `go test ./internal/memory/... -count=1 -run 'Core|Pin'` 통과.
- 결정: AI가 사용자 말 없이 pin·unpin, 「확정만」은 `current`, 한도 user 3,000·제품 2,000자(주입 꼴) 넘으면 지금처럼 거절과 목록, 믿을 수 없는 출처 pin 거절. 대체된 새 기억은 pin을 잇고 한도를 넘으면 pin 없이 두며, 그 사실을 결과 값(`PinInherit{Dropped bool, Reason string}`)으로 돌려준다. 원장 줄의 `notes`에 `pin_dropped`로 남기는 일은 대체 경로에 원장을 붙이는 T3가 한다(T5가 읽음). 복원에서 쓸 `pinIfFits(tx, id) (pinned bool, reason string)`.
- 덮는 기준: AC-20, AC-21, AC-24

### T3 되돌리기·모든 경로 원장
- 역할: orbit-code:worker-deep · 검토: orbit-code:reviewer
- 파일: 위 파일 표의 T3 줄
- 끝 조건: 공통 끝 조건과 `go test ./internal/memory/... -count=1 -run 'Revert|Restore|Ledger|Rename|Place|Learn|Tidy'` 통과.
- 결정:
  - 모든 기억 변경 경로가 `inTx` 안에서 `recordChangeTx`를 부른다: save·update·pin·revert·restore·정리 보고(P-9)·하루 정리 옮기기·휘발 만료·`product rename`(전체가 한 변경).
  - `Revert(changeID, who)`: P-1 꼴의 before로 되돌린다(연결·출처 포함). 대상이 뒤에 다시 바뀌었으면 거절하고 지금 판·대상 판·뒤 변경 id. 이전 전 원장 줄도 같은 경로. 파일 대상 줄은 거절. 되돌리기도 변경.
  - `RevertSession(sessionID, who)`: 최신부터 거꾸로, 하나라도 못 하면 아무것도 안 함.
  - `Restore(id, version, who)`: 늘 새 판으로, pin은 `pinIfFits`.
  - T2b에서 넘어온 것: 제안 적용 경로(`proposal.go:463,536,552,614`)가 `Who`를 넘기지 않아 사람 통로(cli)로 읽힌다. 원장에 channel을 남기는 김에 automation·learn_report 통로를 넘긴다.
  - T1 검토에서 넘어온 것(F4): `writeTx` 경로(Update·되돌림·`sightTx`)의 `settleSeatTx`가 낸 자리 빼앗김(`displaced`)을 버리지 말고 원장 줄과 pin 잇기(`PinInherit`)로 남긴다.
  - `JudgeLedger`(`ledger.go:653`)·`RevertHarmfulAuto`(`auto.go:348`)·「사람만 되돌림」 제한을 지운다. 판단은 순수 함수로(P-10).
  - 응답에 넣을 변경 id를 저장 결과 구조체에 싣는다(T6이 MCP 응답에 옮김).
  - 대체 경로의 원장 줄에 T4의 `PinInherit.Dropped`를 `notes.pin_dropped`로 남긴다.
- 덮는 기준: AC-10, AC-11, AC-14~17, AC-39 중 「이전 전 판으로 restore」, AC-1·12·13의 저장소 부분(도구·정리 보고 연결 확인은 T9)

- T3 검토에서 정함(2026-12-22, 진행자): (1) P-1의 「파일 대상 줄 거절」을 거두고 0.22처럼 해시를 확인한 뒤 파일을 되돌린다. 명세 7절 「어떤 변경이든 되돌릴 수 없게 된다」가 실패 조건이고 기존 동작을 줄이지 않기 위해서다. (2) 되돌리기·복원도 입구 검사를 거치고, 걸리면 그 판은 되살리지 않고 이유를 알린다(명세 10절 「입구 검사는 모든 쓰기 경로 공통」이 「restore는 늘 된다」보다 앞선다고 읽음). (3) 만료로 치운 휘발 기억을 되돌리거나 복원하면 만료일을 지금+ttl로 새로 잡는다. (4) 정리 보고·범위 옮기기는 사람·대화 AI가 되돌린 같은 변경을 다시 하지 않는다(옛 notAgain 유지, 명세 6절이 걷어낸 대화 저장의 재대체 막기와는 다른 길). (5) `memory_save`의 links를 저장과 한 변경으로 묶는 일은 T6에서 한다.

### T6 도구·계약 v2·플러그인·CLI
- 역할: orbit-code:worker · 검토: orbit-code:reviewer
- 파일: 위 파일 표의 T6 줄
- 끝 조건: 공통 끝 조건, `go test ./internal/mcpserver/... ./internal/host/... ./internal/hook/... ./internal/memplugin/... ./contract/... ./cmd/orbit-mem/... -count=1` 통과(계약 짝 시험 `TestHostContractPairs`·`./contract/...` 포함).
- 결정:
  - MCP 도구는 명세 15절 표대로. `memory_revert(change|session)` 더함, `memory_forget`·`proposals`·`proposal_decide` 뺌, 응답에 변경 id.
  - 계약 v2 `contract/host/v2/`(확인 필드·`trail` 없음, `memory_revert` 있음). v1은 한 판 동안 받는다: 확인 필드는 무시와 경고 한 줄, `trail`은 대화 기록 경로만 남김, 옛 `restore`는 경고, 옛 `states`는 `legacyStateFilter`. 옛 hooks.json의 `hook stop`은 아무것도 하지 않는 동작으로 받는다(`hook.go:29`).
  - 플러그인 정본(P-15): `memplugin.go`의 `hookEvents`에서 Stop을 빼고, `source/skills/memory/SKILL.md`의 「묻고 yes면」 지침을 쓰기 지침·역할 분담 지침으로 바꾸고, `source/skills/proposals/`를 지운다. 생성 명령으로 `plugin/`을 다시 만든다.
  - CLI: `revert <변경>`, `restore <기억> <판>`, `history [기억|--session <id>]`, `stale`은 `remove` 별칭, `core --pin`은 `--quote` 없이, `forget`은 P-13 조건이면 「사람 터미널에서 실행하세요」로 거절.
  - 서버 안내: 1,200룬, 앞 512룬에 `memory_find`, 쓰기·역할 분담 지침.
  - 릴리스 노트에 Codex `/hooks` 재신뢰와 「열린 세션 다시 시작」(P-4).
- 덮는 기준: AC-37, AC-41(도구 스키마), AC-42, F-1(영구 삭제 도구 없음·셸 거절)

### T7 정리 에이전트
- 역할: orbit-code:worker · 검토: orbit-code:reviewer
- 파일: 위 파일 표의 T7 줄
- 끝 조건: 공통 끝 조건, `go test ./internal/memory/... ./internal/mcpserver/... ./internal/transcript/... ./internal/memplugin/... -count=1 -run 'Learn|Cleanup|Digest|Plugin'` 통과.
- 결정: 도구 다섯 개 그대로. 보고 항목 add·supersede·edit·remove·pin·unpin·merge·topic·link·correction, `judgment` 뺌. 항목마다 입구 검사·pin 한도, 보고 한 번에 상시 핵심 내리기·치움 5개(6번째부터 거절), channel 정리 보고·actor automation, 보고 한 번 = 변경 하나(T3의 SAVEPOINT 묶음 사용). 반복 교정 표시는 남기고 교정 인용은 대화 요지와 맞춰 본다(F-2). 대화 요지는 `transcript_cursors`의 경로로(P-6). 지시문은 명세 12절.
- 덮는 기준: AC-29, AC-30, AC-31, AC-13의 정리 보고 쪽(대체·치움 항목)
- T2b에서 넘어온 것: 정리 보고(`learn_report.go:202,254`)가 `Who.Channel`을 `learn_report`로 넘겨 정책 표의 정리 보고 칸을 타게 한다. 보고의 add·edit 항목도 입구 검사(AC-8)를 거치는지 시험한다.
- T2a 검토에서 넘어온 것: (N-6) `learnCorrection`(`learn_report.go:331`)이 교정 인용을 그 세션 대화 요지와 맞춰 보고, 맞지 않으면 그 항목을 거절한다(F-2).

### T5 바뀐 것·주입·회상 순위·갈무리 줄
- 역할: orbit-code:worker · 검토: orbit-code:reviewer
- 파일: 위 파일 표의 T5 줄
- 끝 조건: 공통 끝 조건, `go test ./internal/inject/... ./internal/host/... -count=1` 통과(주입 길이 시험 포함).
- 결정: 세션 시작 = 상시 핵심 + 「바뀐 것」(지난 사람 세션 시작 뒤 다른 세션·정리 에이전트가 바꾼 사용자 말 출처 기억·상시 핵심 변경과 `pin_dropped`, 「대체·고침·치움 + 제목 40자 + 변경 id」 최대 5줄 + 나머지 건수 + 「되돌리려면 말씀하세요」) + 판 불일치·새 판·「먼저 찾는 곳」 줄. 본 표시는 보는 곳별(판 8 안에서 더함, P-11). 「최근 결정 5개」·넘어간 어긋남·해로운 변경 되돌림·감사 목록 안내 줄 제거. 같은 세션 같은 기억 재주입 금지. 요청 훅 「이 세션 중 바뀐 것」 유지, 「새 기억」 기준은 다른 세션이 저장한 사용자 말 출처 기억. 회상 순위 「확정 먼저」 → 「사용자 말 출처 먼저」(`rank.go:28-46`), `recall=on_demand`는 상시 핵심만(`inject.go:285,361`). 갈무리 줄: 사람 요청 10·20…번째(서브에이전트 제외), 200자 이하, `nudgeInterval`(기본 10, 0이면 끔, 저장소 메타, P-12), 요청 훅 2,500자 안. 세션 시작 6,000자.
- 덮는 기준: AC-18, AC-19, AC-23, AC-25, AC-27, AC-33, AC-28의 「바뀐 것」 표시 부분
- T1 검토에서 넘어온 것(낮음): `matchText`(`recallmatch.go:214`)·`haystack`(`search.go:71`)도 `wordTags`를 써서 「AI 추론」 표시 태그를 점수에서 뺀다.
- T1 검토에서 넘어온 것(F8): 이전 보고(`schema8.report`, 조정 목록·되돌림 계획·열린 세션 재시작)를 첫 「바뀐 것」 덩이가 싣는다. 특히 사용자 말 기억이 대체된 조정은 반드시 보인다.
- T1에서 넘어온 것: (가) 예전 후보 406개가 current가 되어 회상 판정 묶음 적중이 27→24로 떨어졌다(T1이 bench 기준 파일을 새로 만듦). 회상 순위를 「사용자 말 출처 먼저」로 바꾸며 이 하락을 되찾는지 `bench recall`로 확인한다. AC-43 판정은 T9에서 계획의 0.22 기준값과 한다(T1이 다시 만든 기준 파일이 아님). (나) 공개 자료 `ops-dec-queue`의 ageDays를 12→8로 바꿨다(「최근 결정 5개」에 예전 후보가 끼어 전제가 깨짐). 「최근 결정」 줄을 없애면서 이 사례의 전제를 다시 보고, 필요하면 원래 값으로 되돌린다.

- 찾기 기준(2026-12-22): 「93건 받고 기준 고침」은 사용자가 거둬들였다(「이대론 안되겠다. 원인 파악해봐」). 조사 결과: (1) 95→93은 찾기가 나빠진 것이 아니다. 0.22에서 「최근 결정」 줄만 꺼도 94이고, 나머지 1건(st-3)은 도구 직전에 이미 준 기억을 시험이 준 것으로 세지 않아서다. (2) 공개 묶음은 문턱을 고른 자료라 높게 나온다. 구현을 보지 않고 만든 holdout_set은 62→60/99, holdout2_set은 55→53/110이다. (3) 찾기는 낱말 일치만 봐서, 질문과 기억 제목의 두 글자 조각이 10% 미만으로 겹치면 자동 주입이 7/51이다. 놓친 96건 중 76건은 직접 찾기 상위 8개 안에 있었다. AC-43 판정과 고칠 방향은 사용자 결정 뒤 적는다. T5가 바꾼 공개 묶음 자료(ops-dec-* 상시 핵심화)는 원래대로 되돌린다.

### T8 다른 기억 공존·읽기 다리
- 역할: orbit-code:worker · 검토: orbit-code:reviewer
- 파일: 위 파일 표의 T8 줄
- 끝 조건: 공통 끝 조건, `go test ./internal/hostbridge/... ./cmd/orbit-mem/... ./internal/mcpserver/... -count=1 -run 'HostMem|Bridge|Doctor|Install|Find'` 통과.
- 결정: 「끌지 묻기」 제거(auto memory·Codex memories·기억 플러그인 모두, 세션 시작 줄은 `memory_cmds.go:208`에서 부르는 곳까지), doctor는 정보만, `install --json`의 `askUser`는 빈 목록. 읽기 다리: `CLAUDE_CONFIG_DIR`(없으면 `~/.claude`)의 `projects/*/memory/*.md` 중 30일 안 파일을 별도 색인 표(판 8 안에서 더함, P-11), 입구 검사 통과분만, id `h-<경로 해시>`, `memory_get`이 본문을 줌, 범위는 알려진 제품·저장소 경로를 같은 규칙으로 인코딩해 맞춤(못 맞추면 `scope=all`만), 다시 훑기는 하루 정리 옆(`host_cmd.go:47`·`tidy_cmd.go:116`), memory 패키지 API를 거침(P-10). 주입에 넣지 않고 그 파일을 쓰지 않는다.
- 덮는 기준: AC-35, AC-36

### T9 설정 정리·줄 수·문서·교차 기준
- 역할: orbit-code:worker · 검토: orbit-code:reviewer
- 파일: 위 파일 표의 T9 줄과 교차 시험 파일
- 끝 조건: 공통 끝 조건, 아래 확인과 줄 수 보고.
- 결정:
  - 걷어낸 키(`autoMode`·`confirm*`·`candidateExpiryDays`·`recentDecisions`·`saveSimilarMin` 등)가 든 `config.json`을 읽어도 오류 없음, `config set <걷어낸 키>`는 「없어진 설정」 오류(`memory_cmds.go:603`).
  - README를 2판 동작으로(353행 낡은 문장 포함).
  - 릴리스 노트에 출력 키 삭제를 적는다: `tidy --json`의 `confirmed`·`expired`, `stats --json`의 `writes`(T2a 검토 N-4).
  - 비테스트 Go 줄 수와 걷어낸 패키지 목록(P-14). `bench recall`을 2판으로 돌려 T0 기준과 비교(모자라면 멈추고 묻는다).
  - 여러 작업에 걸친 기준을 끝에서 끝 시험으로 확인한다: AC-1(MCP 고침 응답에 변경 id), AC-9(두 사례를 2판 MCP 도구 호출로 재생), AC-12(정리 보고 한 번 되돌리기), AC-13(정리 보고 대체·치움을 대화 AI가 되돌림), AC-28(정리 보고가 다음 세션 「바뀐 것」에 나옴).
- 덮는 기준: AC-41(설정), AC-43, AC-44, 교차 확인 AC-1·9·12·13·28

### T10 실사용 지표 수집
- 역할: orbit-code:worker · 검토: orbit-code:reviewer
- 파일: 고침 `internal/metrics/`, `cmd/orbit-mem`의 `stats` 명령, 사건을 남길 자리(`internal/memory`의 원장·정리 보고, `internal/inject`의 갈무리 줄·바뀐 것, `internal/hostbridge` 다시 훑기)
- 끝 조건: 공통 끝 조건, 고정 DB에서 `orbit-mem stats --days 7`(과 `--json`)이 아래 지표를 보인다.
- 결정(명세 F-10, AC-32·34): 사건 표 `events`에 기억 본문 없이 id·수만 남긴다. 지표:
  - 쓰기: 날마다 저장·고침·대체·치움 수(channel·종류·범위별).
  - 되돌리기: 되돌린 변경 수와, 되돌린 변경의 channel(대화 AI·정리 에이전트)·변경 뒤 되돌리기까지 걸린 시간 분포. 7일 안에 되돌린 비율.
  - 정리 에이전트: 보고마다 항목 종류별 수·거절 수·7일 안에 되돌린 수(AC-32 대신).
  - 역할 분담: 날마다 orbit-mem 저장 수와, 읽기 다리가 본 auto memory 파일의 새로 생긴·바뀐 수(AC-34 대신).
  - 갈무리 줄: 보인 수와, 보인 뒤 같은 세션에서 저장이 일어난 수.
  - 바뀐 것: 보인 줄 수와, 보인 뒤 되돌린 수.
  - 주입: 세션 시작 글자 수, 같은 세션 재주입 수(0이어야 함).
- 덮는 기준: AC-32, AC-34(F-10으로 바뀐 기준)
- 실행 중 바뀜(2026-12-22, 사용자 「이건 기본 끄고, 이 컴퓨터에서만 일단 켠다」): 지표 수집은 설정 키 하나로 켜고 끄며 기본은 꺼짐이다. 꺼져 있으면 `events`에 아무것도 쓰지 않고 `stats`는 「지표 수집이 꺼져 있음」과 켜는 법을 보인다. 이 컴퓨터에서는 설치 뒤 사용자 설정으로만 켜고, 저장소 기본값은 바꾸지 않는다. 나중에 분석해 고칠 수 있게 `stats --json`이 날짜별 원자료를 낸다.

### T11 찾기 점수와 회상 후보(2026-12-22 사용자 「바꿔서 다시 재봐」로 더함)
- 까닭: 점수 식(`internal/memory/rank.go`)이 본문에 낱말이 한 번 나온 것에 제목의 약 91%를 주고 글 길이를 따지지 않아, 기억이 많고 본문이 길면 긴 기억이 아무 질문에나 앞선다. 공개·판정 묶음은 기억 241개에 본문이 거의 비어 이 결함이 보이지 않는다.
- 순서: T11a(점수 식·묶음 규모)는 바로, T11b(회상 두 단)는 T5가 합쳐진 뒤. 역할 `orbit-code:worker`, 검토 `orbit-code:reviewer`.
- T11a 결정:
  - 칸별 맞은 수와 길이를 함께 보는 BM25F 꼴. x = Σ 칸 무게 × 맞은 수 ÷ (1 − b + b × 칸 길이 ÷ 기준 길이), q = min(1, x ÷ (k1 + x) × (k1 + 3) ÷ 3). 무게 제목 3 · 주제·태그 2 · 본문 0.75, b 제목·주제 0.3 · 본문 0.75, 기준 길이(토큰) 20 · 8 · 150, k1 1.2. 기준 길이는 상수라 무관한 기억이 늘어도 점수가 흔들리지 않는다. IDF·모르는 낱말 빼기는 그대로.
  - `memory_find`·요청·위임·도구 회상이 같은 식을 쓴다. 문턱이 이 식에 맞지 않게 되는 곳(도구 입력 문, 위임)은 개발 자료로 다시 고르고 바꾼 값과 앞뒤 수를 보고한다.
  - 긴 본문을 가진 방해 기억을 정해진 방식으로 만들어 섞는 규모 시험을 저장소에 둔다(개인 내용 없음).
- T11b 결정:
  - 요청 회상은 두 단이다. 확실한 것: 지금처럼 점수 0.3 이상·맞은 비율·1위의 0.9배 이상, 3줄까지, 첫 줄에 요약. 후보: 점수 0.2 이상, 전체 1위의 0.6배 이상, 그리고 맞은 낱말이 둘 이상이거나 맞은 비율 0.3 이상, 제목과 id만. 합쳐 5줄, `recallChars` 안.
  - 후보의 「낱말 둘 또는 0.3」 조건을 둔 까닭(개발 자료, T11a 코드로 잰 값): 조건이 없으면 기억이 필요 없는 요청 51건 가운데 15건만 조용하고, 두면 48건이 조용하다(기억 241개). 기억 1,500개 규모에서는 붙는 줄이 평균 3.6 → 2.1로 준다. 실제 기억 질문 A의 적중은 93 → 91/156이다(지금 제품 62).
  - 시험 도구는 확실한 것과 후보를 따로 잰다. 「넣지 않음 90% 이상」 단언은 확실한 단에 그대로 지킨다. 도구 직전에 이미 준 기억은 준 것으로 센다(st-3).
- 고른 자료: 실제 기억 1,503개에서 뽑아 구현을 모르는 쪽이 쓴 질문 묶음 A(156개, 저장소 밖). 지금 제품은 q1 39/78 · q2(말을 바꾼 것) 23/78, 고른 값의 모의 계산은 61/78 · 33/78, 줄 수 1.3 → 3.4. 묶음 B(158개)는 구현이 끝난 뒤 한 번만 재서 판정한다.
- 끝 조건: 공통 끝 조건, 묶음 B의 요청 회상 적중이 지금 제품보다 높고, 공개 묶음의 도구·위임·중복 지표가 내려가지 않는다.
- 실행 중 바뀜(2026-12-22): 후보 자리는 이 세션에 아무것도 안 보였다면 나왔을 줄로 정하고 이미 보인 것의 자리는 채우지 않는다(같은 요청의 되풀이에서 약한 후보가 올라오지 않게).
- 실행 중 바뀜(2026-12-22): 줄 수 기준 AC-44는 지표와 찾기 개선이 더해져 지키지 못했고 실측값은 끝 보고에 적는다.

### 단계 ① 끝(진행자)
- `orbit-code:reviewer`의 통합 검토 한 번, 전체 시험 한 번(`go vet ./... && go test ./... -count=1`).
- 실행 중 바뀜(2026-12-22, 사용자 「완료되면 릴리스/설치까지 해둬」): 통합 검토와 전체 시험이 통과하면 푸시·PR·머지·릴리스를 하고, 이 컴퓨터에 새 판을 설치한다. 설치 때 실제 기억 DB가 스키마 8로 이전되며, 이전 전 백업이 만들어졌는지 확인한다. 설치 뒤 이 컴퓨터의 지표 수집을 켠다. 시험은 실사용으로 하므로 실사용 시나리오 검증은 따로 하지 않는다.

### 단계 ②(다음 판으로 미룸)
- 2026-12-22 사용자 「postgres 지원은 다음번에 하자. 급한 이슈 아님.」: S1~S5는 이번 판에서 하지 않는다. 다음 판 재설계 때 아래 결정을 출발점으로 쓴다.
- S1 포트 시그니처와 계약 시험: 도메인 말 저장소 포트의 시그니처를 정하고, 지금 저장소 수준 시험을 그 위로 옮기며, 동시 대체·직렬화 재시도·정렬·빈 문자열 시험을 더한다. 역할 worker-deep. AC-45 바탕.
- S2 SQLite 어댑터 이전: 파일군별(찾기·색인 → 원장·판 → 쓰기 → 열기·백업). 역할 worker-deep. AC-45·63.
- S3 앱 바이그램 색인(스키마 9): FTS5 후보 찾기(`rank.go:194`)를 앱 바이그램 표로, 회상 비교. 역할 worker. AC-43·46.
- S4 Postgres: `pgx/v5` stdlib 어댑터(판은 그때 문서로 확인), Docker 컨테이너 시험, advisory lock 이전, 직렬화 재시도, 하루 잠금 행, `topic_seat` 색인. 역할 worker-deep. AC-45·46·62·63.
- S5 백업·`store copy`: 논리 덤프(REPEATABLE READ 한 시점, 0600, 14개), `backup restore`, 원본 쓰기 막기·모든 표 줄 수·내용 해시 대조. 역할 worker-deep. AC-47·48·60.
- 끝: 통합 검토, 전체 시험, 줄 수 보고(P-14).

## 위험 단계 표

| 단계 | 허용 | 근거 | 적용 |
| --- | --- | --- | --- |
| 브랜치 만들기(`feat/v2-latest-wins`, 동시 일꾼은 각자 worktree) | 허용 | 진행자 규칙 4-1, 개인 위임 규칙 | 전체 |
| 커밋 | 허용: 작업 브랜치에서 작업마다 검토 통과 뒤, 경로를 명시해서. 기본 브랜치에는 하지 않음 | `~/.agents/AGENTS.md` Git 안전 게이트, `git-commit-pr.md` 「커밋 단위」 | 전체 |
| 푸시·PR·머지·릴리스 | 허용: 단계 ① 통합 검토·전체 시험 통과 뒤(2026-12-22 사용자 「완료되면 릴리스/설치까지」) | 사용자 지시 | 단계 ① 끝 |
| 실제 기억 DB 이전·새 판 설치·플러그인 갱신 | 허용: 릴리스 뒤, 이전 전 백업 확인. 그 전에는 금지 | 2026-12-22 사용자 「릴리스/설치까지 해둬」 | 단계 ① 끝 |
| 이 컴퓨터의 지표 수집 켜기(사용자 설정) | 허용: 설치 뒤 | 2026-12-22 사용자 「이 컴퓨터에서만 일단 켠다」 | 단계 ① 끝 |
| 기억 DB 사본 만들기·사본으로 시험 | 허용(임시 폴더 안, 커밋하지 않음) | 원본은 읽기만 | T0·T1·T9 |
| Go 모듈 의존성 추가(`pgx/v5`) | 허용(프로젝트 의존성, 호스트 설치 아님) | `~/.agents/AGENTS.md` 설치 규칙은 호스트 대상 | S4 |
| Docker Postgres 시험 컨테이너 만들기·지우기(볼륨 없음) | 허용 | `docker-tools.md` 「Docker 이미지·컨테이너 생성·사용 허용」 | S4·S5 |
| Atlas 명세의 어긋남 고침 | 허용(어긋남만, 변경은 보고) | 명세 정본 유지 | 전체 |
| 그 밖의 설정 변경·데이터 삭제·외부 시스템·공개 | 금지(멈추고 묻는다) | 진행자 규칙 4-2 | 전체 |

## 수용 기준 대응

| 기준 | 작업 |
| --- | --- |
| AC-1 | T2a(고침)·T3(변경 id)·T9(MCP 응답 확인) |
| AC-2~8 | T2b |
| AC-9 | T2b(저장소)·T9(MCP 재생) |
| AC-10, 11, 14~17 | T3 |
| AC-12, 13 | T3(저장소)·T7(보고 항목)·T9(끝에서 끝) |
| AC-18, 19, 23, 25, 27, 33 | T5 |
| AC-20, 21, 24 | T4 |
| AC-22, 26 | 명세에서 뺌(F-9) |
| AC-28 | T7(원장)·T5(표시)·T9(끝에서 끝) |
| AC-29, 30, 31 | T7 |
| AC-32, 34 | T10(F-10: 실사용 지표) |
| AC-35, 36 | T8 |
| AC-37, 42 | T6 |
| AC-38, 40 | T1 |
| AC-39 | T1(백업 복구·export)·T3(판 restore) |
| AC-41 | T2a(바탕)·T1(표)·T6(도구 스키마)·T9(설정) |
| AC-43, 44 | T9(기준값 T0) |
| AC-45~48, 60, 62, 63 | S1~S5 |
| AC-49~59, 61, 64 | 다음 판(F-8) |

## 열린 질문

| 질문 | 누가 | 언제 |
| --- | --- | --- |
| P-14: 줄 수 측정 시점 | 사용자(뒤집을 수 있음) | 계획 승인 때 |
| Codex 셸의 에이전트 환경변수 | T0가 확인, 없으면 Codex에서는 영구 삭제 거절이 안 된다는 한계를 보고 | T0 |
| 단계 ② 세부 | 진행자가 단계 ① 끝에 다시 써서 승인받음 | 단계 ① 끝 |

## 기준값

T0(2026-12-21, 0.22.0 설치본, 실제 DB 사본, 원본은 읽기만).

| 항목 | 값 | 명령 |
| --- | --- | --- |
| 회상 적중(공개 묶음, 지금 경로 all) | 95/104, 91.3% | `orbit-mem bench recall --cases internal/bench/testdata/public_set.json --recall current,legacy --split all` |
| 틀린 회상 | 6/112, 5.4% | 같은 명령 |
| 판정 부분(test) | 적중 27/31 87.1%, 틀린 회상 2/30 6.7% | 같은 명령 |
| 상태별 | candidate 406, confirmed 1,106, stale 513(후계 있음 171·없음 342), hidden 0, 합 2,025 | sqlite3 질의 |
| 같은 범위·종류 무리·주제 겹침 | 4묶음(모두 product:acme 규칙·결정) | sqlite3 질의 |
| 열린 어긋남 | 7쌍(그중 2쌍은 위 겹침과 같음) | `audit_flags` |
| 사용자가 되돌렸거나 보류한 쌍 | 0(`supersede_reverts` 0, hold 0) | P-16 영향 없음 |
| pin | 34개, 모두 confirmed | sqlite3 질의 |
| 세션 시작 주입(이 저장소 폴더, `text` 칸) | 1,292자, 기억 8개 | `orbit-mem inject session-start --host codex --cwd <저장소>` |
| 원장 | 1,030줄, 파일 대상 1줄(`apply_file`) | sqlite3 질의 |
| T1 뒤 bench 기준 파일 | `baseline-current.json`·`baseline-legacy.json`을 T1이 다시 만들었다. legacy는 train이 87ab0fb와 같고 test·전체가 다르다(같은 자리 AI 기억 쌍 7개를 스키마 8 유일 색인이 하나로 만들기 때문, T1 검토 F3). 공개 자료 `ops-dec-queue` ageDays 12→8(T1 검토가 정당한 전제 수정으로 판정, T5에서 다시 봄). AC-43은 이 표의 0.22 값과 비교한다 | T1 보고·검토 |
| Codex 셸 에이전트 표지 | `CODEX_THREAD_ID`·`CODEX_SESSION_ID`(셸 도구 호출마다 주입, openai/codex `codex-rs/protocol/src/shell_environment.rs:7,173-174`, `core/src/exec_env.rs:41-42`). 실제 실행 확인은 안 함 | 소스 읽기 |

## 이 계획의 검토

- 1회차(2026-12-21): `orbit-code:architect` 막음 3(원장 꼴이 연결·출처 변경을 되돌리지 못함, 이전 뒤 0.22 프로세스의 옛 상태 쓰기, T1·T2 경계의 검증 불가)과 권고 11, `orbit-code:plan-reviewer` 「고쳐야 함」 5(생성물 파일 지목, 돌지 않는 계약 시험 명령, 뒤 작업에 기대는 기준, 경로 표·회상 순위 담당 없음). 모두 반영: P-1~P-12·P-15, T2a/T2b 나눔, 공통 끝 조건(`go vet ./...`), 교차 기준을 T9로, 파일 표를 정본 기준으로.
- 2회차(2026-12-21): architect 막음 1~3 모두 풀림(`utteranceSaltTx` 옮길 목록 누락은 반영). plan-reviewer 1~5 모두 풀림, 새로 막는 것 1(원장 `notes` 칸을 만드는 작업이 없고 T4 시점에 원장 줄이 없음) → P-1에 `notes` 칸, `pin_dropped` 기록을 T3로 옮김.
- 승인 때 정함: P-16은 명세대로(예외 없음), T10은 모델 평가 대신 실사용 지표 수집(F-10).
