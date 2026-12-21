package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/hostbridge"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// bridgeFile writes a Claude auto memory file for the folder dir under the fake PC's config folder (a temporary
// folder, never the real ~/.claude) and dates it age ago.
func bridgeFile(t *testing.T, h hostPC, dir, name, text string, age time.Duration) string {
	t.Helper()
	p := filepath.Join(h.claude, "projects", hostbridge.EncodeDir(dir), "memory", name)
	write(t, p, text)
	at := time.Now().Add(-age)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real // 다리는 실제 경로를 쓴다
	}
	return p
}

// AC-36 · TestBridge: 하루 정리가 auto memory 파일을 다시 훑고, 그 낱말로 memory_find를 하면 h- id·host_memory 출처로 찾히며
// memory_get이 본문을 준다. 30일이 지난 파일·비밀값이 든 파일은 찾히지 않고, 세션 시작 주입에는 들어가지 않는다.
func TestBridge_하루_정리가_다시_훑어_memory_find가_찾고_세션_시작에는_넣지_않는다(t *testing.T) {
	h := newHostPC(t)
	s := seed(t)
	// 알려진 폴더: 기억이 저장된 폴더다. 이 폴더를 Claude Code와 같은 규칙으로 인코딩해 파일의 폴더와 맞춘다.
	if _, err := s.Save(memory.SaveInput{Kind: "fact", Title: "proj 폴더 사실", Scope: "product:?", Project: h.proj, Source: memory.Source{Kind: "session", Ref: "s1"}}); err != nil {
		t.Fatal(err)
	}
	bridgeFile(t, h, h.proj, "ports.md", "---\nname: 포트 메모\ndescription: 개발 서버\n---\n개발 서버는 narwhalfin 포트를 쓴다\n", time.Hour)
	bridgeFile(t, h, h.proj, "old.md", "# 옛 메모\nnarwhalfin 옛 낱말\n", 45*24*time.Hour)
	bridgeFile(t, h, h.proj, "secret.md", "# 키\nnarwhalfin sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789ABCDEF\n", time.Hour)
	if _, errOut, code := run(t, "", "tidy", "auto"); code != 0 {
		t.Fatalf("tidy auto: %d %s", code, errOut)
	}
	out, errOut, code := run(t, `{"query":"narwhalfin"}`, "tool", "memory_find", "--host", "pi", "--cwd", h.proj, "--session", "t1")
	if code != 0 {
		t.Fatalf("find %d %s %s", code, out, errOut)
	}
	var found struct {
		Items []struct{ ID, Title, Source string }
	}
	if err := json.Unmarshal([]byte(out), &found); err != nil || len(found.Items) != 1 || found.Items[0].Title != "포트 메모" ||
		!strings.HasPrefix(found.Items[0].ID, "h-") || found.Items[0].Source != "host_memory" {
		t.Fatalf("find: %v\n%s", err, out)
	}
	got, errOut, code := run(t, `{"ids":["`+found.Items[0].ID+`"]}`, "tool", "memory_get", "--host", "pi", "--cwd", h.proj, "--session", "t1")
	if code != 0 || !strings.Contains(got, "narwhalfin 포트를 쓴다") || !strings.Contains(got, "host_memory") {
		t.Fatalf("get %d %s %s", code, got, errOut)
	}
	// 세션 시작 주입에는 들어가지 않는다.
	start, _, _ := run(t, `{"cwd":"`+h.proj+`","session_id":"b1","source":"startup"}`, "hook", "session-start", "--host", "claude")
	if ctx := eventContext(t, start, "SessionStart"); strings.Contains(ctx, "narwhalfin") || strings.Contains(ctx, "포트 메모") {
		t.Fatalf("session start holds a bridge file:\n%s", ctx)
	}
	// 훑기는 설정 폴더를 바꾸지 않는다.
	if read(t, filepath.Join(h.claude, "projects", hostbridge.EncodeDir(h.proj), "memory", "ports.md")) == "" {
		t.Fatal("file emptied")
	}
}

// doctor는 읽기 다리가 색인한 수와, 입구 검사에 걸려 색인하지 않은 파일을 알린다.
func TestDoctor_Bridge_걸려서_색인하지_않은_파일을_알린다(t *testing.T) {
	h := newHostPC(t)
	seed(t)
	bad := bridgeFile(t, h, h.proj, "secret.md", "# 키\n키는 sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789ABCDEF\n", time.Hour)
	bridgeFile(t, h, h.proj, "ok.md", "# 좋은 메모\n평범한 내용\n", time.Hour)
	run(t, "", "tidy", "auto")
	out, _, _ := run(t, "", "doctor", "--json")
	var rep struct {
		HostBridge struct {
			Indexed  int
			Rejected []struct{ Path, Rejected string }
		} `json:"hostBridge"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil || rep.HostBridge.Indexed != 1 || len(rep.HostBridge.Rejected) != 1 ||
		rep.HostBridge.Rejected[0].Path != bad || rep.HostBridge.Rejected[0].Rejected != memory.RejectSecret {
		t.Fatalf("%v\n%s", err, out)
	}
	old := outputIsTerminal
	outputIsTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { outputIsTerminal = old })
	human, _, _ := run(t, "", "doctor")
	if !strings.Contains(human, bad) {
		t.Fatalf("doctor text does not name the refused file:\n%s", human)
	}
}

// 알려진 폴더는 기억·활동의 폴더와 제품 지도의 폴더 줄(글자 그대로인 것)이다. 못 맞추면 scope=all로만 찾힌다.
func TestBridge_알려진_폴더는_제품_지도의_폴더_줄도_쓰고_못_맞춘_파일은_all로만_찾힌다(t *testing.T) {
	h := newHostPC(t)
	seed(t)
	prod := filepath.Join(h.home, "work", "prod")
	if err := os.MkdirAll(prod, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, paths().Config(), `{"products":{"demo":{"match":["`+prod+`","`+h.home+`/glob/*"]}}}`)
	bridgeFile(t, h, prod, "a.md", "# 제품 폴더\nlemurtail 제품 메모\n", time.Hour)
	bridgeFile(t, h, filepath.Join(h.home, "elsewhere"), "b.md", "# 모르는 폴더\nlemurtail 모르는 메모\n", time.Hour)
	run(t, "", "tidy", "auto")
	titles := func(scope string) string {
		out, _, _ := run(t, `{"query":"lemurtail","scope":"`+scope+`"}`, "tool", "memory_find", "--host", "pi", "--cwd", prod, "--session", "t2")
		var v struct{ Items []struct{ Title string } }
		json.Unmarshal([]byte(out), &v)
		var ts []string
		for _, it := range v.Items {
			ts = append(ts, it.Title)
		}
		return strings.Join(ts, ",")
	}
	if got := titles("here"); got != "제품 폴더" {
		t.Fatalf("here: %q", got)
	}
	if got := titles("all"); !strings.Contains(got, "제품 폴더") || !strings.Contains(got, "모르는 폴더") {
		t.Fatalf("all: %q", got)
	}
}

// N-1(b): 세션 시작 Upkeep은 마지막 훑기가 없거나 6시간 넘게 묵었을 때만 훑기를 분리 프로세스로 띄운다. 훅 안에서 훑지 않고,
// autoTidy=false여도 이 문은 따로 돈다.
func TestBridge_세션_시작은_묵었을_때만_분리_프로세스로_훑기를_띄운다(t *testing.T) {
	h := newHostPC(t)
	s := seed(t)
	bridgeFile(t, h, h.proj, "a.md", "# 메모\npangolinword 메모\n", time.Hour)
	write(t, paths().Config(), `{"autoTidy":false}`)
	var calls [][]string
	old := startBackground
	startBackground = func(args ...string) error { calls = append(calls, args); return nil }
	t.Cleanup(func() { startBackground = old })
	start := func(id string) {
		run(t, `{"cwd":"`+h.proj+`","session_id":"`+id+`","source":"startup"}`, "hook", "session-start", "--host", "claude")
	}
	has := func() bool {
		for _, c := range calls {
			if len(c) == 2 && c[0] == "tidy" && c[1] == "bridge" {
				return true
			}
		}
		return false
	}
	start("u1")
	if !has() {
		t.Fatalf("never scanned but not started: %v", calls)
	}
	if st, _ := s.BridgeStatus(); st.Indexed != 0 {
		t.Fatal("the hook scanned in its own process")
	}
	// 훑은 뒤 5시간이면 띄우지 않고, 7시간이면 띄운다.
	for _, c := range []struct {
		ago  time.Duration
		want bool
	}{{5 * time.Hour, false}, {7 * time.Hour, true}} {
		calls = nil
		if _, err := s.DB().Exec(`INSERT INTO meta(key,value) VALUES('hostbridge.synced_at',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
			fmt.Sprint(time.Now().Add(-c.ago).UnixMilli())); err != nil {
			t.Fatal(err)
		}
		start("u-" + c.ago.String())
		if has() != c.want {
			t.Fatalf("synced %v ago: started=%v calls=%v", c.ago, has(), calls)
		}
	}
	// 띄운 프로세스(tidy bridge)가 훑는다.
	if _, errOut, code := run(t, "", "tidy", "bridge"); code != 0 {
		t.Fatalf("tidy bridge %d %s", code, errOut)
	}
	if st, _ := s.BridgeStatus(); st.Indexed != 1 {
		t.Fatalf("%+v", st)
	}
}

// 띄우기가 실패해도 훅은 성공한다(fail-open).
func TestHook_훑기를_띄우지_못해도_세션_시작은_성공한다(t *testing.T) {
	h := newHostPC(t)
	seed(t)
	old := startBackground
	startBackground = func(args ...string) error { return os.ErrPermission }
	t.Cleanup(func() { startBackground = old })
	out, _, code := run(t, `{"cwd":"`+h.proj+`","session_id":"f1","source":"startup"}`, "hook", "session-start", "--host", "claude")
	if code != 0 {
		t.Fatalf("%d %q", code, out)
	}
}

// N-1(c): 손으로 돌리는 orbit-mem tidy도 훑는다.
func TestBridge_손으로_돌리는_tidy도_훑는다(t *testing.T) {
	h := newHostPC(t)
	s := seed(t)
	bridgeFile(t, h, h.proj, "a.md", "# 메모\n수동 낱말\n", time.Hour)
	if _, errOut, code := run(t, "", "tidy"); code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	if st, _ := s.BridgeStatus(); st.Indexed != 1 {
		t.Fatalf("%+v", st)
	}
}

// N-5: doctor --json의 otherMemory에는 끄는 명령(off)이 없다. host-memory status에는 남는다.
func TestDoctor_otherMemory에는_끄는_명령이_없다(t *testing.T) {
	h := newHostPC(t)
	write(t, h.settings(), `{"autoMemoryEnabled": true}`)
	out, _, _ := run(t, "", "doctor", "--json")
	var rep struct {
		OtherMemory []map[string]any `json:"otherMemory"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil || len(rep.OtherMemory) == 0 {
		t.Fatalf("%v %s", err, out)
	}
	for _, o := range rep.OtherMemory {
		if _, has := o["off"]; has {
			t.Fatalf("off in %v", o)
		}
	}
	if st, _, _ := run(t, "", "host-memory", "status", "--json"); !strings.Contains(st, `"off"`) {
		t.Fatalf("host-memory status lost off: %s", st)
	}
}

func TestInstall_json_도움말은_askUser가_빈_목록임을_말한다(t *testing.T) {
	for _, lang := range []string{"en", "ko"} {
		t.Setenv("ORBIT_LANG", lang)
		_, errOut, _ := run(t, "", "install", "--help")
		if strings.Contains(errOut, "questions to put to the user") || strings.Contains(errOut, "물을 질문") {
			t.Fatalf("%s: %s", lang, errOut)
		}
	}
}
