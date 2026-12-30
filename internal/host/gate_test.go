package host_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/transcript"
)

// 정리 에이전트 허용(gate)과 턴 끝 기록 읽기(trail) op.
// 허용은 사용자의 권한 판정을 건너뛰게 하므로, 허용하면 안 되는 입력(우회 시도)을 넓게 시험한다.

// ticket makes the cleanup due on host-x and takes its lock in the env's DB.
func ticket(t *testing.T, e *env) string {
	t.Helper()
	s := e.store()
	now := time.Now().UnixMilli()
	for i := range memory.LearnMinSessions {
		if err := s.RecordActivity(memory.ActivityEvent{Kind: memory.ActivityPrompt, Host: "host-x", Session: fmt.Sprintf("due-%d", i),
			Prompt: "요청", At: now - time.Hour.Milliseconds() - int64(memory.LearnMinSessions-i)*time.Minute.Milliseconds()}); err != nil {
			t.Fatal(err)
		}
	}
	tk, err := s.LearnAcquire("host-x")
	if err != nil {
		t.Fatal(err)
	}
	return tk.Ticket
}

func gate(t *testing.T, a fakeAdapter, kind, task string) (bool, *host.Error) {
	t.Helper()
	out, err := a.do(host.OpGate, map[string]any{"agentKind": kind, "task": task})
	if err != nil {
		return false, err
	}
	g, ok := out.(host.Gate)
	if !ok {
		t.Fatalf("gate output %T", out)
	}
	return g.Allow, nil
}

func TestGate_살아_있는_표를_가진_정리_에이전트만_허용한다(t *testing.T) {
	e := newEnv(t)
	tk := ticket(t, e)
	a := e.adapter("s-1")
	for _, task := range []string{"잠금 표: " + tk, tk, "`" + tk + "`", "정리해 주세요.\n잠금 표:" + tk + ".", "표=" + tk} {
		if ok, err := gate(t, a, host.CleanupAgentKind, task); err != nil || !ok {
			t.Fatalf("%q: %v %v", task, ok, err)
		}
	}
	// 허용은 표를 쓰지 않는다: 정리 에이전트가 재료를 받을 때 쓴다.
	if !e.store().LearnTicketValid(tk) {
		t.Fatal("the gate used the ticket up")
	}
}

func TestGate_우회_시도는_허용하지_않는다(t *testing.T) {
	e := newEnv(t)
	tk := ticket(t, e)
	a := e.adapter("s-1")
	other := base64.RawURLEncoding.EncodeToString(make([]byte, 32)) // 형식은 맞으나 DB에 없는 표
	cases := []struct{ name, kind, task string }{
		{"다른 에이전트", "general-purpose", "잠금 표: " + tk},
		{"비슷한 이름 뒤", "orbit-mem:cleanup2", "잠금 표: " + tk},
		{"비슷한 이름 앞", "x:orbit-mem:cleanup", "잠금 표: " + tk},
		{"대소문자", "Orbit-Mem:Cleanup", "잠금 표: " + tk},
		{"앞뒤 빈칸", " orbit-mem:cleanup", "잠금 표: " + tk},
		{"종류 없음", "", "잠금 표: " + tk},
		{"표 없음", host.CleanupAgentKind, "기억을 정리해 주세요"},
		{"DB에 없는 표", host.CleanupAgentKind, "잠금 표: " + other},
		{"표에 글자가 붙음", host.CleanupAgentKind, "잠금 표: x" + tk},
		{"표 뒤에 글자가 붙음", host.CleanupAgentKind, "잠금 표: " + tk + "A"},
		{"잘린 표", host.CleanupAgentKind, "잠금 표: " + tk[:42]},
		{"측정 탐침 꼴", host.CleanupAgentKind, "잠금 표: LK-7bf9cbf8c46c"},
	}
	for _, c := range cases {
		if ok, err := gate(t, a, c.kind, c.task); err != nil || ok {
			t.Errorf("%s: allowed %v err %v", c.name, ok, err)
		}
	}
}

func TestGate_만료되거나_끝난_표는_허용하지_않는다(t *testing.T) {
	e := newEnv(t)
	tk := ticket(t, e)
	later := host.New(host.Setup{LocalFiles: true, DB: e.db, LoadConfig: func() (config.Config, error) { return e.cfg, nil },
		Now: func() time.Time { return time.Now().Add(memory.LearnMaterialTTL + time.Minute) }})
	t.Cleanup(later.Wait)
	a := e.adapter("s-1")
	a.svc = later
	if ok, err := gate(t, a, host.CleanupAgentKind, "잠금 표: "+tk); err != nil || ok {
		t.Fatalf("expired ticket: %v %v", ok, err)
	}
}

// DB가 없거나 읽지 못하면 결정이 없다(오류): 훅은 아무것도 내지 않는다. 표 원문은 오류에도 사건에도 없다.
func TestGate_DB를_못_읽으면_오류이고_표를_남기지_않는다(t *testing.T) {
	e := newEnv(t)
	a := e.adapter("s-1")
	tk := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	if ok, err := gate(t, a, host.CleanupAgentKind, "잠금 표: "+tk); err == nil || err.Code != host.CodeNoDB || ok {
		t.Fatalf("no DB: %v %v", ok, err)
	}
	if _, err := os.Stat(e.db); err == nil {
		t.Fatal("gate made a DB")
	}
	tk2 := ticket(t, e)
	e.cfg.HostTimeouts = map[string]string{host.OpGate: "1ns"}
	ok, err := gate(t, a, host.CleanupAgentKind, "잠금 표: "+tk2)
	if err == nil || ok {
		t.Fatalf("timeout: %v %v", ok, err)
	}
	e.svc.Wait()
	b, _ := json.Marshal(err)
	evs := events(t, e.store())
	all, _ := json.Marshal(evs)
	if strings.Contains(string(b), tk2) || strings.Contains(string(all), tk2) {
		t.Fatal("the ticket was kept")
	}
}

// 턴 끝(Stop 훅)의 trail op는 기록을 읽어 사람 말만 남기고, 회상·주입·활동은 돌리지 않는다(D3·V-6).
func TestTrail_기록만_읽고_회상과_활동은_남기지_않는다(t *testing.T) {
	e := newEnv(t)
	e.svc = host.New(host.Setup{LocalFiles: true, DB: e.db, LoadConfig: func() (config.Config, error) { return e.cfg, nil }, Utterances: transcript.Reader{}})
	t.Cleanup(e.svc.Wait)
	s := e.store()
	trail := filepath.Join(e.dir, "s-1.jsonl")
	line := `{"type":"user","origin":{"kind":"human"},"turnOrigin":"human","timestamp":"` + time.Now().UTC().Format(time.RFC3339) +
		`","message":{"role":"user","content":"작업 중에 보낸 말은 꼭 남겨 줘"}}` + "\n"
	if err := os.WriteFile(trail, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	a := e.adapter("s-1")
	out, err := a.do(host.OpTrail, map[string]any{"trail": trail})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(out); string(b) != `{"ok":true}` {
		t.Fatalf("out %s", b)
	}
	e.svc.Wait()
	if cur, found, err := s.TranscriptCursor("host-x", "s-1"); err != nil || !found || cur.Path != trail {
		t.Fatalf("cursor %+v %v %v", cur, found, err)
	}
	if evs := events(t, s); len(evs) != 0 {
		t.Fatalf("events %v", kinds(evs))
	}
	if acts := activities(t, s); len(acts) != 0 {
		t.Fatalf("activities %v", acts)
	}
	// 같은 기록을 다시 읽어도(요청 훅이 이미 읽은 뒤의 Stop 등) 읽은 위치는 그대로다.
	before, _, _ := s.TranscriptCursor("host-x", "s-1")
	if _, err := a.do(host.OpTrail, map[string]any{"trail": trail}); err != nil {
		t.Fatal(err)
	}
	if after, _, _ := s.TranscriptCursor("host-x", "s-1"); after.Offset != before.Offset || after.Path != before.Path {
		t.Fatalf("cursor moved %+v → %+v", before, after)
	}
}

// V-10: 경로가 없거나 파일이 없거나 세션이 없으면 아무것도 읽지 않고 성공한다. 파일이 아직 없는 경로는 남긴다.
func TestTrail_경로나_세션이_없으면_건너뛴다(t *testing.T) {
	e := newEnv(t)
	e.svc = host.New(host.Setup{LocalFiles: true, DB: e.db, LoadConfig: func() (config.Config, error) { return e.cfg, nil }, Utterances: transcript.Reader{}})
	t.Cleanup(e.svc.Wait)
	s := e.store()
	none := filepath.Join(e.dir, "none.jsonl")
	for _, c := range []struct {
		session string
		fields  map[string]any
	}{
		{"s-1", map[string]any{}},
		{"s-2", map[string]any{"trail": none}},
		{"s-1", map[string]any{"trail": "relative.jsonl"}},
		{"", map[string]any{"trail": filepath.Join(e.dir, "none.jsonl")}},
	} {
		if out, err := e.adapter(c.session).do(host.OpTrail, c.fields); err != nil || out != (host.OK{OK: true}) {
			t.Fatalf("%v: %v %v", c, out, err)
		}
	}
	if _, found, err := s.TranscriptCursor("host-x", "s-1"); err != nil || found {
		t.Fatalf("cursor written %v %v", found, err)
	}
	if cur, found, err := s.TranscriptCursor("host-x", "s-2"); err != nil || !found || cur.Path != none || cur.Offset != 0 {
		t.Fatalf("cursor %+v %v %v", cur, found, err)
	}
}
