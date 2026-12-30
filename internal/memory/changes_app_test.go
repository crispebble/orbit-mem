package memory

// 「바뀐 것」과 앱. 앱이 고친 사용자의 기억은 인용이 낮춰져 사용자의 말로 읽히지 않는다. 그래도 컴퓨터나 사람이 다른 글을 줄 때까지 그
// 변경은 모두 알린다: 사용자의 기억이 말없이 바뀌고 없어지면 안 된다.

import (
	"slices"
	"testing"
	"time"
)

// notices is a store with a rule of the user's words, and the hands that write to it.
type notices struct {
	pc, app hand
	id      string
}

func watched(t *testing.T) notices {
	t.Helper()
	s, m := ruled(t)
	n := notices{pc: hand{t: t, s: s}, app: hand{t: t, s: s, app: true}, id: m.ID}
	n.told()
	return n
}

// told is what the next session start tells of the rule, oldest first, marking it as seen.
func (n notices) told() []string {
	n.app.t.Helper()
	view, err := n.pc.s.ChangesFor("claude")
	if err != nil {
		n.app.t.Fatal(err)
	}
	if err := n.pc.s.SetChangeSeen("claude", ChangeSeen{Row: view.Head, Session: "다른 세션"}); err != nil {
		n.app.t.Fatal(err)
	}
	var out []string
	for _, l := range view.Lines {
		if l.Memory == n.id {
			out = append(out, string(l.Label))
		}
	}
	slices.Reverse(out)
	return out
}

func TestChangesFor_앱이_고친_사용자의_기억은_다른_글을_받을_때까지_알린다(t *testing.T) {
	remove := UpdateInput{State: ptr(StateRemoved)}
	for _, c := range []struct {
		name  string
		steps []func(n notices)
		want  []string
	}{
		{"앱이 고치고 또 고치고 치움", []func(n notices){
			func(n notices) { n.app.edit(n.id, "앱의 글.") },
			func(n notices) { n.app.edit(n.id, "앱의 둘째 글.") },
			func(n notices) { n.app.update(UpdateInput{ID: n.id, State: remove.State}) },
		}, []string{"edit", "edit", "remove"}},
		{"앱이 고친 것을 대체함", []func(n notices){
			func(n notices) { n.app.edit(n.id, "앱의 글.") },
			func(n notices) { n.app.save(aiLearns(KindRule, "배포는 언제나 한다", "배포")) },
		}, []string{"edit", "supersede"}},
		{"컴퓨터가 다른 글을 주면 거기까지", []func(n notices){
			func(n notices) { n.app.edit(n.id, "앱의 글.") },
			func(n notices) { n.pc.edit(n.id, "컴퓨터의 글.") },
			func(n notices) { n.app.edit(n.id, "앱의 둘째 글.") },
		}, []string{"edit", "edit"}},
		{"사람이 다른 글을 주면 거기까지", []func(n notices){
			func(n notices) { n.app.edit(n.id, "앱의 글.") },
			func(n notices) {
				if _, _, err := n.pc.s.UpdateWith(UpdateInput{ID: n.id, Body: ptr("사람의 글."), Who: Who{Actor: ActorUser, Channel: ChannelCLI}}); err != nil {
					n.pc.t.Fatal(err)
				}
			},
			func(n notices) { n.app.edit(n.id, "앱의 둘째 글.") },
		}, []string{"edit"}},
		{"컴퓨터가 앱의 앞 글로 되돌린 것은 다른 글을 준 것이 아님", []func(n notices){
			func(n notices) { n.app.edit(n.id, "앱의 글.") },
			func(n notices) { n.pc.revert(n.app.edit(n.id, "앱의 둘째 글.")) },
			func(n notices) { n.app.edit(n.id, "앱의 셋째 글.") },
		}, []string{"edit", "edit", "edit", "edit"}},
		{"컴퓨터가 자리만 바꾼 것도 아님", []func(n notices){
			func(n notices) { n.app.edit(n.id, "앱의 글.") },
			func(n notices) { n.pc.update(UpdateInput{ID: n.id, Topic: ptr("다른 주제")}) },
			func(n notices) { n.app.edit(n.id, "앱의 둘째 글.") },
		}, []string{"edit", "edit", "edit"}},
		{"되돌린 앱의 고침을 컴퓨터가 되살린 뒤", []func(n notices){
			func(n notices) { n.pc.revert(n.pc.revert(n.app.edit(n.id, "앱의 글."))) },
			func(n notices) { n.app.edit(n.id, "앱의 둘째 글.") },
		}, []string{"edit", "edit", "edit", "edit"}},
		{"앱의 고침을 되돌리면 다시 사용자의 말", []func(n notices){
			func(n notices) { n.pc.revert(n.app.edit(n.id, "앱의 글.")) },
			func(n notices) { n.pc.edit(n.id, "컴퓨터의 글.") },
			func(n notices) { n.pc.edit(n.id, "컴퓨터의 둘째 글.") },
		}, []string{"edit", "edit", "edit", "edit"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			once, each := watched(t), watched(t)
			var got []string
			for _, step := range c.steps {
				step(once)
				step(each)
				got = append(got, each.told()...)
			}
			if all := once.told(); !slices.Equal(all, c.want) {
				t.Errorf("한 번에: %v, 바란 것 %v", all, c.want)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("변경마다 세션이 시작됨: %v, 바란 것 %v", got, c.want)
			}
		})
	}
}

// 붙인 인용을 컴퓨터가 거두면 그 기억은 더는 사용자의 말에서 온 것이 아니다.
func TestChangesFor_컴퓨터가_인용을_거둔_기억은_더_알리지_않는다(t *testing.T) {
	for _, first := range []bool{true, false} { // 앱의 고침을 이미 알렸다
		pc, app, id := learned(t, false, textPC)
		n := notices{pc: pc, app: app, id: id}
		n.told()
		added := pc.quote(id)
		app.edit(id, textApp)
		if first {
			if got := n.told(); !slices.Equal(got, []string{"edit"}) {
				t.Errorf("앱의 고침: %v", got)
			}
		}
		pc.revert(added)
		app.edit(id, "앱의 둘째 글.")
		want := []string{"edit"}
		if first {
			want = nil
		}
		if got := n.told(); !slices.Equal(got, want) {
			t.Errorf("거둔 뒤(앞을 알림 %v): %v, 바란 것 %v", first, got, want)
		}
	}
}

func TestAudit_이미_지난_앱의_첫_고침_뒤의_변경도_감사에_나온다(t *testing.T) {
	n := watched(t)
	n.app.edit(n.id, "앱의 글.")
	at := n.pc.s.Now().Add(30 * 24 * time.Hour)
	n.pc.s.Now = func() time.Time { at = at.Add(time.Minute); return at }
	second := n.app.edit(n.id, "앱의 둘째 글.")
	au, err := n.pc.s.Audit(AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(au.Changes) != 1 || au.Changes[0].LedgerID != second {
		t.Errorf("감사 목록 %+v, %s만 있어야 한다", au.Changes, second)
	}
}
