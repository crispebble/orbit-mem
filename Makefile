# 시험 명령. 어느 층을 언제 돌리는지는 AGENTS.md 「시험」. 성능 시험(Benchmark)은 어느 목표에도 넣지 않는다.
# 지웠지만 아직 색인에 있는 파일은 뺀다(gofmt가 오류만 내고 통과하지 않게).
GOFILES = $(wildcard $(shell git ls-files --cached --others --exclude-standard '*.go'))

.PHONY: fmt-check test-light test-affected release-check

fmt-check:
	@out=$$(gofmt -l $(GOFILES)); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

# 가벼운 층 전체: 형식·vet·-short 시험. DB·하위 프로세스·localhost 서버를 쓰는 시험(testtier.Heavy)은 건너뛴다.
test-light: fmt-check
	go vet ./...
	go test -short ./...

# 영향 범위: PKG의 패키지와 그것을 쓰는 패키지. SHORT=1이면 그 가운데 가벼운 시험만.
test-affected:
	@test -n "$(PKG)" || { echo "usage: make test-affected PKG='./internal/memory ./internal/host' [SHORT=1]" >&2; exit 2; }
	go vet ./...
	go test $(if $(filter 1,$(SHORT)),-short) $$(sh scripts/affected.sh $(PKG))

# 릴리스 전: 형식·vet·무거운 층 전체(캐시 없이)·스크립트 시험·판 일치.
# internal/memory와 internal/cloud가 함께 돌면 Go의 기본 제한(패키지마다 10분)을 넘을 수 있어 30분으로 둔다.
release-check: fmt-check
	go vet ./...
	go test -count=1 -timeout 30m ./...
	sh scripts/affected_test.sh
	sh scripts/install_test.sh
	sh scripts/start_test.sh
	sh scripts/pack/build_test.sh
	scripts/release.sh --check-versions
