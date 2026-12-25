package main

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
)

// roomyHost gives the operations of the host contract a minute, so a test that is not about their limits does not
// fail on a busy computer.
func roomyHost(t *testing.T) {
	t.Helper()
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.HostTimeouts = map[string]string{}
	for op := range config.DefaultHostTimeouts() {
		cfg.HostTimeouts[op] = "1m"
	}
	if err := config.Save(paths().Config(), cfg); err != nil {
		t.Fatal(err)
	}
}

// 확장팩이 없으면 저장, 검색, 훅, 세션 시작, 기억을 바꾸는 명령을 돌려도 ORBIT_HOME에 확장팩의 파일이 생기지 않는다.
// 목록은 확장팩을 잇기 전의 판에서 같은 순서로 돌려 잰 것이다.
func TestPack_확장팩이_없으면_홈의_파일_목록이_그대로다(t *testing.T) {
	h := home(t)
	roomyHost(t)
	started := [][]string{}
	old := startBackground
	startBackground = func(args ...string) error { started = append(started, args); return nil }
	t.Cleanup(func() { startBackground = old })

	step := func(stdin string, args ...string) string {
		t.Helper()
		out, errOut, code := run(t, stdin, args...)
		if code != 0 {
			t.Fatalf("%v: %d %s", args, code, errOut)
		}
		return out
	}
	step(startInput, "hook", "session-start", "--host", "claude")
	step(`{"kind":"fact","title":"계약 해지 절차","appliesTo":"user","source":{"kind":"session","ref":"x"}}`, "tool", "memory_save", "--host", "claude", "--session", "s-1", "--cwd", h)
	step("", "search", "계약 해지")
	recalled := step(`{"cwd":"/tmp","hook_event_name":"UserPromptSubmit","session_id":"s-1","prompt":"계약 해지 절차를 알려줘"}`, "hook", "prompt", "--host", "claude")
	if !strings.Contains(recalled, "계약 해지 절차") {
		t.Fatalf("요청 훅이 기억을 보이지 않았다: %q", recalled)
	}
	step("", "tidy", "auto")
	step(strings.Replace(startInput, "s-1", "s-2", 1), "hook", "session-start", "--host", "claude")

	files := []string{}
	if err := filepath.WalkDir(h, func(path string, d fs.DirEntry, err error) error {
		if err == nil && path != h {
			rel, _ := filepath.Rel(h, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"config.json", "logs", "logs/tidy.log", "memory.db"}; !slices.Equal(files, want) {
		t.Errorf("files %q, want %q", files, want)
	}
	for _, args := range started {
		if args[0] == "pack" {
			t.Errorf("확장팩이 없는데 채우기를 띄웠다: %v", args)
		}
	}
}
