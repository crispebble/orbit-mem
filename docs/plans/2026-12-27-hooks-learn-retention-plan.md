# 훅 고정 비용, 배우는 정리, 보관: 작업 계획

기준 코드: main `836a4df`(0.25.3). 경로는 저장소 기준이다. 「기준 n」은 이 저장소에 없는 설계 문서의 수용 기준 번호이고, 이 계획에 필요한 것은 작업마다 풀어 적었다.

## 목표

- 훅이 호출마다 되풀이하던 일을 걷어내되 출력은 바꾸지 않는다.
- 배우는 정리가 사용자가 한 말을 모두 읽고, 못 읽은 것은 다음 정리로 넘긴다. 지난 정리 13번을 재현하니 2,076마디 중 69마디만 읽었다.
- 하루 사본을 압축하고, 오래된 주입 기록과 세션 표시를 알린 뒤에 지운다. 통계의 숫자는 그대로다.

셋을 합친 뒤 0.26.0 하나로 낸다.

## 한눈에

```mermaid
flowchart LR
  T1[T1 훅 고정 비용] --> P1{{PR 1}}
  T2[T2 요지, 읽은 자리, 쪽] --> T3[T3 중복 후보와 주제 없는 기억] --> P2{{PR 2}}
  T4[T4 사본 압축과 복구] --> T5[T5 기록 지우기와 알림] --> P3{{PR 3}}
  P1 --> P2 --> P3 --> T6[T6 0.26.0 릴리스]
```

## 순서와 병렬 묶음

- 묶음 A = {T1, T2, T4}: 서로 다른 파일을 쓰고, 저마다 작업 폴더에서 한다.
- T3은 T2 뒤, T5는 T4 뒤에 같은 브랜치에서 한다.
- PR은 1, 2, 3 차례로 합친다. 뒤의 브랜치는 앞의 것이 합쳐진 `main`을 받아 합친 뒤 스키마 목록을 다시 만들고, 충돌은 `README.md`, `internal/config/config.go`, `internal/memory/store.go`, `internal/memory/tidy.go`에서 푼다.

## 모든 작업의 끝 조건에 들어가는 것

- 그 작업에 적은 시험과 `make test-light` 통과. 무거운 시험은 한 번에 하나만 돌고, 무거운 층 전체는 돌리지 않는다.
- 새 시험이 DB나 하위 프로세스를 쓰면 `testtier.Heavy` 표지를 단다. `go test ./internal/testtier` 통과.
- 사용자가 보는 동작이 바뀌면 `README.md`의 그 절을 같은 커밋에서 고친다.
- 코드, 시험 자료, 문서, 커밋 메시지에 개인 환경 이야기를 쓰지 않는다.

## 작업

### T1 훅 고정 비용

- 역할: orbit-code:worker
- 검토: orbit-code:reviewer
- 파일: `go.mod`, `go.sum`, `internal/memory/`의 `open.go`, `backup.go`(스키마 모양 부분), `store.go`(읽기 부분), `recallmatch.go`, `meaning.go`, `trust.go`, `lifecycle.go`, 새 `schema_shape.go`와 `schema_shape.txt`, `internal/inject/`의 `inject.go`, `tool.go`, `subagent.go`, `diagnose.go`
- 끝 조건: 아래 시험이 통과하고, 같은 입력에 0.25.3과 같은 글을 낸다.
- 결정:
  - `modernc.org/sqlite` 1.62.0과 그 `go.mod`가 정한 `modernc.org/libc` 1.80.1을 쓴다.
  - 스키마 모양은 `schema_shape.txt`(줄마다 `type:name`이나 `table.column`)를 실행 파일에 담아 읽는다. 시험이 실제 이전 결과와 대조하고, 다르면 다시 만드는 명령을 알려 준다.
  - 맞은 낱말을 구하지 않아도 되는 기억은 이 요청의 후보도 세션 묶음도 아닌 기억과, 낱말 점수가 확실한 줄과 후보 줄의 문턱 가운데 낮은 쪽에 못 미치는 기억이다. 문턱은 그때의 설정에서 구한다. 확장팩의 합친 점수로 통과하는 기억과 진단 명령 `why`는 늘 구한다.
  - 이미 읽은 기억을 다시 읽지 않는 대신, 찾기의 읽기 트랜잭션에서 상태만 묻는다. 그 사이 대체됐거나 치워진 것은 빠지고, 고쳐지기만 한 것은 그대로 나온다.
  - 출처 등급 칸이 없는 DB에서는 지금과 같은 답을 낸다.
  - 서브에이전트 시작은 출력이 같은 절약만 넣는다.
- 시험: `go test ./internal/inject`, `go test ./internal/memory`(바뀐 파일에 닿는 것), `go test ./internal/migrate`, `go test ./internal/host`
- 진행자가 확인: 두 실행 파일에 같은 입력을 번갈아 주어 출력과 시간을 견준다(기준 1~4). 기억 DB 사본으로 이전, 사본, 복구, 색인 검사를 한다(기준 8).

### T2 요지, 읽은 자리, 쪽

- 역할: orbit-code:worker-deep
- 검토: orbit-code:reviewer
- 파일: `internal/transcript/digest.go`, `internal/memory/learn.go`, `learn_material.go`, `learn_view.go`, 새 `learn_reads.go`, `store.go`(표 만들기), `internal/mcpserver/learn_tools.go`, `internal/config/config.go`, `internal/memplugin/source/agents/cleanup.md`와 `plugin/`의 생성물, `README.md`
- 끝 조건: 아래 시험이 통과한다.
- 결정:
  - 새 표 `learn_reads`에 세션마다 읽은 자리와 그때의 요청 수를 적는다. 재료를 주면 준 자리를 그 정리의 것으로 적고, 완료할 때 확정한다. 스키마 버전은 8로 둔다.
  - 대상은 읽은 자리 뒤에 말이 있는 세션이고, 읽지 않은 말이 오래된 것부터 준다. 끝난 정리 14번을 기다려도 자리가 나지 않은 세션은 뺀다. 이 표가 처음 생긴 정리는 최근 7일과 마지막으로 끝난 정리 뒤 가운데 더 앞선 때부터 읽는다.
  - 앞 세션을 이어받은 세션에서는, 앞 세션이 줄 수 있는 말(베껴진 줄)을 빼고 준다.
  - 요지는 말한 차례대로 사용자 말 전부, 그 앞의 답 끝 200자, 마지막 답 앞 600자, 도구 요지 끝 400자다. 한 세션은 8,000자까지이고 넘은 나머지는 다음 정리가 읽는다.
  - 사람 말이 없거나 기록을 읽을 수 없는 세션은 남은 자리에만 싣고 쪽을 늘리지 않는다.
  - `memory_learn_material`이 `page`를 받고 `more`를 돌려준다. 한 쪽 40,000자, 정리 한 번에 설정 `autoLearnPages`(기본 3, 1~5)쪽이다.
  - 정리 에이전트는 `more`가 참일 때만 다음 `page`를 청한다. 그래서 옛 실행 파일과도 돈다.
- 시험: `go test ./internal/transcript ./internal/mcpserver`, `go test ./internal/memory -run 'Learn'`, `go test ./internal/inject -run 'Learn'`, `go test ./cmd/orbit-mem -run 'Learn'`, `go test ./internal/memplugin`

### T3 중복 후보와 주제 없는 기억

- 역할: orbit-code:worker
- 검토: orbit-code:reviewer
- 파일: `internal/memory/learn_material.go`, 새 `learn_pairs.go`, `learn.go`(완료), `store.go`(표 만들기), `cleanup.md`와 생성물, `README.md`
- 끝 조건: 아래 시험이 통과한다.
- 결정:
  - 후보는 같은 범위의 현재 기억끼리 낱말의 TF-IDF 코사인으로 견줘 0.30 이상을 높은 차례로 10짝 준다. 흔한 낱말은 길이에만 넣는다. 이미 이은 짝은 뺀다.
  - 새 표 `learn_shown`에 보인 것을 적고 완료할 때 확정한다. 짝은 둘 중 하나가 바뀌어야 다시 나온다. 주제 없는 기억은 30개씩, 안 보인 것과 보인 지 오래된 것부터 준다.
- 시험: `go test ./internal/memory -run 'Learn|Pair'`

### T4 사본 압축과 복구

- 역할: orbit-code:worker-deep
- 검토: orbit-code:reviewer
- 파일: `internal/backup/backup.go`, `internal/memory/backup.go`(사본과 복구 부분), `cmd/orbit-mem/backup_cmd.go`, `README.md`
- 끝 조건: 아래 시험이 통과한다.
- 결정:
  - 하루 사본은 `memory-YYYYMMDD.sqlite.gz`(압축 1단계)다. 다 쓴 압축 파일을 다시 풀어 원래 사본과 같은지 확인한 뒤에 이름을 준다. 실패하면 압축하지 않은 사본이 남는다.
  - 복구와 사본 읽기는 두 꼴을 모두 받는다. 압축한 것은 백업 폴더의 임시 파일(0600)로 풀고 끝나면 지운다.
  - 보관 개수는 날짜로 센다. 있던 압축하지 않은 사본은 바꾸지 않는다.
- 시험: `go test ./internal/backup`, `go test ./internal/memory -run 'Backup|Restore|Copy|Snapshot'`, `go test ./cmd/orbit-mem -run 'Backup|Restore'`

### T5 기록 지우기와 알림

- 역할: orbit-code:worker-deep
- 검토: orbit-code:reviewer
- 파일: `internal/memory/tidy.go`, `events.go`, 새 `retention.go`, `internal/backup/backup.go`(이름 붙은 사본), `internal/metrics/metrics.go`, `internal/inject/notice.go`, `diagnose.go`, `internal/config/config.go`, `cmd/orbit-mem/`의 `tidy`와 `doctor`, `internal/i18n/locales/`, `README.md`
- 끝 조건: 아래 시험이 통과한다.
- 결정:
  - 지울 것이 생기면 하루 정리가 양을 적어 두고, 세션 시작이 서로 다른 사흘에 알린다. 처음 알린 때부터 7일, 마지막으로 알린 때부터 3일이 지난 하루 정리부터 지운다. 알림이 나가지 않았으면 지우지 않는다. 사본으로 복구하면 알림을 처음부터 다시 한다.
  - 주입 기록은 `historyDays`(기본 30, 0이면 모두 남김)가 지난 날을 하루 합계 사건 `day.inject`로 바꾼다. 하루에 여러 줄일 수 있고 읽는 쪽이 더한다. 지표를 켠 기간의 것은 180일까지, 배우는 정리가 아직 읽을 수 있는 것은 90일까지 남긴다.
  - 세션 표시는 마지막 활동이 그 기간을 넘긴 세션의 것만 지운다.
  - 이름 붙은 사본은 종류마다 최근 `snapshotKeep`(기본 3, 0이면 모두 남김)개와 30일 안의 것을 남긴다. 제품이 붙이는 이름과 정확히 같은 꼴만 지운다.
- 시험: `go test ./internal/memory -run 'Tidy|Retention|Prune'`, `go test ./internal/metrics ./internal/backup ./internal/i18n`, `go test ./internal/inject -run 'Notice|Diagnose|Why'`, `go test ./cmd/orbit-mem -run 'Tidy|Doctor|Stats'`

### T6 0.26.0 릴리스

- 역할: 진행자. 통합 리뷰는 orbit-code:reviewer
- 파일: `internal/version/version.go`, `plugin/.claude-plugin/plugin.json`, `.claude-plugin/marketplace.json`, `plugin/hooks/hooks.json`(생성물), `README.md`(버전 이력이 있는 곳)
- 끝 조건: `make release-check` 통과, 아래 업데이트 확인을 모두 통과, 릴리스가 공개되고 내려받은 파일의 체크섬이 맞는다.
- 업데이트 확인: 0.25.3이 쓰던 기억 DB의 사본과 임시 홈에서 새 버전으로 올린 뒤 본다. 하나라도 틀리면 내지 않는다.
  - 기억 수, 버전 이력, 출처, 원장의 줄 수가 올리기 전과 같다.
  - 저장, 고침, 대체를 되돌리면 전으로 돌아간다. 올리기 전의 변경도 되돌려진다.
  - 하루 합계로 바꾸기 전과 뒤에 `orbit-mem stats`의 값이 같다. 알림이 나가기 전에는 아무것도 지우지 않는다.
  - 압축한 사본과 압축하지 않은 옛 사본으로 각각 복구된다.
  - 0.25.3으로 되돌아가도 DB가 열리고 찾기가 된다.
- 릴리스 노트: 사용자에게 달라지는 동작만 쓴다. 저절로 지우는 기록과 그것을 끄거나 늘리는 법을 맨 앞에 둔다.

## 위험한 단계

| 단계 | 허용 | 근거 | 적용 |
| --- | --- | --- | --- |
| 작업 브랜치에 커밋 | 허용. 경로를 적고, 작성자 이메일은 GitHub의 noreply 주소 | 사용자 지시 | 모든 작업 |
| 푸시, PR, `main`에 머지 | 허용. 진행자만 | 사용자가 머지까지로 정함 | PR 1~3 |
| Go 모듈 내려받기 | 허용. `go.mod`에 적은 것만 | T1의 결정 | T1 |
| 버전 올리기, 태그와 GitHub 릴리스 | 허용. 진행자만, 아래 T6의 확인을 모두 통과한 뒤 | 사용자가 릴리스까지로 정함 | T6 |
| 설치된 실행 파일과 플러그인 바꾸기 | 금지 | 사용자 지시 | 전체 |
| 실제 기억 DB와 백업 폴더에 쓰기 | 금지. 측정과 시험은 사본과 임시 폴더로 | 사용자 지시 | 전체 |
| 구독 사용량이 드는 시험 | 금지 | 사용자 지시 | 전체 |

## 기본으로 정한 것

- 설계 문서의 검토에서 나온 고침은 이 계획의 결정 칸에 함께 반영한다.
- 이번 작업이 만든 결함은 등급과 상관없이 고치고, 원래 있던 결함은 보고에만 적는다.
