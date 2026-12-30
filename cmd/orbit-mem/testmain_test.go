package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/pack/manifest"
)

func TestMain(m *testing.M) {
	// 시험용 확장팩 폴더에 실행기의 이름으로 놓인 이 바이너리다(pack_wiring_test.go).
	if strings.HasPrefix(filepath.Base(os.Args[0]), manifest.EncoderFile) {
		os.Exit(packEncoder(os.Args[1:]))
	}
	// 훅이 뒤에서 띄우는 프로세스(backup auto·tidy auto)는 기본이 가짜다: 시험 바이너리를 다시 띄우지 않는다.
	startBackground = func(args ...string) error { return nil }
	// 어떤 시험도 이 컴퓨터의 브라우저를 열지 않는다.
	openBrowser = func(string) error { return errors.New("no browser in a test") }
	// 새 판 확인(세션 시작 훅)이 시험 중 실제 GitHub로 나가지 않는다. 연결이 바로 거절되는 주소로 둔다.
	os.Setenv("ORBIT_MEM_BASE_URL", "http://127.0.0.1:1")
	// 시험이 t.Setenv를 되돌린 뒤 남은 고루틴이 이 컴퓨터의 실제 기억 DB를 열지 못하게 임시 홈을 건다.
	// 각 시험의 t.Setenv가 이보다 앞선다.
	tmp, err := os.MkdirTemp("", "orbit-mem-test-home-")
	if err != nil {
		panic(err)
	}
	os.Setenv("ORBIT_HOME", tmp)
	// 시험을 에이전트의 셸에서 돌려도 forget이 「사람 터미널」로 읽히게 에이전트 셸 표시를 지운다(agentShell을 보는 시험은 따로 건다).
	for _, k := range []string{"CLAUDECODE", "AI_AGENT", "CODEX_THREAD_ID"} {
		os.Unsetenv(k)
	}
	code := m.Run()
	// -short는 가벼운 층만 돈다. 표지(testtier.Heavy) 없는 시험이 명령을 불러 이 공용 홈에 DB를 만들었으면 실패한다.
	if _, err := os.Stat(filepath.Join(tmp, "memory.db")); err == nil && testing.Short() && code == 0 {
		fmt.Fprintln(os.Stderr, "-short: a test without testtier.Heavy opened the database in the shared $ORBIT_HOME")
		code = 1
	}
	os.RemoveAll(tmp)
	os.Exit(code)
}
