package host_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

var errNoRoom = errors.New("자리가 없다")

func noRoom(int64) error { return errNoRoom }

// 로컬 제품은 아무것도 재지 않는다: 호스트가 연 저장소에 Room이 없다.
func TestRoom_주지_않으면_저장소에_걸리지_않는다(t *testing.T) {
	e := newEnv(t)
	testtier.Heavy(t, "SQLite")
	e.store()
	opened := 0
	svc := host.New(host.Setup{DB: e.db, LocalFiles: true, Upkeep: host.UpkeepFunc(func(s *memory.Store, _ config.Config) {
		opened++
		if s.Room != nil || s.RemovalRoom != nil {
			t.Error("로컬 저장소에 Room이 걸렸다")
		}
	})})
	a := e.adapter("S")
	a.svc = svc
	started(a, host.SourceStartup)
	svc.Wait()
	if opened != 1 {
		t.Fatalf("저장소를 본 횟수 %d", opened)
	}
}

// 지표를 켜면 찾기도 기록을 남긴다(memory.Store.Collecting, RecordMetric): 자리가 없으면 그 기록만 빠진다.
func TestRoom_자리가_없어도_찾기와_읽기는_되고_쓰기는_까닭을_말한다(t *testing.T) {
	e := newEnv(t)
	e.cfg.Metrics = true
	s := e.store()
	m := save(t, s, memory.SaveInput{Kind: memory.KindFact, Title: "배포는 아침에 한다", Scope: memory.ScopeGlobal})
	used, err := s.Used()
	if err != nil {
		t.Fatal(err)
	}
	a := e.adapter("S")
	a.opts = host.Options{Room: noRoom}
	call := func(name string, args map[string]any) *host.Error {
		_, herr := a.do(host.OpCall, map[string]any{"name": name, "args": args})
		return herr
	}
	for name, args := range map[string]map[string]any{"memory_find": {"query": "배포"}, "memory_get": {"ids": []string{m.ID}}} {
		if herr := call(name, args); herr != nil {
			t.Errorf("%s: %v", name, herr)
		}
	}
	herr := call("memory_update", map[string]any{"id": m.ID, "body": "바뀐 글"})
	if herr == nil || herr.Code != host.CodeTool || !strings.Contains(herr.Message, errNoRoom.Error()) {
		t.Errorf("고침: %+v", herr)
	}
	if herr := call("memory_update", map[string]any{"id": m.ID, "action": "remove"}); herr == nil {
		t.Error("RemovalRoom 없이 치웠다")
	}
	e.svc.Wait()
	if evs := events(t, s); len(evs) != 0 || len(s.MetricPeriods()) != 0 {
		t.Errorf("남은 기록 %v %v", evs, s.MetricPeriods())
	}
	if now, err := s.Used(); err != nil || now != used {
		t.Errorf("크기 %d → %d %v", used, now, err)
	}
	a.opts.RemovalRoom = func(int64) error { return nil }
	if herr := call("memory_update", map[string]any{"id": m.ID, "action": "remove"}); herr != nil {
		t.Errorf("치우기: %v", herr)
	}
}
