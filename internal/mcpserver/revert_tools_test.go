package mcpserver

// 명세 · orbit-mem 2판 15절(도구 표)·10절(되돌리기)·F-1, 19절 AC-1·10·14·15·41(도구 스키마)·37(v1 받기). 계획 T6.

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func ruleArgs(title, body string) map[string]any {
	return map[string]any{"kind": "rule", "appliesTo": "user", "topic": "답 말투", "title": title, "body": body, "source": quote(title)}
}

// AC-1: 사용자 말 출처 규칙을 AI가 인자 하나 없이 고치면 한 번에 새 판이 생기고 응답에 변경 id가 있다. AC-10: 그 변경을 memory_revert로
// 되돌리면 바꾸기 전 본문이고, 그 되돌리기를 다시 되돌리면 바뀐 본문이다.
func TestTool_고침_응답에_변경_id가_있고_memory_revert로_되돌리고_다시_되돌린다(t *testing.T) {
	cs, _ := connect(t)
	saved := saveMCP(t, cs, ruleArgs("답은 존댓말", "모든 답은 존댓말로 쓴다"))
	if saved.ChangeID == "" {
		t.Fatalf("저장 응답에 변경 id가 없다: %+v", saved)
	}
	var upd MemoryOut
	res := call(t, cs, "memory_update", map[string]any{"id": saved.Memory.ID, "body": "모든 답은 반말로 쓴다"}, &upd)
	if res.IsError || upd.ChangeID == "" || upd.Memory.Version != 2 || strings.Contains(text(res), "confirm") {
		t.Fatalf("고침: %s", text(res))
	}
	var r memory.RevertResult
	if res := call(t, cs, "memory_revert", map[string]any{"change": upd.ChangeID}, &r); res.IsError || r.ChangeID == "" {
		t.Fatalf("revert: %s", text(res))
	}
	var got GetOut
	call(t, cs, "memory_get", map[string]any{"ids": []string{saved.Memory.ID}, "full": true}, &got)
	if got.Items[0].Body != "모든 답은 존댓말로 쓴다" {
		t.Fatalf("되돌린 본문 %q", got.Items[0].Body)
	}
	if res := call(t, cs, "memory_revert", map[string]any{"change": r.ChangeID}, &r); res.IsError {
		t.Fatalf("되돌리기를 되돌림: %s", text(res))
	}
	call(t, cs, "memory_get", map[string]any{"ids": []string{saved.Memory.ID}, "full": true}, &got)
	if got.Items[0].Body != "모든 답은 반말로 쓴다" {
		t.Fatalf("다시 되돌린 본문 %q", got.Items[0].Body)
	}
}

// AC-14·15: 뒤에 다시 바뀐 기억의 변경은 거절하고 지금 판·대상 판·뒤의 변경 id를 보인다. restore로 그 판을 지정하면 새 판이다.
func TestTool_뒤에_바뀐_변경은_거절하고_restore는_새_판으로_복원한다(t *testing.T) {
	cs, _ := connect(t)
	saved := saveMCP(t, cs, ruleArgs("답은 존댓말", "존댓말"))
	var first, second MemoryOut
	call(t, cs, "memory_update", map[string]any{"id": saved.Memory.ID, "body": "반말"}, &first)
	call(t, cs, "memory_update", map[string]any{"id": saved.Memory.ID, "body": "짧게"}, &second)
	res := call(t, cs, "memory_revert", map[string]any{"change": first.ChangeID}, nil)
	if !res.IsError || !strings.Contains(text(res), second.ChangeID) {
		t.Fatalf("뒤의 변경 id를 보이지 않았다: %s", text(res))
	}
	var rest MemoryOut
	if res := call(t, cs, "memory_update", map[string]any{"id": saved.Memory.ID, "action": "restore", "version": 1}, &rest); res.IsError || rest.Memory.Version != 4 || rest.ChangeID == "" {
		t.Fatalf("restore: %s %+v", text(res), rest.Memory)
	}
	if rest.Memory.Body != "존댓말" {
		t.Fatalf("복원한 본문 %q", rest.Memory.Body)
	}
	if res := call(t, cs, "memory_update", map[string]any{"id": saved.Memory.ID, "action": "restore"}, nil); !res.IsError {
		t.Fatal("판 번호 없는 restore를 받았다")
	}
}

// AC-14: session은 그 세션의 변경을 모두 되돌린다. change와 session을 함께 주거나 둘 다 비우면 도구 오류다.
func TestTool_session으로_되돌리고_change와_session은_하나만_받는다(t *testing.T) {
	cs, _ := connectWith(t, Options{Project: appScope, ProjectLabel: "github.com/me/app", Session: "sess-9", Host: "claude"})
	a := saveMCP(t, cs, ruleArgs("답은 존댓말", "존댓말"))
	var r memory.RevertResult
	if res := call(t, cs, "memory_revert", map[string]any{"session": "sess-9"}, &r); res.IsError || len(r.Reverted) != 1 {
		t.Fatalf("session revert: %s", text(res))
	}
	var got GetOut
	call(t, cs, "memory_get", map[string]any{"ids": []string{a.Memory.ID}}, &got)
	if got.Items[0].State != memory.StateRemoved {
		t.Fatalf("상태 %q", got.Items[0].State)
	}
	for _, args := range []map[string]any{{}, {"change": "l-x", "session": "sess-9"}} {
		if res := call(t, cs, "memory_revert", args, nil); !res.IsError {
			t.Fatalf("%v를 받았다", args)
		}
	}
}

// 명세 T3이 넘긴 것: 저장의 links와 고침의 link·unlink는 저장·고침과 같은 변경 하나다.
func TestTool_links는_저장과_같은_변경이고_변경_하나로_되돌아간다(t *testing.T) {
	cs, s := connect(t)
	peer := saveMCP(t, cs, with(deployArgs("릴리스 노트는 Atlas", "노트는 Atlas에 쓴다"), "kind", "fact"))
	out := saveMCP(t, cs, with(deployArgs("배포는 화요일", "배포는 화요일에 한다"), "kind", "fact", "links", []map[string]any{{"id": peer.Memory.ID}}))
	e, err := s.LedgerEntry(out.ChangeID)
	if err != nil || e.ProposalKind == memory.ChangeLink || len(e.Before.Links) != 1 {
		t.Fatalf("저장 줄 %+v %v", e, err)
	}
	var u MemoryOut
	call(t, cs, "memory_update", map[string]any{"id": out.Memory.ID, "body": "배포는 수요일에 한다", "unlink": []map[string]any{{"id": peer.Memory.ID}}}, &u)
	if g, _ := s.Get(out.Memory.ID); len(g.Links) != 0 || u.ChangeID == "" {
		t.Fatalf("떼기: %+v change %q", g.Links, u.ChangeID)
	}
	var r memory.RevertResult
	call(t, cs, "memory_revert", map[string]any{"change": u.ChangeID}, &r)
	if g, _ := s.Get(out.Memory.ID); len(g.Links) != 1 || g.Body != "배포는 화요일에 한다" {
		t.Fatalf("한 변경으로 고침과 떼기가 함께 돌아와야 한다: %+v", g)
	}
}

// 명세 15절: remove는 치움(되살릴 수 있음), 걷어낸 action(confirm·stale·supersede)은 도구 오류다.
func TestTool_remove는_치움이고_걷어낸_action은_거절한다(t *testing.T) {
	cs, _ := connect(t)
	a := saveMCP(t, cs, ruleArgs("답은 존댓말", "존댓말"))
	var u MemoryOut
	if res := call(t, cs, "memory_update", map[string]any{"id": a.Memory.ID, "action": "remove", "reason": "낡음"}, &u); res.IsError || u.Memory.State != memory.StateRemoved || u.ChangeID == "" {
		t.Fatalf("remove: %s", text(res))
	}
	for _, act := range []string{"confirm", "stale", "supersede"} {
		if res := call(t, cs, "memory_update", map[string]any{"id": a.Memory.ID, "action": act}, nil); !res.IsError {
			t.Errorf("action %s를 받았다", act)
		}
	}
}

// AC-41(도구 스키마): 어느 도구의 입력 스키마에도 확인 인자와 resolve가 없다. F-1: 영구 삭제·감사 도구가 없다.
func TestSchema_확인_인자와_영구_삭제_도구가_없다(t *testing.T) {
	cs, _ := connect(t)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		b, _ := json.Marshal(tl.InputSchema)
		for _, bad := range []string{"userQuote", "confirmQuote", "directive", "resolve", "conflictsWith", "supersededBy"} {
			if strings.Contains(string(b), `"`+bad+`"`) {
				t.Errorf("%s의 입력 스키마에 %s가 있다", tl.Name, bad)
			}
		}
		switch tl.Name {
		case "memory_forget", "proposals", "proposal_decide":
			t.Errorf("도구 %s가 남아 있다", tl.Name)
		}
	}
	for _, name := range HostTools {
		if name == "memory_forget" || strings.HasPrefix(name, "proposal") {
			t.Errorf("host 도구에 %s가 있다", name)
		}
	}
}

// AC-37(v1 받기): 확인 필드는 무시하고 경고 한 줄, 옛 resolve·conflictsWith도 무시하고 경고, stale은 remove, 판 번호 없는 옛 restore는 아무것도
// 하지 않고 경고한다.
func TestCallV1_옛_인자를_무시하고_경고한다(t *testing.T) {
	_, s := connect(t)
	tools := NewTools(s, Options{Project: appScope, ProjectLabel: "github.com/me/app", Actor: memory.ActorAI})
	save := ruleArgs("답은 존댓말", "존댓말")
	save["confirmQuote"], save["directive"], save["resolve"] = "yes", true, "add"
	b, _ := json.Marshal(save)
	out, err := tools.CallV1("memory_save", b, "host-x", "s-1")
	so, ok := out.(SaveOut)
	if err != nil || !ok || !so.Saved || so.ChangeID == "" {
		t.Fatalf("v1 save: %+v %v", out, err)
	}
	if w := strings.Join(so.Warnings, "\n"); !strings.Contains(w, "confirmQuote") || !strings.Contains(w, "directive") || !strings.Contains(w, "resolve") {
		t.Fatalf("경고: %v", so.Warnings)
	}
	id := so.Memory.ID
	call := func(args map[string]any) MemoryOut {
		t.Helper()
		args["id"] = id
		b, _ := json.Marshal(args)
		o, err := tools.CallV1("memory_update", b, "host-x", "s-1")
		if err != nil {
			t.Fatal(err)
		}
		return o.(MemoryOut)
	}
	up := call(map[string]any{"body": "반말", "userQuote": "반말로 바꿔"})
	if up.Memory.Body != "반말" || !strings.Contains(strings.Join(up.Warnings, ""), "userQuote") {
		t.Fatalf("v1 update: %+v", up)
	}
	r := call(map[string]any{"action": "restore"})
	if r.Memory.Version != up.Memory.Version || !strings.Contains(strings.Join(r.Warnings, ""), "restore") {
		t.Fatalf("옛 restore는 아무것도 하지 않고 경고해야 한다: %+v", r)
	}
	st := call(map[string]any{"action": "stale"})
	if st.Memory.State != memory.StateRemoved || !strings.Contains(strings.Join(st.Warnings, ""), "stale") {
		t.Fatalf("옛 stale: %+v", st)
	}
	if _, err := tools.CallV1("memory_update", []byte(`{"id":"`+id+`","action":"supersede","supersededBy":"m-x"}`), "host-x", "s-1"); err == nil {
		t.Fatal("옛 supersede를 받았다")
	}
}

// 검토 H-2: memory_update의 모든 갈래(pin·unpin·reviewed·restore·remove)가 변경 id를 돌려주고, 그 id로 되돌린다.
func TestTool_모든_update_갈래의_응답에_변경_id가_있다(t *testing.T) {
	cs, _ := connect(t)
	a := saveMCP(t, cs, with(ruleArgs("답은 존댓말", "존댓말"), "appliesTo", "user"))
	for _, act := range []string{"pin", "unpin", "reviewed", "restore", "remove"} {
		var u MemoryOut // 갈래마다 새로 선언한다: 앞 갈래의 changeId가 남아 통과하지 않게
		args := map[string]any{"id": a.Memory.ID, "action": act}
		if act == "restore" {
			args["version"] = 1
		}
		if res := call(t, cs, "memory_update", args, &u); res.IsError || u.ChangeID == "" {
			t.Fatalf("%s: %s %+v", act, text(res), u)
		}
	}
}

// 검토 M-2: pin·unpin·reviewed·restore와 link·unlink를 함께 주면 도구 오류다(edit·remove만 연결을 같은 변경에 싣는다).
func TestTool_pin_같은_갈래와_연결을_함께_주면_거절한다(t *testing.T) {
	cs, _ := connect(t)
	a := saveMCP(t, cs, ruleArgs("답은 존댓말", "존댓말"))
	b := saveMCP(t, cs, with(deployArgs("배포는 화요일", "배포는 화요일"), "kind", "fact"))
	for _, act := range []string{"pin", "unpin", "reviewed", "restore"} {
		args := map[string]any{"id": a.Memory.ID, "action": act, "version": 1, "link": []map[string]any{{"id": b.Memory.ID}}}
		if res := call(t, cs, "memory_update", args, nil); !res.IsError || !strings.Contains(text(res), "link") {
			t.Errorf("%s+link를 받았다: %s", act, text(res))
		}
	}
}

// 검토 H-2: memory_get history의 각 판에 그 판을 만든 변경 id가 있다.
func TestTool_get_history에_판마다_변경_id가_있다(t *testing.T) {
	cs, _ := connect(t)
	a := saveMCP(t, cs, ruleArgs("답은 존댓말", "존댓말"))
	var u MemoryOut
	call(t, cs, "memory_update", map[string]any{"id": a.Memory.ID, "body": "반말"}, &u)
	var got GetOut
	call(t, cs, "memory_get", map[string]any{"ids": []string{a.Memory.ID}, "history": true}, &got)
	h := got.History[a.Memory.ID]
	if len(h) != 2 || h[0].ChangeID != a.ChangeID || h[1].ChangeID != u.ChangeID {
		t.Fatalf("history %+v, want %s %s", h, a.ChangeID, u.ChangeID)
	}
}

// 검토 L-4: 같은 idempotencyKey의 재시도는 처음 호출의 변경 id를 싣고 원장에 줄을 더하지 않는다.
func TestTool_같은_키_재시도는_처음의_변경_id를_싣고_줄을_더하지_않는다(t *testing.T) {
	cs, s := connect(t)
	peer := saveMCP(t, cs, with(deployArgs("릴리스 노트는 Atlas", "노트"), "kind", "fact"))
	args := with(ruleArgs("답은 존댓말", "존댓말"), "idempotencyKey", "k-1", "links", []map[string]any{{"id": peer.Memory.ID}})
	first := saveMCP(t, cs, args)
	n, _ := s.Ledger(memory.LedgerFilter{})
	again := saveMCP(t, cs, args)
	m, _ := s.Ledger(memory.LedgerFilter{})
	if first.ChangeID == "" || again.ChangeID != first.ChangeID || len(m) != len(n) {
		t.Fatalf("first %q again %q 줄 %d→%d", first.ChangeID, again.ChangeID, len(n), len(m))
	}
}

// 검토 M-1: states 설명은 2판 이름이다.
func TestSchema_states_설명은_2판_이름이다(t *testing.T) {
	cs, _ := connect(t)
	res, _ := cs.ListTools(context.Background(), nil)
	for _, tl := range res.Tools {
		if tl.Name != "memory_find" {
			continue
		}
		b, _ := json.Marshal(tl.InputSchema)
		for _, want := range []string{"current", "superseded", "removed"} {
			if !strings.Contains(string(b), want) {
				t.Errorf("states 설명에 %s가 없다", want)
			}
		}
		if strings.Contains(string(b), "candidate·confirmed·stale(기본") {
			t.Error("옛 states 설명이 남았다")
		}
	}
}

// 검토 M-3: v1 resolve — supersede:<id>는 supersedes로, skip은 아무것도 쓰지 않고, update:<id>는 그 기억의 edit로 옮긴다.
func TestCallV1_resolve를_0_22_뜻대로_옮긴다(t *testing.T) {
	_, s := connect(t)
	tools := NewTools(s, Options{Project: appScope, ProjectLabel: "github.com/me/app", Actor: memory.ActorAI})
	old, err := tools.Save(SaveIn{Kind: "fact", Title: "배포는 화요일", Source: SourceIn{Kind: "session", Ref: "t:1"}})
	if err != nil {
		t.Fatal(err)
	}
	do := func(in map[string]any) SaveOut {
		t.Helper()
		b, _ := json.Marshal(in)
		out, err := tools.CallV1("memory_save", b, "h", "s")
		if err != nil {
			t.Fatal(err)
		}
		return out.(SaveOut)
	}
	n0, _ := s.Ledger(memory.LedgerFilter{})
	sk := do(map[string]any{"kind": "fact", "title": "새 것", "source": map[string]any{"kind": "session", "ref": "t:1"}, "resolve": "skip"})
	n1, _ := s.Ledger(memory.LedgerFilter{})
	if !sk.Skipped || sk.Saved || len(n1) != len(n0) || !strings.Contains(strings.Join(sk.Warnings, ""), "skip") {
		t.Fatalf("skip: %+v 줄 %d→%d", sk, len(n0), len(n1))
	}
	up := do(map[string]any{"kind": "fact", "title": "배포는 수요일", "body": "수요일", "source": map[string]any{"kind": "session", "ref": "t:1"}, "resolve": "update:" + old.Memory.ID})
	if !up.Saved || up.Memory.ID != old.Memory.ID || up.Memory.Title != "배포는 수요일" || up.ChangeID == "" {
		t.Fatalf("update: %+v", up)
	}
	sup := do(map[string]any{"kind": "fact", "title": "배포는 목요일", "source": map[string]any{"kind": "session", "ref": "t:1"}, "resolve": "supersede:" + old.Memory.ID})
	if !slices.Contains(sup.Superseded, old.Memory.ID) {
		t.Fatalf("supersede가 supersedes로 옮겨지지 않았다: %+v", sup)
	}
	// 검토 R-2: 옮긴 resolve에는 「무시했습니다」 경고를 달지 않고 옮겼다는 경고 하나만 단다.
	for name, w := range map[string][]string{"skip": sk.Warnings, "update": up.Warnings, "supersede": sup.Warnings} {
		var moved int
		for _, x := range w {
			if strings.Contains(x, "resolve") && strings.Contains(x, "무시했습니다") && !strings.Contains(x, "skip") {
				t.Errorf("%s: 옮긴 resolve에 무시 경고가 있다: %q", name, x)
			}
			if strings.Contains(x, "resolve") {
				moved++
			}
		}
		if moved != 1 {
			t.Errorf("%s: resolve 경고 %d개(1이어야 함): %v", name, moved, w)
		}
	}
}

// 검토 R-4: 키 기록이 처음 호출의 변경 id를 함께 들고 있어, 같은 기억을 다른 변경이 고친 뒤 재시도해도 처음 변경 id를 싣는다
// (시각으로 짐작하지 않는다: 처음 줄의 시각을 멀리 옮겨도 같다).
func TestTool_재시도는_사이에_다른_변경이_있어도_처음의_변경_id를_싣는다(t *testing.T) {
	cs, s := connect(t)
	args := with(ruleArgs("답은 존댓말", "존댓말"), "idempotencyKey", "k-exact")
	first := saveMCP(t, cs, args)
	if _, err := s.DB().Exec(`UPDATE ledger SET at=at-60000 WHERE id=?`, first.ChangeID); err != nil {
		t.Fatal(err)
	}
	var u MemoryOut
	call(t, cs, "memory_update", map[string]any{"id": first.Memory.ID, "body": "반말"}, &u)
	again := saveMCP(t, cs, args)
	if again.ChangeID != first.ChangeID || again.ChangeID == u.ChangeID {
		t.Fatalf("again %q first %q between %q", again.ChangeID, first.ChangeID, u.ChangeID)
	}
}
