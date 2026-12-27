package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// fakeBackground records the background runs a test asks for instead of starting a process.
func fakeBackground(t *testing.T, fail error) *[][]string {
	t.Helper()
	var mu sync.Mutex
	calls := &[][]string{}
	old := startBackground
	startBackground = func(args ...string) error {
		if len(args) > 0 && (args[0] == "update" || args[0] == "tidy") { // 새 판 확인 갱신·하루 정리는 사본과 상관없다
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		*calls = append(*calls, args)
		return fail
	}
	t.Cleanup(func() { startBackground = old })
	return calls
}

// dailyCopy makes a copy whose file time is age ago. A copy under 24 hours old is
// today's copy, so its name carries today's date even just after midnight (when
// age ago was yesterday); an older copy is named for the day it was made.
func dailyCopy(t *testing.T, h string, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(h, "backups")
	os.MkdirAll(dir, 0o700)
	now := time.Now()
	at := now.Add(-age)
	named := at
	if age < 24*time.Hour {
		named = now
	}
	p := filepath.Join(dir, "memory-"+named.Local().Format("20060102")+".sqlite")
	os.WriteFile(p, []byte("x"), 0o600)
	os.Chtimes(p, at, at)
	return p
}

// seedRule makes the session-start hook give a context (an empty DB gives none).
func seedRule(t *testing.T) *memory.Store {
	t.Helper()
	s := seed(t)
	pinSave(t, s, memory.SaveInput{Kind: "rule", Title: "답은 존댓말", Body: "반말 금지", Source: memory.Source{Kind: "quote", Excerpt: "존댓말로"}})
	return s
}

const startInput = `{"cwd":"/tmp","hook_event_name":"SessionStart","source":"startup","session_id":"s-1"}`

func hookContext(t *testing.T, out string) string {
	t.Helper()
	var v struct {
		HookSpecificOutput struct{ HookEventName, AdditionalContext string }
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.HookSpecificOutput.HookEventName != "SessionStart" {
		t.Fatalf("hook output = %q %v", out, err)
	}
	return v.HookSpecificOutput.AdditionalContext
}

// 끝난 기준: 세션 시작 훅은 마지막 사본이 24시간보다 오래됐으면 사본을 뒤에서(별도 프로세스) 만들게 하고, 문맥은 그대로 낸다.
func TestHook_세션_시작은_마지막_사본이_24시간보다_오래됐으면_뒤에서_만든다(t *testing.T) {
	h := home(t)
	seedRule(t)
	calls := fakeBackground(t, nil)
	dailyCopy(t, h, 25*time.Hour)
	out, _, code := run(t, startInput, "hook", "session-start", "--host", "claude")
	if code != 0 || !strings.Contains(hookContext(t, out), "답은 존댓말") {
		t.Fatalf("code %d out %q", code, out)
	}
	if fmt.Sprint(*calls) != "[[backup auto]]" {
		t.Fatalf("background = %v", *calls)
	}
}

func TestHook_세션_시작은_사본이_없어도_뒤에서_만든다(t *testing.T) {
	home(t)
	seed(t)
	calls := fakeBackground(t, nil)
	if _, _, code := run(t, startInput, "hook", "session-start", "--host", "codex"); code != 0 {
		t.Fatal(code)
	}
	if fmt.Sprint(*calls) != "[[backup auto]]" {
		t.Fatalf("background = %v", *calls)
	}
}

func TestHook_24시간_안의_사본이_있으면_아무것도_띄우지_않는다(t *testing.T) {
	h := home(t)
	seed(t)
	calls := fakeBackground(t, nil)
	dailyCopy(t, h, 23*time.Hour)
	if _, _, code := run(t, startInput, "hook", "session-start", "--host", "claude"); code != 0 {
		t.Fatal(code)
	}
	if len(*calls) != 0 {
		t.Fatalf("background = %v", *calls)
	}
}

func TestHook_요청과_세션_끝_훅은_사본을_만들지_않는다(t *testing.T) {
	home(t)
	seed(t)
	calls := fakeBackground(t, nil)
	run(t, `{"cwd":"/tmp","prompt":"배포 규칙이 뭐였지","session_id":"s-1"}`, "hook", "prompt", "--host", "claude")
	run(t, `{"cwd":"/tmp","session_id":"s-1"}`, "hook", "session-end", "--host", "claude")
	if len(*calls) != 0 {
		t.Fatalf("background = %v", *calls)
	}
}

// 끝난 기준: 설정 키(autoBackup)로 끌 수 있다. 기본은 켜짐.
func TestHook_autoBackup을_끄면_띄우지_않는다(t *testing.T) {
	home(t)
	seed(t)
	calls := fakeBackground(t, nil)
	if _, errOut, code := run(t, "", "config", "set", "autoBackup", "false"); code != 0 {
		t.Fatalf("config set: %d %s", code, errOut)
	}
	run(t, startInput, "hook", "session-start", "--host", "claude")
	if len(*calls) != 0 {
		t.Fatalf("background = %v", *calls)
	}
	if _, _, code := run(t, "", "config", "set", "autoBackup", "true"); code != 0 {
		t.Fatal(code)
	}
	run(t, startInput, "hook", "session-start", "--host", "claude")
	if len(*calls) != 1 {
		t.Fatalf("background after on = %v", *calls)
	}
}

// 끝난 기준: 실패해도 훅은 종료 0이고 문맥을 낸다.
func TestHook_뒤에서_띄우기가_실패해도_종료_0이고_문맥을_낸다(t *testing.T) {
	home(t)
	seedRule(t)
	fakeBackground(t, errors.New("fork failed"))
	out, _, code := run(t, startInput, "hook", "session-start", "--host", "claude")
	if code != 0 {
		t.Fatal(code)
	}
	hookContext(t, out)
}

func TestHook_백업_폴더_자리에_파일이_있어도_종료_0(t *testing.T) {
	h := home(t)
	seedRule(t)
	fakeBackground(t, nil)
	os.WriteFile(filepath.Join(h, "backups"), []byte("x"), 0o600)
	out, _, code := run(t, startInput, "hook", "session-start", "--host", "claude")
	if code != 0 {
		t.Fatal(code)
	}
	hookContext(t, out)
}

// backup auto는 뒤에서 도는 쪽: 24시간 안이면 아무것도 하지 않고, 오래됐으면 만들고 보관 개수를 지킨다.
func TestBackupAuto_24시간_규칙을_따른다(t *testing.T) {
	h := home(t)
	seed(t)
	fresh := dailyCopy(t, h, time.Hour)
	if _, errOut, code := run(t, "", "backup", "auto"); code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	if l, _ := backup.List(filepath.Join(h, "backups")); len(l) != 1 {
		t.Fatalf("copies = %+v", l)
	}
	os.Remove(fresh)
	dailyCopy(t, h, 30*time.Hour)
	if _, errOut, code := run(t, "", "backup", "auto"); code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	last, ok := backup.Last(filepath.Join(h, "backups"), backup.PrefixMemory)
	if !ok || time.Since(last.At) > time.Minute {
		t.Fatalf("last = %+v", last)
	}
	if _, err := copyInfo(last.Path); err != nil {
		t.Fatal(err)
	}
}

func TestBackupAuto_설치_전이면_DB를_만들지_않는다(t *testing.T) {
	h := home(t)
	if _, _, code := run(t, "", "backup", "auto"); code != 0 {
		t.Fatal(code)
	}
	if _, err := os.Stat(filepath.Join(h, "memory.db")); !os.IsNotExist(err) {
		t.Fatalf("memory.db made: %v", err)
	}
}

func TestBackupAuto_실패는_logs에_남기고_종료_0(t *testing.T) {
	h := home(t)
	seed(t)
	os.WriteFile(filepath.Join(h, "backups"), []byte("x"), 0o600)
	if _, _, code := run(t, "", "backup", "auto"); code != 0 {
		t.Fatal(code)
	}
	b, err := os.ReadFile(filepath.Join(h, "logs", "backup.log"))
	if err != nil || len(b) == 0 {
		t.Fatalf("log: %v %q", err, b)
	}
}

// 끝난 기준: orbit-mem backup 하나로 만들기·목록·상태·복구.
func TestBackup_만들기는_24시간_안이어도_만든다(t *testing.T) {
	h := home(t)
	seed(t)
	old := dailyCopy(t, h, time.Hour)
	out, errOut, code := run(t, "", "backup")
	made := old + backup.PackedExt
	if code != 0 || out != "Backed up: "+made+"\n" || errOut != "" {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if _, err := copyInfo(made); err != nil {
		t.Fatalf("today's copy must be rewritten as a real DB: %v", err)
	}
	if l, _ := backup.List(filepath.Join(h, "backups")); len(l) != 1 {
		t.Fatalf("the old form of today's copy stays: %+v", l)
	}
}

// 압축하지 못한 까닭은 사람에게는 말하고, 뒤에서 도는 실행은 logs/backup.log에 적는다. 둘 다 사본은 만든 것이다.
func TestBackup_압축하지_못하면_까닭을_말하고_사본은_남는다(t *testing.T) {
	h := home(t)
	s := seed(t)
	s.Save(memory.SaveInput{Kind: "fact", Title: "a", Source: memory.Source{Kind: "quote", Excerpt: "a"}})
	plain := filepath.Join(h, "backups", backup.DailyName(time.Now()))
	os.MkdirAll(plain+backup.PackedExt, 0o700) // 압축한 사본이 이름을 얻지 못하게 한다
	whole := func() {
		t.Helper()
		if info, err := copyInfo(plain); err != nil || info.Memories != 1 {
			t.Fatalf("copy = %+v %v", info, err)
		}
	}
	out, errOut, code := run(t, "", "backup")
	if code != 0 || !strings.Contains(out, plain) || !strings.Contains(errOut, "The copy is not compressed: ") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	whole()
	os.Remove(plain)
	if _, errOut, code := run(t, "", "backup", "auto"); code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	whole()
	if b, _ := os.ReadFile(filepath.Join(h, "logs", "backup.log")); !strings.Contains(string(b), "made "+plain+" not compressed: ") || strings.Count(string(b), "\n") != 1 {
		t.Fatalf("log = %q", b)
	}
}

func TestBackup_목록과_상태(t *testing.T) {
	h := home(t)
	seed(t)
	dailyCopy(t, h, 26*time.Hour)
	if _, _, code := run(t, "", "backup"); code != 0 {
		t.Fatal(code)
	}
	os.WriteFile(filepath.Join(h, "backups", "notes.txt"), []byte("x"), 0o600)
	// 앞 실행이 한 날에 두 꼴을 남겼어도 목록은 파일을, 상태의 개수는 보관하는 날수를 보인다.
	yesterday := filepath.Join(h, "backups", backup.DailyName(time.Now().Add(-26*time.Hour)))
	if err := backup.Pack(yesterday, yesterday+backup.PackedExt); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-26 * time.Hour)
	os.Chtimes(yesterday+backup.PackedExt, at, at)
	out, errOut, code := run(t, "", "backup", "list", "--json")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	var list struct {
		Dir    string
		Copies []struct {
			Name, Kind, Path, At string
			Size                 int64
		}
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil || list.Dir != filepath.Join(h, "backups") || len(list.Copies) != 3 ||
		list.Copies[0].Kind != "memory" || list.Copies[0].At == "" {
		t.Fatalf("list = %s %v", out, err)
	}
	out, errOut, code = run(t, "", "backup", "status", "--json")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	var st struct {
		Dir        string
		Auto       bool
		Keep       int
		Count      int
		Last       string
		LastAt     string
		Due        bool
		NextAfter  string
		Interval   string
		LastPath   string
		Snapshots  int
		WorkCopies int
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil || !st.Auto || st.Keep != 14 || st.Count != 2 || st.Due || st.LastAt == "" || st.NextAfter == "" ||
		st.Last != backup.DailyName(time.Now())+backup.PackedExt {
		t.Fatalf("status = %s %v", out, err)
	}
	// 사람이 읽는 출력
	onTerminal(t)
	out, _, code = run(t, "", "backup", "status")
	if code != 0 || !strings.Contains(out, st.Last) || !strings.Contains(out, "14") {
		t.Fatalf("status text = %q", out)
	}
	out, _, code = run(t, "", "backup", "list")
	if code != 0 || !strings.Contains(out, st.Last) || strings.Contains(out, "notes.txt") {
		t.Fatalf("list text = %q", out)
	}
}

func liveTitles(t *testing.T, h string) string {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	db, err := sql.Open("sqlite", sqlitedb.FileURI(filepath.Join(h, "memory.db"))+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT title FROM memories ORDER BY title`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		rows.Scan(&s)
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

// 끝난 기준: 복구는 무엇을 바꾸는지 먼저 보이고, 바꾸기 전 DB를 따로 남기고, 무결성을 검사한 뒤 바꾼다.
func TestBackup_복구(t *testing.T) {
	h := home(t)
	s := seed(t)
	s.Save(memory.SaveInput{Kind: "fact", Title: "a", Source: memory.Source{Kind: "quote", Excerpt: "a"}})
	out, _, code := run(t, "", "backup")
	if code != 0 {
		t.Fatal(code)
	}
	cp, _ := backup.Last(filepath.Join(h, "backups"), backup.PrefixMemory)
	s.Save(memory.SaveInput{Kind: "fact", Title: "b", Source: memory.Source{Kind: "quote", Excerpt: "b"}})

	// --yes 없이(터미널 아님): 무엇을 바꾸는지만 보이고 바꾸지 않는다.
	out, errOut, code := run(t, "", "backup", "restore", cp.Name)
	if code == 0 || !strings.Contains(out, cp.Path) || !strings.Contains(out, filepath.Join(h, "memory.db")) || !strings.Contains(out+errOut, "--yes") {
		t.Fatalf("without --yes: %d %q %q", code, out, errOut)
	}
	if got := liveTitles(t, h); got != "a,b" {
		t.Fatalf("changed without --yes: %q", got)
	}
	// --yes: 먼저 보이고 바꾼다.
	out, errOut, code = run(t, "", "backup", "restore", cp.Name, "--yes")
	if code != 0 || !strings.Contains(out, cp.Path) {
		t.Fatalf("restore: %d %q %q", code, out, errOut)
	}
	if got := liveTitles(t, h); got != "a" {
		t.Fatalf("restored = %q", got)
	}
	var before string
	l, _ := backup.List(filepath.Join(h, "backups"))
	for _, c := range l {
		if strings.HasPrefix(c.Name, "before-restore-") {
			before = c.Path
		}
	}
	if before == "" || !strings.Contains(out, before) {
		t.Fatalf("before-restore copy %q not shown in %q", before, out)
	}
	if info, err := copyInfo(before); err != nil || info.Memories != 2 {
		t.Fatalf("before-restore = %+v %v", info, err)
	}
}

// copyInfo checks and reads the copy at path, compressed or not.
func copyInfo(path string) (memory.CopyInfo, error) {
	c, err := memory.OpenCopy(context.Background(), path, filepath.Dir(path))
	if err != nil {
		return memory.CopyInfo{}, err
	}
	defer c.Close()
	return c.Info()
}

func leftTemps(t *testing.T, h string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(h, "backups", ".snapshot-*"))
	return m
}

// 압축하지 않은 이름을 주어도 압축한 사본을 찾고, 어느 파일을 썼는지 말한다.
func TestBackup_복구는_압축한_사본도_받고_쓴_파일을_말한다(t *testing.T) {
	h := home(t)
	s := seed(t)
	s.Save(memory.SaveInput{Kind: "fact", Title: "a", Source: memory.Source{Kind: "quote", Excerpt: "a"}})
	if _, _, code := run(t, "", "backup"); code != 0 {
		t.Fatal(code)
	}
	s.Save(memory.SaveInput{Kind: "fact", Title: "b", Source: memory.Source{Kind: "quote", Excerpt: "b"}})
	cp, _ := backup.Last(filepath.Join(h, "backups"), backup.PrefixMemory)
	name := strings.TrimSuffix(cp.Name, backup.PackedExt)

	out, errOut, code := run(t, "", "backup", "restore", name) // 미리 보기만 하고 바꾸지 않는다
	if code != 1 || !strings.Contains(out, cp.Path+" (1 memories)") || liveTitles(t, h) != "a,b" {
		t.Fatalf("preview: %d %q %q", code, out, errOut)
	}
	if l := leftTemps(t, h); len(l) != 0 {
		t.Fatalf("preview left %v", l)
	}
	out, errOut, code = run(t, "", "backup", "restore", name, "--yes")
	if code != 0 || !strings.Contains(out, "Restored from "+cp.Path) {
		t.Fatalf("restore: %d %q %q", code, out, errOut)
	}
	if got := liveTitles(t, h); got != "a" {
		t.Fatalf("restored = %q", got)
	}
	if l := leftTemps(t, h); len(l) != 0 {
		t.Fatalf("restore left %v", l)
	}
}

// cancelContext makes the next command's Ctrl-C the returned function.
func cancelContext(t *testing.T) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	old := signalContext
	signalContext = func() (context.Context, context.CancelFunc) { return ctx, func() {} }
	t.Cleanup(func() { signalContext = old; cancel() })
	return cancel
}

// onText calls do when text is written to it.
type onText struct {
	bytes.Buffer
	text string
	do   func()
}

func (w *onText) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.text) {
		w.do()
	}
	return w.Buffer.Write(p)
}

// 압축한 사본은 백업 폴더에 DB만 한 파일로 풀린다: 묻는 자리에서든 푸는 중이든 Ctrl-C로 그만두면 그것이 남지 않는다.
func TestBackup_복구를_CtrlC로_그만두면_푼_파일이_남지_않고_DB는_그대로다(t *testing.T) {
	h := home(t)
	s := seed(t)
	s.Save(memory.SaveInput{Kind: "fact", Title: "a", Source: memory.Source{Kind: "quote", Excerpt: "a"}})
	if _, _, code := run(t, "", "backup"); code != 0 {
		t.Fatal(code)
	}
	s.Save(memory.SaveInput{Kind: "fact", Title: "b", Source: memory.Source{Kind: "quote", Excerpt: "b"}})
	cp, _ := backup.Last(filepath.Join(h, "backups"), backup.PrefixMemory)
	old := stdinIsTerminal
	stdinIsTerminal = func(any) bool { return true }
	t.Cleanup(func() { stdinIsTerminal = old })

	restore := func(stopAt string, args ...string) (string, string, int) {
		t.Helper()
		cancel := cancelContext(t)
		in, typed := io.Pipe() // 아무도 답하지 않는다
		t.Cleanup(func() { typed.Close() })
		out := &onText{text: stopAt, do: cancel}
		if stopAt == "" {
			cancel()
		}
		var errOut bytes.Buffer
		done := make(chan int, 1)
		go func() {
			done <- (&app{stdin: in, stdout: out, stderr: &errOut}).main(append([]string{"backup", "restore", cp.Name}, args...))
		}()
		select {
		case code := <-done:
			return out.String(), errOut.String(), code
		case <-time.After(20 * time.Second):
			typed.Close()
			<-done
			t.Fatal("Ctrl-C did not end the command")
			return "", "", 0
		}
	}
	for name, c := range map[string]struct {
		stopAt string
		args   []string
	}{
		"묻는 자리":    {"Restore? [y/N]", nil},
		"푸는 중":     {"", nil},
		"--yes로":   {"", []string{"--yes"}},
		"계획을 보인 뒤": {"Restore replaces", []string{"--yes"}},
	} {
		out, errOut, code := restore(c.stopAt, c.args...)
		if code != 1 || !strings.Contains(errOut, "stopped; nothing was changed") {
			t.Errorf("%s: %d %q %q", name, code, out, errOut)
		}
		if c.stopAt == "" && out != "" {
			t.Errorf("%s: went on after Ctrl-C: %q", name, out)
		}
		if got := liveTitles(t, h); got != "a,b" {
			t.Errorf("%s: live = %q", name, got)
		}
		if l, _ := filepath.Glob(filepath.Join(h, "backups", "before-restore-*")); len(l)+len(leftTemps(t, h)) != 0 {
			t.Errorf("%s: left %v %v", name, l, leftTemps(t, h))
		}
	}
}

func TestBackup_복구는_깨진_사본과_없는_사본을_받지_않는다(t *testing.T) {
	h := home(t)
	s := seed(t)
	s.Save(memory.SaveInput{Kind: "fact", Title: "a", Source: memory.Source{Kind: "quote", Excerpt: "a"}})
	os.MkdirAll(filepath.Join(h, "backups"), 0o700)
	bad := filepath.Join(h, "backups", "memory-20200101.sqlite")
	os.WriteFile(bad, []byte("SQLite format 3\x00 깨진 파일"), 0o600)
	cut := filepath.Join(h, "backups", "memory-20200102.sqlite.gz")
	if err := backup.Pack(filepath.Join(h, "memory.db"), cut); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(cut)
	os.WriteFile(cut, b[:len(b)/2], 0o600)
	for _, name := range []string{"memory-20200101.sqlite", "memory-20200102.sqlite.gz", "none.sqlite"} {
		if _, errOut, code := run(t, "", "backup", "restore", name, "--yes"); code == 0 || !strings.Contains(errOut, name) {
			t.Fatalf("%s: %d %q", name, code, errOut)
		}
	}
	if l, _ := filepath.Glob(filepath.Join(h, "backups", "before-restore-*")); len(l)+len(leftTemps(t, h)) != 0 {
		t.Fatalf("a refused restore left %v %v", l, leftTemps(t, h))
	}
	if got := liveTitles(t, h); got != "a" {
		t.Fatalf("live = %q", got)
	}
	if _, _, code := run(t, "", "backup", "restore"); code != 2 {
		t.Fatalf("no name: %d", code)
	}
}

// 끝난 기준: 들여오기 전에는 하루 한 번 규칙과 관계없이 사본을 만든다.
func TestImport는_하루_사본이_있어도_사본을_만든다(t *testing.T) {
	h := home(t)
	seed(t)
	dailyCopy(t, h, time.Hour)
	f := filepath.Join(t.TempDir(), "in.jsonl")
	os.WriteFile(f, []byte(""), 0o600)
	if _, errOut, code := run(t, "", "import", f); code != 0 {
		t.Fatalf("import: %d %s", code, errOut)
	}
	l, _ := backup.List(filepath.Join(h, "backups"))
	if !slices.ContainsFunc(l, func(c backup.Copy) bool { return strings.HasPrefix(c.Name, "before-import-") }) {
		t.Fatalf("copies = %+v", l)
	}
}

// 지난 버전이 남긴 before-migrate 사본은 목록에 보이고 그대로 복구된다.
func TestBackup_before_migrate_사본은_보이고_복구된다(t *testing.T) {
	h := home(t)
	s := seed(t)
	if _, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "a", Source: memory.Source{Kind: memory.SourceSession}}); err != nil {
		t.Fatal(err)
	}
	p, err := s.Snapshot(filepath.Join(h, "backups"), "before-migrate")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	name := filepath.Base(p)
	if out, errOut, code := run(t, "", "backup", "list"); code != 0 || !strings.Contains(out, name) {
		t.Fatalf("list: %d %q %q", code, out, errOut)
	}
	if _, errOut, code := run(t, "", "backup", "restore", name, "--yes"); code != 0 {
		t.Fatalf("restore: %d %s", code, errOut)
	}
}

// 끝난 기준: doctor는 마지막 사본 시각과 개수를 보인다.
func TestDoctor_마지막_사본_시각과_개수(t *testing.T) {
	h := home(t)
	seed(t)
	newFakePC(t, "claude")
	t.Setenv("ORBIT_HOME", h)
	dailyCopy(t, h, 30*time.Hour)
	dailyCopy(t, h, 3*time.Hour)
	os.WriteFile(filepath.Join(h, "backups", "work-20990101.sqlite"), []byte("x"), 0o600) // 이름순 마지막이어도 기억 사본이 아니다
	out, errOut, code := run(t, "", "doctor", "--json")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	var rep struct {
		LastBackup string
		Backups    struct {
			Last, LastAt string
			Count, Keep  int
			Auto         bool
		}
	}
	json.Unmarshal([]byte(out), &rep)
	if !strings.HasPrefix(filepath.Base(rep.LastBackup), "memory-") || rep.Backups.Count != 2 || rep.Backups.Keep != 14 || !rep.Backups.Auto || rep.Backups.LastAt == "" {
		t.Fatalf("doctor = %s", out)
	}
	onTerminal(t)
	out, _, _ = run(t, "", "doctor")
	if !strings.Contains(out, filepath.Base(rep.LastBackup)) || !strings.Contains(out, "2") {
		t.Fatalf("doctor text = %q", out)
	}
}

// 실제 실행 파일로: 훅은 사본을 기다리지 않고 끝나고, 뒤에서 사본이 생긴다. 여러 프로세스가 함께 돌아도 사본은 하나다.
func TestHook_실제_실행_파일로_뒤에서_사본이_생긴다(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	h := home(t)
	s := seedRule(t)
	for i := 0; i < 29; i++ {
		s.Save(memory.SaveInput{Kind: "fact", Title: fmt.Sprintf("기억 %d", i), Source: memory.Source{Kind: "quote", Excerpt: "x"}})
	}
	bin := filepath.Join(t.TempDir(), "orbit-mem")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	env := append(os.Environ(), "ORBIT_HOME="+h, "ORBIT_LANG=")
	hook := exec.Command(bin, "hook", "session-start", "--host", "claude")
	hook.Env = env
	hook.Stdin = strings.NewReader(startInput)
	out, err := hook.Output()
	if err != nil {
		t.Fatalf("hook: %v", err)
	}
	hookContext(t, string(out))
	dir := filepath.Join(h, "backups")
	deadline := time.Now().Add(15 * time.Second)
	var last backup.Copy
	for {
		if l, ok := backup.Last(dir, backup.PrefixMemory); ok {
			if _, err := copyInfo(l.Path); err == nil {
				last = l
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("no copy appeared in the background")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if info, err := copyInfo(last.Path); err != nil || info.Memories != 30 {
		t.Fatalf("copy = %+v %v", info, err)
	}
	// 오래된 사본으로 되돌려 놓고 backup auto 프로세스 여섯을 함께 띄운다.
	os.Remove(last.Path)
	dailyCopy(t, h, 48*time.Hour)
	var wg sync.WaitGroup
	codes := make([]error, 6)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := exec.Command(bin, "backup", "auto")
			c.Env = env
			codes[i] = c.Run()
		}(i)
	}
	wg.Wait()
	for i, err := range codes {
		if err != nil {
			t.Fatalf("backup auto %d: %v", i, err)
		}
	}
	l, _ := backup.List(dir)
	var fresh []string
	for _, c := range l {
		if c.Kind == backup.KindMemory && time.Since(c.At) < time.Minute {
			fresh = append(fresh, c.Name)
		}
	}
	if len(fresh) != 1 {
		t.Fatalf("fresh copies = %v (all %+v)", fresh, l)
	}
	if b, _ := os.ReadFile(filepath.Join(h, "logs", "backup.log")); strings.Contains(string(b), "error") || strings.Contains(string(b), "실패") {
		t.Fatalf("backup.log = %s", b)
	}
}
