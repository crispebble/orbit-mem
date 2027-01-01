package mcpserver

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 끝 기준 1~3: 저장할 때 잇고, 고칠 때 잇고 떼며, memory_get이 양쪽에서 연결을 보인다.
func TestLinks_저장_고치기_읽기(t *testing.T) {
	cs, s := connect(t)
	src := map[string]any{"kind": "session", "ref": "claude:abc"}
	var a, b, c MemoryOut
	call(t, cs, "memory_save", map[string]any{"kind": "decision", "title": "기억 그래프는 명시 연결과 파생으로", "topic": "기억 그래프 선", "source": src}, &a)
	call(t, cs, "memory_save", map[string]any{"kind": "lesson", "title": "같은 태그를 쌍으로 이으면 선이 수만 개", "source": src,
		"links": []map[string]any{{"id": a.Memory.ID, "note": "같은 결정의 측정 근거"}}}, &b)
	if len(b.Memory.Links) != 1 || b.Memory.Links[0].MemoryID != a.Memory.ID || b.Memory.Links[0].Origin != "ai" {
		t.Fatalf("저장 응답의 연결: %+v", b.Memory.Links)
	}
	var got GetOut
	call(t, cs, "memory_get", map[string]any{"ids": []string{a.Memory.ID}}, &got)
	if want := "같은 태그를 쌍으로 이으면 선이 수만 개 — " + b.Memory.ID; len(got.Items[0].Links) != 1 || got.Items[0].Links[0] != want {
		t.Fatalf("반대쪽에서 본 연결: %+v", got.Items[0].Links)
	}
	// 연결 이유는 full일 때 줄 끝에 붙는다
	var whole GetOut
	call(t, cs, "memory_get", map[string]any{"ids": []string{a.Memory.ID}, "full": true}, &whole)
	if want := "같은 태그를 쌍으로 이으면 선이 수만 개 — " + b.Memory.ID + " · 같은 결정의 측정 근거"; len(whole.Items[0].Links) != 1 || whole.Items[0].Links[0] != want {
		t.Fatalf("full로 본 연결: %+v", whole.Items[0].Links)
	}

	// 같은 제목으로 다시 저장하면 있던 기억에 합쳐지고, 그 기억에 잇는다
	call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": "reader는 기억 DB를 열지 않았다", "source": src}, &c)
	var again MemoryOut
	call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": "reader는 기억 DB를 열지 않았다", "source": src,
		"links": []map[string]any{{"id": a.Memory.ID}}}, &again)
	if again.Memory.ID != c.Memory.ID || len(again.Memory.Links) != 1 {
		t.Fatalf("합쳐진 기억에 잇기: %s %+v", again.Memory.ID, again.Memory.Links)
	}

	// 연결만 바꾸면 판이 오르지 않는다
	var upd MemoryOut
	call(t, cs, "memory_update", map[string]any{"id": c.Memory.ID, "link": []map[string]any{{"id": b.Memory.ID, "note": "측정"}},
		"unlink": []map[string]any{{"id": a.Memory.ID, "reason": "직접 관련 없음"}}}, &upd)
	if upd.Memory.Version != again.Memory.Version || len(upd.Memory.Links) != 1 || upd.Memory.Links[0].MemoryID != b.Memory.ID {
		t.Fatalf("연결만 바꾸기: 판 %d→%d, %+v", again.Memory.Version, upd.Memory.Version, upd.Memory.Links)
	}
	// 고치기와 함께 쓰면 고치기는 판을 올리고 연결도 바뀐다
	var both MemoryOut
	call(t, cs, "memory_update", map[string]any{"id": c.Memory.ID, "expectedVersion": upd.Memory.Version, "body": "work.db만 연다",
		"unlink": []map[string]any{{"id": b.Memory.ID}}}, &both)
	if both.Memory.Version != upd.Memory.Version+1 || len(both.Memory.Links) != 0 {
		t.Fatalf("고치기와 떼기: %+v", both.Memory)
	}
	if ls, _ := s.LinksOf(b.Memory.ID); len(ls) != 1 {
		t.Errorf("b의 남은 연결: %+v", ls)
	}
}

func TestLinks_잘못된_연결은_아무것도_바꾸지_않고_거절(t *testing.T) {
	cs, s := connect(t)
	src := map[string]any{"kind": "session", "ref": "claude:abc"}
	var a MemoryOut
	call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": "A", "source": src}, &a)
	res := call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": "B", "source": src, "links": []map[string]any{{"id": "m-없음"}}}, nil)
	if !res.IsError || !strings.Contains(text(res), "m-없음") {
		t.Fatalf("없는 기억: %s", text(res))
	}
	if n, _ := s.Count(); n != 1 {
		t.Errorf("거절했는데 기억이 저장됐습니다: %d", n)
	}
	res = call(t, cs, "memory_update", map[string]any{"id": a.Memory.ID, "body": "고침", "link": []map[string]any{{"id": a.Memory.ID}}}, nil)
	if !res.IsError {
		t.Fatal("자기 자신과 잇기를 받았습니다")
	}
	if m, _ := s.Get(a.Memory.ID); m.Version != a.Memory.Version {
		t.Error("거절했는데 고치기가 들어갔습니다")
	}
}

// 빈 id(이름을 잘못 쓴 칸도 빈 id로 온다)는 자기 자신이 아니라 빈 것이다.
func TestLinks_연결할_기억의_id가_비면_비었다고_말하고_아무것도_바꾸지_않는다(t *testing.T) {
	cs, s := connect(t)
	src := map[string]any{"kind": "session", "ref": "claude:abc"}
	var a MemoryOut
	call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": "A", "source": src}, &a)
	empty := []map[string]any{{"id": "", "note": "까닭"}}
	for name, in := range map[string]struct {
		tool string
		args map[string]any
	}{
		"저장":           {"memory_save", map[string]any{"kind": "fact", "title": "B", "source": src, "links": empty}},
		"고침과 잇기":       {"memory_update", map[string]any{"id": a.Memory.ID, "body": "고침", "link": empty}},
		"잇기만":          {"memory_update", map[string]any{"id": a.Memory.ID, "link": empty}},
		"고침과 떼기":       {"memory_update", map[string]any{"id": a.Memory.ID, "body": "고침", "unlink": []map[string]any{{"id": ""}}}},
		"떼기만(빈칸뿐인 id)": {"memory_update", map[string]any{"id": a.Memory.ID, "unlink": []map[string]any{{"id": " "}}}},
	} {
		if res := call(t, cs, in.tool, in.args, nil); !res.IsError || !strings.Contains(text(res), "연결할 기억의 id가 비었습니다") {
			t.Errorf("%s: %s", name, text(res))
		}
	}
	if n, _ := s.Count(); n != 1 {
		t.Errorf("거절했는데 기억이 저장됐습니다: %d", n)
	}
	if m, _ := s.Get(a.Memory.ID); m.Version != a.Memory.Version {
		t.Error("거절했는데 고치기가 들어갔습니다")
	}
}

// 끝 기준 4: AI 호스트의 안내가 저장할 때 관련 기억을 잇고 memory_get의 links를 따라가라고 말한다.
func TestLinks_안내(t *testing.T) {
	cs, _ := connect(t)
	ins := cs.InitializeResult().Instructions
	for _, want := range []string{"links로 잇는다", "memory_get의 links"} {
		if !strings.Contains(ins, want) {
			t.Errorf("안내에 %q가 없습니다:\n%s", want, ins)
		}
	}
}

// 서버의 기억을 고칠 때도 이 컴퓨터가 먼저 본다: 비밀 값과 빈 연결은 서버로 나가지 않는다.
func TestCloudUpdate_거절할_입력은_서버로_보내지_않는다(t *testing.T) {
	local, _ := lateTools(t)
	db := filepath.Join(t.TempDir(), "space.db")
	there, err := memory.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	m, err := there.Save(memory.SaveInput{Kind: memory.KindFact, Title: "서버의 기억", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceWork}})
	there.Close()
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	tools := NewTools(local.h.s, Options{Actor: memory.ActorAI, TrustLimit: memory.TrustAgent, Project: "project:github.com/me/app", Cloud: func() (Cloud, bool) {
		return Cloud{DB: db, Send: func(Sending) (json.RawMessage, error) { sent++; return json.RawMessage(`{}`), nil }}, true
	}})
	if _, err := tools.Update(UpdateIn{ID: m.ID, AppliesTo: "repo:github.com/me/app"}); err != nil || sent != 1 {
		t.Fatalf("보통의 고침: %v, 보낸 것 %d", err, sent)
	}
	for want, in := range map[string]UpdateIn{
		"비밀": {ID: m.ID, AppliesTo: "repo:github.com/me/ghp_abcdefghijklmnopqrstuvwxyz0123"},
		"연결할 기억의 id가 비었습니다": {ID: m.ID, Unlink: []UnlinkIn{{}}},
	} {
		if _, err := tools.Update(in); err == nil || !strings.Contains(err.Error(), want) || sent != 1 {
			t.Errorf("%s: %v, 보낸 것 %d", want, err, sent)
		}
	}
}
