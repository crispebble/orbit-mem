package host_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 조립 지점이 LocalFiles를 켜지 않은 Service(서버)는 memory_revert로 원장에 적힌 경로의 파일을 쓰지 않는다.
func TestCall_LocalFiles를_켜지_않으면_파일_줄을_되돌리지_않는다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	s.LocalFiles = true
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	if err := os.WriteFile(path, []byte("옛\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := s.Propose(memory.ProposalInput{Kind: memory.ProposalApplyFile, Title: "반영", Payload: memory.Payload{Path: path, Content: "새\n"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Decide(memory.DecideInput{ID: p.ID, Decision: "approve"})
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"change": res.LedgerID})
	revert := func() *host.Error {
		_, herr := e.adapter("s-1").do(host.OpCall, map[string]any{"name": "memory_revert", "args": json.RawMessage(args)})
		return herr
	}
	read := func() string { b, _ := os.ReadFile(path); return string(b) }

	local := e.svc
	e.svc = host.New(host.Setup{DB: e.db, LoadConfig: func() (config.Config, error) { return e.cfg, nil }})
	t.Cleanup(e.svc.Wait)
	if herr := revert(); herr == nil || read() != "새\n" {
		t.Fatalf("서버: %v, 파일 %q", herr, read())
	}
	e.svc = local
	if herr := revert(); herr != nil || read() != "옛\n" {
		t.Fatalf("로컬(대조): %v, 파일 %q", herr, read())
	}
}
