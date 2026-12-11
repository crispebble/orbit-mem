package host_test

import (
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/inject"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 잠금은 회상을 다 계산한 뒤에 잡는다: 계산이 한도를 넘겨 시간 초과가 되면 표가 잡히지 않는다(표만 잡혀 만료되는 일이 없다).
// 다른 연결이 쓰기 잠금을 쥐고 있어 사람 말 기록이 늦어지게 해서 계산을 한도 너머로 민다.
func TestRecall_계산이_시간_초과면_잠금을_잡지_않는다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	makeDue(t, s)
	a := e.adapter("S1")
	a.opts.CleanupAgent = true
	started(a, host.SourceStartup)
	e.cfg.HostTimeouts = map[string]string{"recall": "100ms"}
	tx, err := s.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO meta(key,value) VALUES('test.hold','1')`); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(250 * time.Millisecond)
		_ = tx.Rollback()
	}()
	if _, herr := a.do(host.OpRecall, map[string]any{"prompt": "배포 순서를 정리해 줘"}); herr == nil || herr.Code != host.CodeTimeout {
		t.Fatalf("시간 초과여야 한다(시험 전제): %v", herr)
	}
	e.svc.Wait()
	if n := liveRuns(t, s); n != 0 {
		t.Fatalf("시간 초과인데 잠금이 잡혔다: %d", n)
	}
	// 같은 요청이 제때 끝나면 지시가 실리고 잠금이 하나 잡힌다(둘은 늘 함께다).
	e.cfg.HostTimeouts = nil
	r := a.recall(host.OpRecall, map[string]any{"prompt": "배포 순서를 정리해 줘"})
	if instructionOf(t, r) == "" || liveRuns(t, s) != 1 {
		t.Fatalf("지시 %q 잠금 %d", r.Text, liveRuns(t, s))
	}
}

// 지시가 붙은 회상도 훅 한도 안이다(회상 몫에서 지시 줄을 뺀다).
func TestRecall_지시가_붙어도_훅_한도_안이다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	for i := range 8 {
		save(t, s, memory.SaveInput{Kind: memory.KindFact, Title: "금요일 배포 금지 " + strings.Repeat("가", i+1), Body: strings.Repeat("주말 장애 ", 60), Scope: memory.ScopeGlobal})
	}
	makeDue(t, s)
	a := e.adapter("S1")
	a.opts.CleanupAgent = true
	started(a, host.SourceStartup)
	r := a.recall(host.OpRecall, map[string]any{"prompt": "금요일 배포 금지 맞나"})
	if instructionOf(t, r) == "" || r.Budget.Chars > inject.MaxHookRunes || r.Budget.Chars != len([]rune(r.Text)) || len(r.MemoryIDs) == 0 {
		t.Fatalf("한도 %d, 글자 %d, 기억 %d", inject.MaxHookRunes, r.Budget.Chars, len(r.MemoryIDs))
	}
}
