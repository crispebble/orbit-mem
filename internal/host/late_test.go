package host_test

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
)

const lateOp, lateID = "l-0a1b2c3d4e5f", "m-0a1b2c3d4e5f"

func lateCall(e *env, args string) host.Request {
	return host.Request{Host: "host-x", Session: "s-1", Cwd: e.dir, Name: "memory_save", Args: json.RawMessage(args)}
}

const lateSave = `{"kind":"fact","title":"늦은 기억","body":"본문","source":{"kind":"session","ref":"s"}}`

func TestLate_쓴_때는_At이고_서버의_지금은_서비스의_시계다(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, time.Local)
	svc := host.New(host.Setup{LocalFiles: true, DB: e.db, LoadConfig: func() (config.Config, error) { return e.cfg, nil }, Now: func() time.Time { return now }})
	t.Cleanup(svc.Wait)
	made := now.Add(-26 * time.Hour)
	for i, want := range []string{memory.LateApplied, memory.LateAlready} {
		l := &memory.Late{Op: lateOp, Memory: lateID}
		if _, err := svc.Do(host.OpCall, lateCall(e, lateSave), host.Options{At: made.UnixMilli(), Late: l}); err != nil || l.Outcome != want || l.Err != nil {
			t.Fatalf("%d: %v %q %v", i, err, l.Outcome, l.Err)
		}
		if l.Recorded != nil {
			t.Fatal("받은 값을 바꿨다")
		}
	}
	s := e.store()
	m, err := s.Get(lateID)
	if err != nil || m.UpdatedAt != made.UnixMilli() {
		t.Fatalf("%+v %v", m, err)
	}
	line, err := s.LedgerEntry(lateOp)
	if err != nil || line.At != now.UnixMilli() || line.Notes[memory.NoteMade] != float64(made.UnixMilli()) {
		t.Fatalf("%+v %v", line, err)
	}
}

func TestLate_첫_실행이_얻은_바탕과_거절의_오류를_부른_쪽에_준다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	m := save(t, s, memory.SaveInput{Kind: memory.KindFact, Title: "늦은 기억", Body: "옛 본문", Scope: memory.ScopeGlobal})
	in := host.Request{Host: "host-x", Session: "s-1", Cwd: e.dir, Name: "memory_update", Args: json.RawMessage(`{"id":"` + m.ID + `","body":"새 본문"}`)}
	l := &memory.Late{Op: lateOp, First: true, Named: []string{m.ID}}
	if _, err := e.svc.Do(host.OpCall, in, host.Options{Late: l}); err != nil {
		t.Fatal(err)
	}
	if l.Seen[m.ID].Body != "옛 본문" || l.Mine[m.ID].Body != "새 본문" || len(l.Touched) == 0 {
		t.Fatalf("%+v", l)
	}
	l = &memory.Late{Op: "l-000000000002", Seen: map[string]memory.Basis{m.ID: l.Seen[m.ID]}}
	if _, err := e.svc.Do(host.OpCall, in, host.Options{Late: l}); err == nil || !errors.Is(l.Err, memory.ErrUnseen) || l.Outcome != memory.LateUnseen {
		t.Fatalf("%v %v %q", err, l.Err, l.Outcome)
	}
}

// 되돌린 줄은 첫 실행이 부른 쪽에 주고, 다시 보낸 쓰기가 받아 그 줄만 되돌린다.
func TestLate_세션_되돌리기가_되돌린_줄을_양쪽으로_나른다(t *testing.T) {
	first := newEnv(t)
	call := func(name, args string) host.Request {
		return host.Request{Host: "host-x", Session: "s-1", Cwd: first.dir, Name: name, Args: json.RawMessage(args)}
	}
	revert := call("memory_revert", `{"session":"s-1"}`)
	const saveOp, moreOp = "l-0000000000c1", "l-0000000000c2"
	saving := func(e *env, op, id, title string) {
		t.Helper()
		in := call("memory_save", `{"kind":"fact","title":"`+title+`","body":"`+title+`의 본문","source":{"kind":"session","ref":"s"}}`)
		if _, err := e.svc.Do(host.OpCall, in, host.Options{Late: &memory.Late{Op: op, Memory: id}}); err != nil {
			t.Fatal(err)
		}
	}
	saving(first, saveOp, lateID, "첫 저장")
	l := &memory.Late{Op: lateOp, First: true, Named: []string{lateID}}
	if _, err := first.svc.Do(host.OpCall, revert, host.Options{Late: l}); err != nil || !slices.Equal(l.Undone, []string{saveOp}) {
		t.Fatalf("%v %v", err, l.Undone)
	}
	server := newEnv(t)
	saving(server, saveOp, lateID, "첫 저장")
	saving(server, moreOp, "m-0000000000c2", "뒤의 저장")
	again := &memory.Late{Op: lateOp, Named: l.Named, Seen: l.Seen, Mine: l.Mine, Undone: l.Undone}
	if _, err := server.svc.Do(host.OpCall, revert, host.Options{Late: again}); err != nil {
		t.Fatal(err)
	}
	for line, undone := range map[string]bool{saveOp: true, moreOp: false} {
		if e, err := server.store().LedgerEntry(line); err != nil || (e.RevertedBy != "") != undone {
			t.Errorf("%s: %q %v", line, e.RevertedBy, err)
		}
	}
}

// 한도가 지난 뒤에도 계산은 계속되어 쓰기가 끝난다. 부른 쪽은 그사이 제 Late를 다시 쓰거나 고쳐도 되고, 끝난 뒤에도 그 값은 바뀌지
// 않는다. 경합은 go test -race로 본다.
func TestLate_시간_초과_뒤에는_부른_쪽의_값을_건드리지_않는다(t *testing.T) {
	e := newEnv(t)
	e.store() // DB를 먼저 만들어, 멈추는 곳이 쓰기 안이게 한다
	e.cfg.HostTimeouts = map[string]string{"call": "100ms"}
	stalled, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	svc := host.New(host.Setup{LocalFiles: true, DB: e.db, LoadConfig: func() (config.Config, error) { return e.cfg, nil }})
	l := &memory.Late{Op: lateOp, Memory: lateID, First: true, Seen: map[string]memory.Basis{}, Mine: map[string]memory.Content{},
		Recorded: func() time.Time {
			once.Do(func() { close(stalled); <-resume })
			return time.Now()
		}}
	run := svc.Start(host.OpCall, lateCall(e, lateSave), host.Options{Late: l})
	<-stalled
	if _, err := run.Result(); err == nil || err.Code != host.CodeTimeout || !err.MayHaveApplied {
		t.Fatalf("%+v", err)
	}
	close(resume)
	for range 1000 { // 남은 계산과 나란히 읽고 쓴다
		l.Seen["m-1"], l.Mine["m-1"] = memory.Basis{At: 1}, memory.Content{Title: "x"}
		if l.Outcome != "" || l.Touched != nil || l.Err != nil {
			t.Fatalf("한도 뒤에 채웠다: %+v", l)
		}
		l.Named = append(l.Named, "m-1")
		time.Sleep(50 * time.Microsecond)
	}
	svc.Wait()
	if l.Outcome != "" || l.Touched != nil || len(l.Seen) != 1 {
		t.Fatalf("한도 뒤에 채웠다: %+v", l)
	}
	// 그 쓰기는 끝났으므로, 같은 op로 다시 보내면 이미 적용된 것이다.
	e.cfg.HostTimeouts = nil
	again := &memory.Late{Op: lateOp, Memory: lateID}
	if _, err := svc.Do(host.OpCall, lateCall(e, lateSave), host.Options{Late: again}); err != nil || again.Outcome != memory.LateAlready {
		t.Fatalf("%v %q", err, again.Outcome)
	}
	svc.Wait()
}

func TestDeviceOptions_기기의_도구_호출은_누가_시켰는지로_권한이_정해진다(t *testing.T) {
	ai, person := host.DeviceOptions("c-1", false), host.DeviceOptions("c-1", true)
	if ai.Actor != memory.ActorAI || ai.TrustLimit != memory.TrustAgent || person.Actor != memory.ActorUser || person.TrustLimit != memory.TrustOwner {
		t.Fatalf("%+v %+v", ai, person)
	}
	if ai.Connection != memory.DeviceConnection("c-1") || person.Connection != ai.Connection || ai.Guarded || person.Guarded {
		t.Fatalf("%+v %+v", ai, person)
	}
}
