package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// oldInstallConfig is a settings file as an older install wrote it: every key, autoMode false, and a key
// this version does not know (another tool's setting), which the migration must keep as it was.
const oldInstallConfig = `{
  "autoBackup": true,
  "autoMode": false,
  "language": "ko",
  "recallMinScore": 0.42,
  "work": "off"
}
`

var migrateNow = time.Date(2026, 12, 11, 9, 30, 0, 0, time.Local)

// writeConfig writes the settings file of the test home and returns its path.
func writeConfig(t *testing.T, h, body string) string {
	t.Helper()
	p := filepath.Join(h, "config.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// fileKeys reads the settings file as raw JSON values per key.
func fileKeys(t *testing.T, p string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	out := map[string]string{}
	for k, v := range m {
		out[k] = string(v)
	}
	return out
}

// backups lists the copies the migration left beside the settings file.
func backups(t *testing.T, h string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(h, "config.json.bak-*"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// 요구 A-2: 옛 설치의 "autoMode": false는 처음 한 번만 true로 바뀌고, 바꾸기 전 파일 사본과 옮김 표시가 남으며,
// 다른 키는 그대로다. 두 번째 실행은 아무것도 바꾸지 않는다.
func TestMigrateAutoMode_옛_설치의_false는_한_번만_켜고_사본과_표시를_남긴다(t *testing.T) {
	h := home(t)
	p := writeConfig(t, h, oldInstallConfig)
	s := seed(t)

	backup, err := migrateAutoMode(s, p, migrateNow)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(h, "config.json.bak-20261211"); backup != want {
		t.Fatalf("사본 = %q, 원하는 것 %q", backup, want)
	}
	if b, _ := os.ReadFile(backup); string(b) != oldInstallConfig {
		t.Fatalf("사본이 바꾸기 전 파일과 다르다:\n%s", b)
	}
	got := fileKeys(t, p)
	want := map[string]string{"autoBackup": "true", "autoMode": "true", "language": `"ko"`, "recallMinScore": "0.42", "work": `"off"`}
	if len(got) != len(want) {
		t.Fatalf("키 = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %s, 원하는 것 %s", k, got[k], v)
		}
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("권한 = %v %v", fi.Mode(), err)
		}
	}
	if cfg, err := config.Load(p); err != nil || !cfg.AutoMode {
		t.Fatalf("읽은 설정 = %v %v", cfg.AutoMode, err)
	}
	if v := s.Meta(metaAutoModeMigrated); v != autoModeMigratedDone {
		t.Fatalf("옮김 표시 = %q", v)
	}
	if left, _ := filepath.Glob(filepath.Join(h, ".config.json.*")); len(left) != 0 {
		t.Fatalf("임시 파일이 남았다 %v", left)
	}

	// 다시 부르면(다음 시작) 아무것도 바꾸지 않는다: 그 사이 파일이 다시 false가 돼도 그대로다.
	writeConfig(t, h, oldInstallConfig)
	backup, err = migrateAutoMode(s, p, migrateNow.Add(24*time.Hour))
	if err != nil || backup != "" {
		t.Fatalf("두 번째 = %q %v", backup, err)
	}
	if b, _ := os.ReadFile(p); string(b) != oldInstallConfig {
		t.Fatalf("두 번째 실행이 파일을 바꿨다:\n%s", b)
	}
	if n := backups(t, h); len(n) != 1 {
		t.Fatalf("사본 = %v", n)
	}
}

// 요구 A-2: 옮긴 뒤 사용자가 config set autoMode false로 끄면 다음 시작(install·옮김)에도 그대로다.
func TestMigrateAutoMode_옮긴_뒤_사용자가_끄면_다시_켜지_않는다(t *testing.T) {
	h := home(t)
	p := writeConfig(t, h, oldInstallConfig)
	s := seed(t)
	if _, err := migrateAutoMode(s, p, migrateNow); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := run(t, "", "config", "set", "autoMode", "false"); code != 0 {
		t.Fatalf("config set: %s", errOut)
	}
	if backup, err := migrateAutoMode(s, p, migrateNow); err != nil || backup != "" {
		t.Fatalf("다시 옮겼다 %q %v", backup, err)
	}
	if out, errOut, code := run(t, "", "install", "--no-hosts", "--bin-dir", t.TempDir()); code != 0 {
		t.Fatalf("install: %d %s %s", code, out, errOut)
	}
	if cfg, err := config.Load(p); err != nil || cfg.AutoMode {
		t.Fatalf("사용자가 끈 값이 바뀌었다: %v %v", cfg.AutoMode, err)
	}
}

// 요구 A-1·A-2: 새 설치(설정 파일 없음, 또는 이미 켬)는 설정 파일을 바꾸지 않고 표시만 남긴다. 표시를 파일 값과 무관하게
// 먼저 남기므로, 그 뒤 사용자가 config set autoMode false로 끄면 다음 시작에 다시 켜지 않는다(이 순서를 막는 시험).
func TestMigrateAutoMode_새_설치는_파일을_바꾸지_않고_표시만_남겨_뒤에_끈_값을_지킨다(t *testing.T) {
	h := home(t)
	p := filepath.Join(h, "config.json")
	s := seed(t)
	if backup, err := migrateAutoMode(s, p, migrateNow); err != nil || backup != "" {
		t.Fatalf("파일 없음 = %q %v", backup, err)
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("파일이 생겼다: %v", err)
	}
	if s.Meta(metaAutoModeMigrated) != autoModeMigratedDone {
		t.Fatal("새 설치에 표시가 없다")
	}
	if cfg, err := config.Load(p); err != nil || !cfg.AutoMode {
		t.Fatalf("파일 없는 기본 = %v %v", cfg.AutoMode, err)
	}
	if _, errOut, code := run(t, "", "config", "set", "autoMode", "false"); code != 0 {
		t.Fatalf("config set: %s", errOut)
	}
	if backup, err := migrateAutoMode(s, p, migrateNow); err != nil || backup != "" {
		t.Fatalf("끈 뒤 = %q %v", backup, err)
	}
	if cfg, err := config.Load(p); err != nil || cfg.AutoMode {
		t.Fatalf("사용자가 끈 값이 바뀌었다: %v %v", cfg.AutoMode, err)
	}
	if n := backups(t, h); len(n) != 0 {
		t.Fatalf("사본 = %v", n)
	}

	// 이미 켬인 파일: 바이트 하나 바꾸지 않는다.
	h2 := home(t)
	on := "{\n  \"autoMode\": true,\n  \"inject\": \"full\"\n}\n"
	p2 := writeConfig(t, h2, on)
	s2 := seed(t)
	if backup, err := migrateAutoMode(s2, p2, migrateNow); err != nil || backup != "" {
		t.Fatalf("이미 켬 = %q %v", backup, err)
	}
	if b, _ := os.ReadFile(p2); string(b) != on || len(backups(t, h2)) != 0 || s2.Meta(metaAutoModeMigrated) != autoModeMigratedDone {
		t.Fatalf("이미 켬인 파일이 바뀌었거나 표시가 없다:\n%s", b)
	}

	// autoMode 키가 없는 옛 파일(자동 모드 전 버전이 쓴 것): 켬으로 읽고 파일은 그대로다.
	h3 := home(t)
	noKey := "{\n  \"inject\": \"full\"\n}\n"
	p3 := writeConfig(t, h3, noKey)
	s3 := seed(t)
	if backup, err := migrateAutoMode(s3, p3, migrateNow); err != nil || backup != "" {
		t.Fatalf("키 없음 = %q %v", backup, err)
	}
	if b, _ := os.ReadFile(p3); string(b) != noKey {
		t.Fatalf("키 없는 파일이 바뀌었다:\n%s", b)
	}
	if cfg, err := config.Load(p3); err != nil || !cfg.AutoMode {
		t.Fatalf("키 없는 파일 = %v %v", cfg.AutoMode, err)
	}
}

// 실패 경로: 파일을 쓰지 못하면 설정 파일은 그대로이고 표시를 풀어 다음 시작에 다시 시도한다. 다시 시도는 성공한다.
func TestMigrateAutoMode_파일을_쓰지_못하면_표시를_풀어_다음에_다시_시도한다(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("폴더 쓰기 권한으로 쓰기 실패를 만든다")
	}
	h := home(t)
	s := seed(t) // DB를 먼저 만든다(폴더를 막은 뒤에도 열린 DB에는 쓴다)
	p := writeConfig(t, h, oldInstallConfig)
	if err := os.Chmod(h, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(h, 0o700) })
	backup, err := migrateAutoMode(s, p, migrateNow)
	if err == nil {
		t.Fatalf("쓰지 못했는데 성공했다 %q", backup)
	}
	if b, _ := os.ReadFile(p); string(b) != oldInstallConfig {
		t.Fatalf("실패한 옮김이 파일을 바꿨다:\n%s", b)
	}
	if v := s.Meta(metaAutoModeMigrated); v == autoModeMigratedDone {
		t.Fatal("실패했는데 표시가 남았다")
	}
	if err := os.Chmod(h, 0o700); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(h, ".config.json.*")); len(left) != 0 {
		t.Fatalf("임시 파일이 남았다 %v", left)
	}
	backup, err = migrateAutoMode(s, p, migrateNow)
	if err != nil || backup == "" {
		t.Fatalf("다시 시도 = %q %v", backup, err)
	}
	if cfg, err := config.Load(p); err != nil || !cfg.AutoMode {
		t.Fatalf("다시 시도 뒤 = %v %v", cfg.AutoMode, err)
	}
}

// 실패 경로: 읽히지 않는 설정 파일(깨진 JSON, 참·거짓이 아닌 autoMode)은 건드리지 않고 표시를 풀어 둔다. 사람이 고친
// 뒤의 시작에서 다시 시도한다.
func TestMigrateAutoMode_읽히지_않는_설정_파일은_건드리지_않고_다시_시도한다(t *testing.T) {
	h := home(t)
	s := seed(t)
	for _, broken := range []string{`{"autoMode": false,`, `{"autoMode": "no"}`} {
		p := writeConfig(t, h, broken)
		if _, err := migrateAutoMode(s, p, migrateNow); err == nil {
			t.Fatalf("%s: 오류가 없다", broken)
		}
		if b, _ := os.ReadFile(p); string(b) != broken {
			t.Fatalf("%s: 파일이 바뀌었다 %s", broken, b)
		}
		if s.Meta(metaAutoModeMigrated) == autoModeMigratedDone || len(backups(t, h)) != 0 {
			t.Fatalf("%s: 표시나 사본이 남았다", broken)
		}
	}
	p := writeConfig(t, h, oldInstallConfig)
	if backup, err := migrateAutoMode(s, p, migrateNow); err != nil || backup == "" {
		t.Fatalf("고친 뒤 = %q %v", backup, err)
	}
}

// 같은 날 사본 이름이 이미 있으면 덮지 않고 다른 이름으로 남긴다(앞선 사본을 잃지 않는다).
func TestMigrateAutoMode_같은_이름의_사본이_있으면_덮지_않는다(t *testing.T) {
	h := home(t)
	s := seed(t)
	p := writeConfig(t, h, oldInstallConfig)
	first := filepath.Join(h, "config.json.bak-20261211")
	if err := os.WriteFile(first, []byte("앞선 사본"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup, err := migrateAutoMode(s, p, migrateNow)
	if err != nil || backup == "" || backup == first {
		t.Fatalf("사본 = %q %v", backup, err)
	}
	if b, _ := os.ReadFile(first); string(b) != "앞선 사본" {
		t.Fatalf("앞선 사본을 덮었다: %s", b)
	}
	if b, _ := os.ReadFile(backup); string(b) != oldInstallConfig {
		t.Fatalf("새 사본 = %s", b)
	}
}

// 동시 시작: 여러 프로세스(저장소 연결을 따로 연 것)가 함께 옮겨도 파일을 고치는 것은 선점한 하나뿐이고 사본도 하나다.
// 한 번 통과로는 경쟁이 일어났다고 할 수 없어 집을 새로 만들며 여러 번 돌린다.
func TestMigrateAutoMode_동시에_시작해도_한_프로세스만_파일을_고친다(t *testing.T) {
	const rounds, procs = 15, 8
	for r := 0; r < rounds; r++ {
		h := home(t)
		p := writeConfig(t, h, oldInstallConfig)
		db := filepath.Join(h, "memory.db")
		stores := make([]*memory.Store, procs)
		for i := range stores {
			s, err := memory.Open(db)
			if err != nil {
				t.Fatal(err)
			}
			stores[i] = s
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		results := make([]string, procs)
		errs := make([]error, procs)
		for i := range stores {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				results[i], errs[i] = migrateAutoMode(stores[i], p, migrateNow)
			}(i)
		}
		close(start)
		wg.Wait()
		won := 0
		for i := range stores {
			stores[i].Close()
			if errs[i] != nil {
				t.Fatalf("회차 %d 프로세스 %d: %v", r, i, errs[i])
			}
			if results[i] != "" {
				won++
			}
		}
		if won != 1 {
			t.Fatalf("회차 %d: 파일을 고친 프로세스 %d개", r, won)
		}
		if n := backups(t, h); len(n) != 1 {
			t.Fatalf("회차 %d: 사본 %v", r, n)
		}
		if got := fileKeys(t, p)["autoMode"]; got != "true" {
			t.Fatalf("회차 %d: autoMode = %s", r, got)
		}
	}
}

// 조립: install 끝이 옮긴다. 옛 설치(DB와 "autoMode": false 파일)는 켜지고 사본이 남으며, 다시 돌린 install은 아무것도
// 바꾸지 않는다. 새 설치는 켬을 파일에 적고 사본을 남기지 않는다. 미리 보기(--dry-run)는 옮기지 않는다.
func TestInstall_끝에_자동_모드를_한_번_옮긴다(t *testing.T) {
	f := newFakePC(t)
	p := writeConfig(t, f.home, oldInstallConfig)
	s := seed(t) // 옛 버전이 만든 DB(옮김 표시 없음)
	if _, errOut, code := run(t, "", "install", "--dry-run", "--no-hosts", "--bin-dir", t.TempDir()); code != 0 {
		t.Fatalf("dry-run: %s", errOut)
	}
	if b, _ := os.ReadFile(p); string(b) != oldInstallConfig || s.Meta(metaAutoModeMigrated) != "" {
		t.Fatalf("미리 보기가 옮겼다:\n%s", b)
	}
	out, errOut, code := run(t, "", "install", "--no-hosts", "--bin-dir", t.TempDir())
	if code != 0 {
		t.Fatalf("install: %d %s %s", code, out, errOut)
	}
	cfg, err := config.Load(p)
	if err != nil || !cfg.AutoMode {
		t.Fatalf("install 뒤 = %v %v", cfg.AutoMode, err)
	}
	bk := backups(t, f.home)
	if len(bk) != 1 || !strings.Contains(out, bk[0]) {
		t.Fatalf("사본 %v가 출력에 없다:\n%s", bk, out)
	}
	if fileKeys(t, p)["work"] != `"off"` {
		t.Fatal("모르는 키가 사라졌다")
	}
	before, _ := os.ReadFile(p)
	if _, errOut, code := run(t, "", "install", "--no-hosts", "--bin-dir", t.TempDir()); code != 0 {
		t.Fatalf("다시 install: %s", errOut)
	}
	if after, _ := os.ReadFile(p); !bytes.Equal(before, after) || len(backups(t, f.home)) != 1 {
		t.Fatalf("다시 돌린 install이 바꿨다:\n%s", after)
	}

	h2 := home(t)
	if _, errOut, code := run(t, "", "install", "--no-hosts", "--bin-dir", t.TempDir()); code != 0 {
		t.Fatalf("새 설치: %s", errOut)
	}
	if got := fileKeys(t, filepath.Join(h2, "config.json"))["autoMode"]; got != "true" || len(backups(t, h2)) != 0 {
		t.Fatalf("새 설치 autoMode = %s, 사본 %v", got, backups(t, h2))
	}
	s2, err := memory.Open(filepath.Join(h2, "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.Meta(metaAutoModeMigrated) != autoModeMigratedDone {
		t.Fatal("새 설치에 표시가 없다")
	}
}

// 세션 시작 훅은 읽기 열기라 옮기지 않는다(계획 T5): 파일도 표시도 그대로다.
func TestHook_세션_시작은_자동_모드를_옮기지_않는다(t *testing.T) {
	h := home(t)
	p := writeConfig(t, h, oldInstallConfig)
	s := seed(t)
	if _, _, code := run(t, `{"cwd":"/tmp","session_id":"sess-m","hook_event_name":"SessionStart"}`, "hook", "session-start", "--host", "claude"); code != 0 {
		t.Fatal(code)
	}
	if b, _ := os.ReadFile(p); string(b) != oldInstallConfig || s.Meta(metaAutoModeMigrated) != "" {
		t.Fatalf("세션 시작 훅이 옮겼다:\n%s", b)
	}
}

// 조립: MCP 서버가 뜰 때 옮긴다(실제 실행 파일을 stdio로 띄운다). 옮긴 뒤에도 도구 호출은 정상이다.
func TestMCP_시작할_때_자동_모드를_한_번_옮긴다(t *testing.T) {
	h := home(t)
	p := writeConfig(t, h, oldInstallConfig)
	bin := filepath.Join(t.TempDir(), "orbit-mem")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	cmd := exec.Command(bin, "mcp")
	cmd.Env = append(os.Environ(), "ORBIT_HOME="+h)
	ctx := context.Background()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "memory_find", Arguments: map[string]any{"query": "아무거나"}}); err != nil || res.IsError {
		t.Fatalf("find: %v %+v", err, res)
	}
	if cfg, err := config.Load(p); err != nil || !cfg.AutoMode {
		t.Fatalf("MCP 시작 뒤 = %v %v", cfg.AutoMode, err)
	}
	if len(backups(t, h)) != 1 {
		t.Fatalf("사본 = %v", backups(t, h))
	}
}
