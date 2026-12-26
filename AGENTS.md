# orbit-mem

## 시험

- 가벼운 층: 한 프로세스 안에서 끝나는 시험과 형식·vet 검사다. 임시 파일은 써도 된다.
- 무거운 층: SQLite DB를 열거나, 하위 프로세스(`go build`, `git`)를 띄우거나, localhost 서버를 띄우는 시험이다. 이 시험은 맨 앞이나 그 시험이 부르는 도우미에서 `testtier.Heavy(t, "<경계>")`를 부른다. 그러면 `-short`에서 건너뛴다. 표지는 첫 무거운 호출보다 앞선 함수 맨 위 문장이어야 한다. 표지가 빠지면 `go test ./internal/testtier`(`TestHeavyCallsAreMarked`)가 실패한다. 이 검사는 이름으로 부르는 함수만 따라가고, 메서드·함수 값·`init`은 따라가지 않는다. 그런 길로 무거운 호출을 하는 시험에는 맨 앞에 직접 표지를 붙인다.
- 성능 층: `Benchmark*`다. 어떤 자동 명령에도 넣지 않는다.

### 때별 실행 명령

| 층 | 작업 중·작업 끝(마지막 수정 뒤) | 릴리스 전 | 사용자가 시킬 때만 |
| --- | --- | --- | --- |
| 가벼움 | `make test-affected PKG='<바뀐 패키지>' SHORT=1`. 빠르면 `make test-light` | `make release-check`에 들어 있다 | — |
| 무거움 | `make test-affected PKG='<바뀐 패키지>'`(바뀐 것이 닿는 패키지만). 바닥 패키지(`internal/memory`, `internal/sqlitedb`)는 거의 모두가 닿으니 `go test ./<패키지> -run '<이름>'`으로 좁힌다 | `make release-check`(`go test -count=1 ./...`, `scripts/install_test.sh` 포함) | `go test -count=1 ./...` |
| 성능 | 돌리지 않는다 | 돌리지 않는다 | `go test -run '^$' -bench . -benchmem ./internal/memory/` |

- PR 전에 마지막 수정 뒤 `make test-light`를 한 번 돈다. 그 작업이 확인해야 하는 무거운 시험은 위 표대로 돈다. 합치기 전 시험은 여기까지다. `main`을 받아 합쳤으면 `make fmt-check`, `go vet ./...`와 손으로 충돌을 푼 파일의 시험만(`go test ./<패키지> -run '<이름>'`) 다시 돈다.
- 무거운 층 전체는 기본으로 릴리스 전과 사용자가 시킬 때 돈다. 작업마다 돌리면 자원이 많이 든다.
- 그 작업이 확인해야 하는 DB·프로세스 시험은 작업 중에도 돈다. 예: 스키마를 바꾸면 `go test ./internal/memory -run '<이전 시험 이름>'`과 `go test ./internal/migrate`를 돈다.
- 시험 하나만 돌릴 때는 `go test ./internal/<패키지> -run '<이름>'`을 쓴다.
- `PKG`에는 패키지 경로를 여럿 줄 수 있다(`./internal/hook/...`도 된다). `scripts/affected.sh`가 그 패키지와, 그것을 import하는 패키지(시험 import 포함)를 고른다.

### 넓게 돌릴 경로

`scripts/affected.sh`는 import만 따른다. 아래 경로를 바꿨으면 오른쪽 범위를 작업 끝에 더 돈다.

| 바뀐 것 | 더 돌릴 범위 |
| --- | --- |
| `go.mod`, `go.sum`, `internal/sqlitedb/`, `internal/memory/store.go`·`schema*.go`, `internal/migrate/` | 모듈 전체가 닿는다. `make test-light`와, 그 변경을 확인하는 무거운 시험(`-run`으로 고른다)을 돈다. 무거운 전체는 사용자에게 묻거나, 릴리스 전 검사로 미룬다고 보고한다 |
| `contract/host/v1/` | `PKG='./contract ./cmd/orbit-mem ./internal/hook/...'` |
| `internal/memplugin/source/`, 판 파일(`internal/version/version.go`, `plugin/.claude-plugin/plugin.json`, `.claude-plugin/marketplace.json`) | `go run ./cmd/orbit-mem plugin build --repo .` 뒤 `PKG=./internal/memplugin`, `scripts/release.sh --check-versions` |
| `internal/i18n/locales/` | `PKG=./internal/i18n` |
| 패키지의 `testdata/`, `cmd/orbit-mem/testmain_test.go` | 그 패키지(`PKG=./<패키지>`) |
| `scripts/install.sh`, `scripts/release.sh` | `sh scripts/install_test.sh` |
| `scripts/affected.sh` | `sh scripts/affected_test.sh` |
| `scripts/pack/` | `sh scripts/pack/build_test.sh` |
