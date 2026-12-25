# orbit-mem 0.24.0 — 모델 없는 찾기 개선: 작업 계획

설계: Atlas 「설계 · orbit-mem — 모델 없는 찾기 개선 (별칭, 표현 여러 개, 단어 유사도)」, 승인 2026-12-25 — https://atlas.onidot.dev/w/0s471qc3pfgg2/pages/0smvqbjpp3shh
상태: 승인 (2026-12-25, 질문 카드 「승인, 구현 시작」). 저장 위치: 이 저장소 `docs/plans/2026-12-25-model-free-recall-plan.md`, 작업 브랜치 `claude/trusting-yonath-d564f1`.
기준 코드: main `ed430ac`(0.23.0). 경로는 저장소 기준이다. 「기준 n」은 설계의 수용 기준 번호다.

## 목표

말을 바꿔 물어도 기억을 찾게 하고 0.24.0으로 낸다.

## 한눈에

```mermaid
flowchart LR
  T1[T1 별칭 비중] --> B{{묶음 B}}
  T2[T2 표현 여러 개와<br/>단어 유사도, 사전] --> B
  T4[T4 정리 에이전트 별칭] --> B
  B --> T3[T3 도구와 안내 문구]
  B --> T5[T5 지표]
  T3 --> T6[T6 README]
  T5 --> T6
  T6 --> R[통합 리뷰]
  R --> T7[T7 재기와 판정]
  T7 --> T8[T8 릴리스]
```

## 파일

| 파일 | 맡는 것 | 작업 |
| --- | --- | --- |
| `internal/memory/rank.go`, `internal/memory/index.go`(주석), 새 `internal/memory/alias_weight_test.go` | 별칭 단어를 따로 세고 비중을 낮춘다 | T1 |
| `internal/memory/store.go`(`FindInput`, `readFind`, `FindScored`, `Store`의 칸 하나), 새 `internal/memory/wordsim.go`, `synonyms.go`, `synonyms-ko-en.txt`와 각 시험 | 표현 여러 개의 점수, 단어 유사도, 용어 사전 | T2 |
| `internal/mcpserver/server.go`, `tools.go`, `bridge.go`와 시험, `internal/memplugin/source/skills/memory/SKILL.md`, `plugin/skills/`(생성물), 새 `contract/host/v2/call-memory_find-queries.json`, `internal/bench/testdata/baseline-current.json`(움직일 때만) | `queries` 칸, 안내 문구, 사용 기록 | T3 |
| `internal/memory/learn_report.go`와 시험, `internal/memplugin/source/agents/cleanup.md`, `plugin/agents/`(생성물) | 정리 에이전트의 새 기억에 별칭 | T4 |
| `internal/metrics/metrics.go`와 시험, `internal/i18n/locales/ko/metrics.json`, `en/metrics.json` | 별칭과 표현의 비율 | T5 |
| `README.md`, `internal/bench/README.md`(기준선이나 판정 기록이 바뀔 때) | 설명 | T6 |
| `internal/version/version.go`, `plugin/.claude-plugin/plugin.json`, `.claude-plugin/marketplace.json`, `plugin/hooks/hooks.json`(생성물) | 버전 0.24.0 | T8 |

## 순서와 병렬 묶음

- 묶음 A = {T1, T2, T4}: 서로 다른 파일을 쓴다. 시험도 새 파일이나 각자의 파일에만 더한다.
- 묶음 B = {T3, T5}: T3은 T2의 `FindInput` 칸을 쓴다. T5는 사용 기록의 칸 이름만 약속으로 쓴다.
- T6 → 통합 리뷰 → T7 → T8은 차례로 한다.
- 합치는 차례: T1, T2, T4, 그다음 T3, T5.

## 모든 작업의 끝 조건에 들어가는 것

- `make test-light` 통과.
- 작업마다 적은 무거운 시험 통과. 무거운 층 전체(`make release-check`)는 T8에서 한 번 돈다.
- 새 시험이 DB나 하위 프로세스를 쓰면 `testtier.Heavy` 표지를 단다. `go test ./internal/testtier` 통과.
- 플러그인 정본(`internal/memplugin/source/`)을 고치면 `go run ./cmd/orbit-mem plugin build --repo .` 뒤 `go test ./internal/memplugin`을 돈다.

## 작업

### T1 별칭 비중

- 역할: orbit-code:worker
- 검토: orbit-code:reviewer
- 끝 조건: 아래 시험과 `go test ./internal/memory`, `go test ./internal/bench/...`가 통과하고, 별칭이 없는 기억의 점수가 지금과 같다.
- 결과물: 커밋된 변경과 시험.
- 결정:
  - 상수 `aliasWeight = 0.5`. 제목 3, 주제·태그 2, 본문 0.75와 같은 눈금이다.
  - `matches`에서 둘째 칸의 끝 `f.aliases`개 토큰은 `count[1]`과 `begins[1]`에 넣지 않는다. 질의 토큰마다 「같은 별칭 토큰이 있는가」와 「별칭 토큰이 그 글로 시작하는가」를 따로 표시한다.
  - 여러 번 맞아도 한 번이고 길이를 보지 않는다: `x += aliasWeight × 같음`, `x′ += aliasWeight × (같음 + 접두)`. `m`(맞은 몫)의 규칙은 그대로다.
  - `Coverage`와 `matchText`는 바꾸지 않는다.
  - `rank.go` 머리 주석의 식과 표, `fieldTokens`와 `indexFields`의 주석을 새 규칙으로 고친다.
- 시험(`alias_weight_test.go`):
  - 같은 단어가 별칭에만 있는 기억은 제목, 주제, 태그에 있는 기억보다 뒤다.
  - 별칭 두 개에 같은 단어가 있어도 한 개일 때와 점수가 같다.
  - 질의 「deploy」가 별칭 「deployment」에 접두로 맞고, 태그에 접두로 맞은 기억보다 뒤다.
  - 별칭이 없는 기억의 점수는 별칭 있는 기억이 하나 섞여도 순서가 바뀌지 않는다.
- 덮는 기준: 1

### T2 표현 여러 개와 단어 유사도, 용어 사전

- 역할: orbit-code:worker-deep (여러 호출이 함께 쓰는 캐시와 읽기 트랜잭션)
- 검토: orbit-code:reviewer
- 끝 조건: 아래 시험과 `go test ./internal/memory`가 통과하고, `Queries`와 `Related`를 주지 않은 찾기의 점수와 순서가 지금과 같다.
- 결과물: 커밋된 변경과 시험.
- 결정:
  - `FindInput`에 두 칸을 더한다. `Queries []string`은 `Query`의 다른 표현이다. `Related bool`은 단어 유사도와 사전을 더하라는 뜻이고 `memory_find`만 켠다. 요청 회상, 위임 회상, 저장 확인은 켜지 않는다.
  - 표현 목록은 `Query`와 `Queries`에서 빈 것과 `Normalize`가 같은 것을 뺀 것이다(순서 유지). 목록이 비면 지금의 빈 질의와 같다.
  - 표현 하나의 점수 = 키워드 점수 + `Related`일 때 (`wordSimWeight` 0.5 × 단어 유사도 + `synonymWeight` 0.25 × 넓힌 단어의 키워드 점수). 기억의 점수는 표현들의 평균이다.
  - 후보는 어느 표현에서든 키워드나 사전으로 맞은 기억이다. 단어 유사도는 후보의 순서만 바꾼다. 앞선 시험에서 후보를 더 넓혀도 결과가 같았다.
  - `Hit.Score`는 `Related`일 때 1을 넘을 수 있다. 주석에 적는다. 순서 규칙(`ScoreBin`, 현재값, 이 장소, 점수, 최신)은 그대로 쓴다.
  - 단어 유사도: 기억 글(제목, 주제, `wordTags`를 거친 태그, 별칭, 본문)을 `Terms`, `splitWordMarks`, `stemWord`로 나눈 단어의 TF-IDF 코사인. 기억 쪽은 `idf × (1 + ln 횟수)`, 표현 쪽은 단어마다 한 번. `idf = max(0, ln((N + 1) ÷ (df + 0.5)))`, `N`과 `df`는 DB의 모든 기억에서 센다(키워드 점수와 같은 모수).
  - 단어 나눈 결과는 `Store`의 칸 하나(`words`)에 담는다. 열쇠는 기억 id와 (`version`, `updated_at`)이고, 단어는 번호로 바꿔 둔다. 읽기 트랜잭션 안에서는 목록과 바뀐 글만 읽고, 나누기와 계산은 트랜잭션이 끝난 뒤 뮤텍스 안에서 한다. 처음 나눌 때는 최대 8개 고루틴을 쓴다. 지운 기억은 뺀다. 파일이나 DB에 남기지 않는다.
  - 용어 사전: `synonyms-ko-en.txt`를 `go:embed`로 넣는다. 한 줄이 한 묶음, 쉼표로 나누고, `#`으로 시작하는 줄은 설명이다. 앞 조사에서 만든 235묶음을 그대로 쓴다. 표현의 단어가 묶음에 있으면 같은 묶음의 다른 말을 사전 순으로 이어 최대 60개까지 별도 질의로 만든다.
- 시험(`find_phrases_test.go`, `wordsim_test.go`, `synonyms_test.go`):
  - `Queries`에만 있는 단어로 기억이 나온다. `Query` 없이 `Queries`만 줘도 같다. 빈 표현과 같은 표현을 더해도 결과가 같다.
  - 두 표현에 모두 맞는 기억이 한 표현에만 맞는 기억보다 앞이다.
  - 「배포」로 `Related` 찾기를 하면 「deploy」만 적힌 기억이 나오고, `Related`가 아니면 나오지 않는다.
  - 기억을 고치거나 지우거나 새로 더한 뒤의 찾기가 새 글로 계산한다(다른 연결이 고친 경우 포함).
  - 동시에 찾아도 결과가 같다(`go test -race ./internal/memory -run '<이 시험>'`).
  - 읽기 전용으로 연 저장소에서도 된다.
  - 사전 파일의 모든 줄이 두 단어 이상이고 소문자이며 `Normalize`해도 그대로다.
- 덮는 기준: 4와 5의 저장소 부분, 9의 바탕

### T3 도구와 안내 문구

- 역할: orbit-code:worker
- 검토: orbit-code:reviewer
- 끝 조건: 아래 시험과 `go test ./internal/mcpserver ./internal/memplugin ./contract/... ./internal/bench/...`, `go test ./cmd/orbit-mem -run 'Contract|Search|Tool'`이 통과한다.
- 결과물: 커밋된 변경, 다시 만든 `plugin/`.
- 결정:
  - `FindIn`에 `Queries []string`(`queries,omitempty`)을 더한다. 9개 이상이거나 한 표현이 200자를 넘으면 까닭을 담은 도구 오류를 낸다. 조사 떼기 설정은 표현마다 적용한다. 찾는 말이 있으면 `Related`를 켠다. `orbit-mem search`와 호스트의 `call`은 같은 길을 쓰므로 따로 고치지 않는다.
  - 호스트 기억 파일(읽기 다리)은 표현마다 찾고 앞 표현의 결과부터 겹치지 않게 합친다.
  - 사용 기록 `tool.memory_find`에 `queries`(비밀값을 가리고 200자로 자른 표현 목록, 없으면 칸도 없음)를 더한다. MCP와 호스트 길이 같은 함수 하나를 쓴다.
  - 문구는 앞선 시험에서 쓴 것을 쓴다.
    - `memory_save.aliases`: 「새 기억이면 적는다. 나중에 다른 말로 물어도 찾도록, 제목·본문에 없는 다른 말 4~6개: 사용자가 실제로 쓴 표현, 쉬운 말과 전문 용어, 한국어와 영어. 10개 이하, 각 50자 이하」
    - `memory_find.queries`: 「query와 같은 것을 찾는 다른 표현 3~4개(함께 찾는다): 쉬운 말과 전문 용어, 한국어와 영어. 다른 주제는 따로 찾는다. 8개 이하, 각 200자 이하」
    - 서버 안내: 「memory_find로 먼저 찾고」 뒤에 「(queries에 다른 표현 3~4개를 함께)」, 「바로 남기고(」 뒤에 「aliases에 본문에 없는 다른 말 4~6개, 」. 1,200자 이하를 지킨다.
    - 기억 스킬의 찾기 절과 쓰기 절에 같은 내용을 한 줄씩 넣는다.
  - 공개 평가 기준선(`baseline-current.json`)의 되찾기 값이 움직이면 다시 쓰고 까닭을 커밋 본문에 적는다. 하나라도 낮아지면 고치지 말고 멈추고 보고한다.
- 시험: `queries`만으로 찾기, 한도를 넘은 오류 둘, 사용 기록의 가리기와 자르기(MCP와 호스트), 다리 파일이 둘째 표현으로 나오기, 안내의 글자 수와 두 문구, 별칭 없는 저장이 지금처럼 성공하기, 계약 예시(v2) 왕복.
- 덮는 기준: 3, 4, 5, 6

### T4 정리 에이전트 별칭

- 역할: orbit-code:worker-quick
- 검토: orbit-code:reviewer
- 끝 조건: 아래 시험과 `go test ./internal/memory -run 'Learn'`, `go test ./internal/memplugin`이 통과한다.
- 결과물: 커밋된 변경, 다시 만든 `plugin/agents/cleanup.md`.
- 결정:
  - `LearnItem`에 `Aliases []string`(`aliases,omitempty`)을 더하고 `learnSaveInput`이 `SaveInput.Aliases`로 넘긴다. 한도와 비밀값 검사는 저장의 것을 그대로 쓴다. 걸리면 그 항목만 거절된다.
  - `add`와 `supersede`에만 쓴다. 다른 항목에 온 `aliases`는 지금의 다른 칸처럼 쓰지 않는다. 이미 있는 기억에는 별칭을 더하지 않는다는 결정을 지킨다.
  - 되돌린 항목을 다시 받지 않는 열쇠(`learnKeyHash`)에는 넣지 않는다.
  - `cleanup.md`의 `add`와 `supersede` 설명에 「`aliases`에 제목·본문에 없는 다른 말 4~6개(사용자가 실제로 쓴 표현, 쉬운 말과 전문 용어, 한국어와 영어)」를 더한다.
- 시험: `add`와 `supersede`의 별칭 저장, 11개와 비밀값이 든 별칭은 그 항목만 거절되고 나머지는 적용, `edit`에 준 별칭은 기억을 바꾸지 않음.
- 덮는 기준: 2

### T5 지표

- 역할: orbit-code:worker-quick
- 검토: orbit-code:reviewer
- 끝 조건: 아래 시험과 `go test ./internal/metrics ./internal/i18n`, `go test ./cmd/orbit-mem -run 'Stats|Metric|Lang'`이 통과한다.
- 결과물: 커밋된 변경.
- 결정:
  - `Saves`에 `New`(기간에 만든 기억 수)와 `WithAliases`(그 가운데 별칭이 있는 수), `Find`에 `WithPhrases`(`queries`가 있는 찾기 수)를 더한다. JSON 이름은 `new`, `withAliases`, `withPhrases`다.
  - 새 기억은 `Store.List`의 모든 상태에서 `CreatedAt`이 기간 안인 것이다. 정리 에이전트가 만든 것도 센다.
  - 화면에는 저장 줄과 검색 줄 뒤에 한 줄씩 더한다. 한국어와 영어 문구를 함께 넣는다.
  - 빈 검색 목록의 글은 `query`가 비었으면 `queries`의 첫 표현을 쓴다.
- 시험: 기간 안팎의 기억, 별칭 유무, `queries`가 있는 기록과 없는 기록, 두 언어의 출력.
- 덮는 기준: 11

### T6 README

- 역할: orbit-code:writer
- 검토: orbit-code:reviewer
- 끝 조건: `memory_find`의 `queries`, 찾기 점수(별칭 비중, 단어 유사도, 사전), 별칭 항목, `stats`의 새 줄이 코드와 맞고, 「태그와 같은 무게로 색인돼」 같은 옛 설명이 남아 있지 않다.
- 결과물: 커밋된 문서.
- 시험: 없음. 바뀐 문장마다 코드 위치와 대조한다.

### T7 재기와 판정

- 역할: 진행자가 직접 한다. 질문과 표현은 구현을 모르는 별도 AI 실행이 쓴다.
- 검토: 없음. 판정 수치와 명령을 보고에 그대로 적는다.
- 끝 조건: 아래 표의 모든 줄에 수치가 있고, 기준을 넘지 못한 줄이 있으면 멈추고 사용자에게 보였다.
- 자료: 실제 기억이 든 자료는 저장소 밖(`$ORBIT_HOME/bench/`)에만 둔다.

| 재는 것 | 자료 | 통과 |
| --- | --- | --- |
| 바꿔 말한 질문의 상위 8개 적중 | 새 판정용 80건. 앞 자료에 쓰지 않은 기억으로 질문을 만들고, 다른 AI가 질문만 보고 표현 4개를 쓴다. 0.23.0과 새 버전을 한 번씩 잰다 | 표현을 더하면 +15%포인트, 하나만 주면 +3%포인트 (기준 7) |
| 과거 검색 기록의 상위 8개 적중 | 앞 조사의 343건 | 2%포인트 넘게 떨어지지 않음 (기준 8) |
| 공개 평가 묶음 | 저장소의 `public_set.json` | 0.23.0보다 낮아지지 않음 (기준 8) |
| 별칭이 있을 때의 자동 표시 | 앞 조사의 개발용 자료 | 앞 조사의 값(30 → 47)과 3건 안쪽 |
| 검색 시간과 요청 훅 시간 | 기억 DB 사본(1,600건 안팎) | 표현 5개에 중앙값 300ms 이하, 훅의 90% 지점은 +10ms 이내 (기준 9) |
| 별칭과 표현을 적는 비율 | 지어낸 시험 대화 16개를 새 버전으로 다시 | 저장의 80%, 검색의 80% 이상 (기준 10) |

### T8 릴리스

- 역할: 진행자가 직접 한다.
- 검토: 통합 리뷰가 앞에서 끝났다.
- 끝 조건: `v0.24.0`이 공개돼 있고 `orbit-mem update --check`가 최신이라고 말하며, 설치본의 `orbit-mem version`이 0.24.0이다.
- 할 일: 버전 올리기와 `plugin build`, `make release-check`, main에 합치기와 푸시, `scripts/release.sh --publish`(릴리스 노트 파일은 저장소 밖), 설치본 업데이트, 브랜치와 worktree 정리.

## 위험 단계

| 단계 | 허용 | 근거 | 적용 |
| --- | --- | --- | --- |
| 작업 브랜치에 커밋(경로를 적어서) | 허용 | 이 계획의 승인 | T1~T6, T8 |
| 일꾼용 worktree 만들기와, 합친 뒤 지우기 | 허용 | 기본값 표 | T1~T5 |
| 시험 대화와 질문 만들기에 AI 실행(`claude -p`) 최대 60번 | 허용 | 이 계획의 승인 | T7 |
| 속도 재기 한 번(몇 분) | 허용 | 이 계획의 승인. 성능 시험은 시킬 때만 돈다 | T7 |
| main에 합치기와 푸시 | T7을 통과하고 통합 리뷰가 끝난 뒤 한 번 허용 | 사용자 결정 「0.24.0 릴리스까지」 | T8 |
| 깃허브에 0.24.0 공개 | 위와 같음 | 위와 같음 | T8 |
| 설치본 업데이트 | 위와 같음 | 위와 같음 | T8 |
| 프로그램 설치, 모델 내려받기, 기억 DB 고치기, 데이터 삭제 | 금지 | 기본값 표 | 전체 |

## 기준과 작업

| 기준 | 작업 |
| --- | --- |
| 1 별칭에만 있는 단어, 순서 | T1 |
| 2 정리 에이전트 별칭 | T4 |
| 3 별칭 없는 저장 | T3 |
| 4 `queries` | T2, T3 |
| 5 배포 → deploy | T2, T3 |
| 6 서버 안내 | T3 |
| 7, 8 적중 | T7 |
| 9 시간 | T2, T7 |
| 10 적는 비율 | T3, T7 |
| 11 지표 | T5 |

## 기본으로 정한 것

- 단어 유사도는 키워드나 사전으로 찾은 기억의 순서만 바꾼다. 새 후보를 만들지 않는다.
- 사용 기록에는 표현을 목록으로 남기고 표현마다 200자에서 자른다.
- 호스트 기억 파일은 표현마다 찾아 앞 표현부터 합친다.
- 과거 검색 기록은 앞 조사의 것을 다시 쓴다. 새로 모인 기록이 적기 때문이다. 나빠지지 않는지만 본다.
- 판정에서 기준 7이나 8에 못 미치면 해당 부분을 빼지 않고 먼저 멈춰서 보인다.
