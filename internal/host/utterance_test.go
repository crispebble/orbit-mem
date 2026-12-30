package host_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
	"github.com/crispebble/orbit-mem/internal/transcript"
)

// fakeSource is an UtteranceSource that keeps its calls and gives err (or panics).
type fakeSource struct {
	mu    sync.Mutex
	calls []string
	err   error
	panic bool
}

func (f *fakeSource) Record(s *memory.Store, hostName, session, trail string) error {
	f.mu.Lock()
	f.calls = append(f.calls, hostName+"|"+session+"|"+trail)
	f.mu.Unlock()
	if s == nil {
		return errors.New("no store")
	}
	if f.panic {
		panic("source broke")
	}
	return f.err
}

func (f *fakeSource) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// withSource gives e's service the reader of the host's conversation records src.
func (e *env) withSource(src host.UtteranceSource) {
	testtier.Heavy(e.t, "SQLite")
	e.svc = host.New(host.Setup{LocalFiles: true, DB: e.db, LoadConfig: func() (config.Config, error) { return e.cfg, nil }, Upkeep: e.upkeep, Launcher: "human",
		Parent: "p-default", Utterances: src})
	e.t.Cleanup(e.svc.Wait)
}

// 요청이 대화 기록의 자리(trail)를 실으면 사람 요청의 회상 뒤에 그 세션·그 자리로 읽기 포트를 한 번 부른다. 자리가 없거나,
// 사람 요청이 아니거나(출처·틀), 세션을 모르거나, 포트가 없으면 부르지 않는다.
func TestTrail_받으면_사람_요청_뒤에_읽기_포트를_부른다(t *testing.T) {
	e := newEnv(t)
	e.store()
	src := &fakeSource{}
	e.withSource(src)
	a := e.adapter("s-1")
	a.recall(host.OpRecall, map[string]any{"prompt": "금요일 배포 금지 맞나"})
	a.recall(host.OpRecall, map[string]any{"prompt": "금요일 배포 금지 맞나", "trail": "/w/t/s-1.jsonl", "origin": "agent"})
	a.recall(host.OpRecall, map[string]any{"prompt": "<task-notification>\n끝\n</task-notification>", "trail": "/w/t/s-1.jsonl"})
	e.svc.Wait()
	if got := src.got(); len(got) != 0 {
		t.Fatalf("calls %v", got)
	}
	a.recall(host.OpRecall, map[string]any{"prompt": "금요일 배포 금지 맞나", "trail": "/w/t/s-1.jsonl"})
	e.svc.Wait()
	if got := src.got(); !slices.Equal(got, []string{"host-x|s-1|/w/t/s-1.jsonl"}) {
		t.Fatalf("calls %v", got)
	}
	e.adapter("").recall(host.OpRecall, map[string]any{"prompt": "금요일 배포 금지 맞나", "trail": "/w/t/x.jsonl"})
	e.svc.Wait()
	if got := src.got(); len(got) != 1 {
		t.Fatalf("calls %v", got)
	}
	// 포트가 없는 서비스도 trail을 받는다(읽지 않을 뿐).
	plain := newEnv(t)
	plain.store()
	if got := plain.adapter("s-1").recall(host.OpRecall, map[string]any{"prompt": "금요일 배포 금지 맞나", "trail": "/w/t/s-1.jsonl"}); got.Skipped != "" {
		t.Fatalf("recall %+v", got)
	}
}

// 대화 기록을 읽다 실패해도(오류, 패닉) 요청 회상의 결과는 그대로이고 오류가 아니다(V-10).
func TestTrail_대화_기록_읽기가_실패해도_회상은_그대로다(t *testing.T) {
	for _, src := range []*fakeSource{{err: errors.New("broken record")}, {panic: true}} {
		e := newEnv(t)
		s := e.store()
		dec := save(t, s, memory.SaveInput{Kind: memory.KindFact, Title: "금요일 배포 금지", Body: "주말 장애", Scope: memory.ScopeGlobal})
		e.withSource(src)
		got := e.adapter("s-1").recall(host.OpRecall, map[string]any{"prompt": "금요일 배포 금지 맞나", "trail": "/w/t/s-1.jsonl"})
		e.svc.Wait()
		if got.Skipped != "" || !slices.Contains(got.MemoryIDs, dec.ID) || len(src.got()) != 1 {
			t.Fatalf("recall %+v calls %v", got, src.got())
		}
	}
}

func recordLine(v map[string]any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// 실제 읽기(transcript.Reader)를 단 요청 훅: 대화 기록의 작업 도중 메시지와 질문 카드 답이 그 세션의 발언으로 기록되고(V-2·V-3),
// 훅이 이미 기록한 요청을 기록에서 다시 읽어도 한 행이며(V-6), 도구 결과·작업 알림은 기록되지 않는다(V-4). 기록 파일이 아직
// 없거나 못 읽는 자리면 건너뛰고 회상은 그대로다(V-10).
func TestTrail_대화_기록의_경로를_세션의_읽은_위치에_남긴다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	dec := save(t, s, memory.SaveInput{Kind: memory.KindFact, Title: "금요일 배포 금지", Body: "주말 장애", Scope: memory.ScopeGlobal})
	e.withSource(transcript.Reader{})
	dir := t.TempDir()
	trail := filepath.Join(dir, "s-1.jsonl")
	a := e.adapter("s-1")
	// 세션의 첫 요청 때는 기록 파일이 아직 없다.
	if got := a.recall(host.OpRecall, map[string]any{"prompt": "금요일 배포 금지 맞나", "trail": trail}); !slices.Contains(got.MemoryIDs, dec.ID) {
		t.Fatalf("recall %+v", got)
	}
	e.svc.Wait()
	lines := []string{
		recordLine(map[string]any{"type": "user", "timestamp": "2026-12-11T12:00:00.000Z", "origin": map[string]any{"kind": "human"}, "turnOrigin": "human",
			"message": map[string]any{"role": "user", "content": "금요일 배포 금지 맞나"}}),
		recordLine(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "t-1", "name": "AskUserQuestion", "input": map[string]any{}}}}}),
		recordLine(map[string]any{"type": "user", "timestamp": "2026-12-11T12:01:00.000Z", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t-1", "content": "The user answered."}}},
			"toolUseResult": map[string]any{"questions": []any{map[string]any{"question": "언제 배포할까요?", "options": []any{map[string]any{"label": "목요일 오전에 배포한다"}}}},
				"answers": map[string]any{"언제 배포할까요?": "목요일 오전에 배포한다"}}}),
		recordLine(map[string]any{"type": "user", "timestamp": "2026-12-11T12:02:00.000Z", "toolUseResult": "x", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t-2", "content": "도구가 돌려준 결과 글이다"}}}}),
		recordLine(map[string]any{"type": "attachment", "timestamp": "2026-12-11T12:03:00.000Z", "attachment": map[string]any{"type": "queued_command",
			"prompt": "끝나면 결과만 짧게 알려 줘", "commandMode": "prompt", "origin": map[string]any{"kind": "human"}, "humanTurn": true}}),
		recordLine(map[string]any{"type": "queue-operation", "operation": "remove", "content": "끝나면 결과만 짧게 알려 줘"}),
		recordLine(map[string]any{"type": "user", "timestamp": "2026-12-11T12:04:00.000Z", "origin": map[string]any{"kind": "task-notification"},
			"message": map[string]any{"role": "user", "content": "<task-notification>작업 알림 글이다</task-notification>"}}),
	}
	if err := os.WriteFile(trail, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.recall(host.OpRecall, map[string]any{"prompt": "금요일 배포 금지 맞나", "trail": trail})
	e.svc.Wait()
	// 요청(훅과 기록이 한 행) + 카드 답 + 작업 도중 메시지
	if cur, found, err := s.TranscriptCursor("host-x", "s-1"); err != nil || !found || cur.Path != trail {
		t.Fatalf("cursor %+v %v %v", cur, found, err)
	}
	// 못 읽는 자리(폴더)도 건너뛴다(이 세션에 이미 보인 기억은 다시 싣지 않으므로 다른 세션으로 본다).
	if got := e.adapter("s-3").recall(host.OpRecall, map[string]any{"prompt": "금요일 배포 금지 맞나", "trail": dir}); !slices.Contains(got.MemoryIDs, dec.ID) {
		t.Fatalf("recall %+v", got)
	}
}

// 요청이 하나뿐인 세션의 기록 파일은 그 요청의 훅이 지난 뒤에야 생긴다. 다시 읽는 훅이 없어도 다음 정리의 재료에 그 말이 나온다.
func TestTrail_요청이_하나뿐인_세션의_말도_다음_정리가_읽는다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	e.withSource(transcript.Reader{})
	want := map[string]string{}
	for i := range memory.LearnMinSessions {
		id := fmt.Sprintf("s-%d", i)
		trail := filepath.Join(e.dir, id+".jsonl")
		a := e.adapter(id)
		a.recall(host.OpRecall, map[string]any{"prompt": "배포 순서를 정리해 줘", "trail": trail})
		e.svc.Wait()
		want[id] = "배포 순서를 정리해 줘 " + id
		line := recordLine(map[string]any{"type": "user", "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "origin": map[string]any{"kind": "human"}, "turnOrigin": "human",
			"message": map[string]any{"role": "user", "content": want[id]}})
		if err := os.WriteFile(trail, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := a.do(host.OpSessionEnd, nil); err != nil {
			t.Fatal(err)
		}
	}
	e.svc.Wait()
	s.Now = func() time.Time { return time.Now().Add(time.Hour) }
	tk, err := s.LearnAcquire("host-x")
	if err != nil {
		t.Fatal(err)
	}
	r := transcript.Reader{}
	m, err := s.LearnMaterial(tk.Ticket, memory.LearnOptions{
		Digest:    func(h, id string, w memory.LearnWindow) (memory.LearnDigest, error) { return r.Digest(s, h, id, w) },
		ChangedAt: func(h, id string) (int64, error) { return r.ChangedAt(s, h, id) },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ss := range m.Sessions {
		if ss.Digest != nil && slices.Equal(ss.Digest.Turns, []string{memory.LearnTurnUser + want[ss.Session]}) {
			delete(want, ss.Session)
		}
	}
	if len(want) != 0 {
		t.Fatalf("not given: %v (sessions %+v)", want, m.Sessions)
	}
}
