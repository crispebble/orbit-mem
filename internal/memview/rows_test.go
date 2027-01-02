package memview

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// korean은 화면의 say이고, 두 언어에 없는 글을 부르면 시험이 실패한다.
func korean(t *testing.T) Say {
	return func(key string, args ...any) string {
		t.Helper()
		en, ko := i18n.TIn(i18n.EN, key, args...), i18n.TIn(i18n.KO, key, args...)
		if !strings.HasPrefix(key, "web.memory.") || strings.HasPrefix(en, key) || strings.HasPrefix(ko, key) {
			t.Errorf("글이 없는 키 %q", key)
		}
		if strings.Contains(en+ko, "%!") {
			t.Errorf("%q의 자리가 어긋난다: %q %q", key, en, ko)
		}
		return ko
	}
}

func mem(id, title, body string, edit ...func(*memory.Memory)) memory.Memory {
	m := memory.Memory{ID: id, Title: title, Body: body, State: memory.StateCurrent, Scope: "global", Kind: memory.KindFact, Version: 1}
	for _, f := range edit {
		f(&m)
	}
	return m
}

// next는 m의 다음 버전이다.
func next(m memory.Memory, edit ...func(*memory.Memory)) memory.Memory {
	m.Version++
	for _, f := range edit {
		f(&m)
	}
	return m
}

func line(kind string, before []memory.Memory, after ...memory.Memory) memory.LedgerChange {
	c := memory.LedgerChange{After: map[string]memory.Memory{}}
	c.ID, c.ProposalKind, c.TargetKind, c.Channel = "l-1", kind, memory.TargetMemory, memory.ChannelConversation
	c.Before.Memories = before
	had := map[string]bool{}
	for _, m := range before {
		had[m.ID] = true
	}
	for _, m := range after {
		c.After[m.ID] = m
		c.Targets = append(c.Targets, m.ID)
		if !had[m.ID] && m.Version == 1 {
			c.Before.Created = append(c.Before.Created, m.ID)
		}
	}
	return c
}

var live = memory.ChangeStanding{Live: true, Last: memory.LedgerHead{ID: "l-1"}}

func superseded(by string) func(*memory.Memory) {
	return func(m *memory.Memory) { m.State, m.SupersededBy = memory.StateSuperseded, by }
}

func removed(why string) func(*memory.Memory) {
	return func(m *memory.Memory) { m.State, m.StaleReason = memory.StateRemoved, why }
}

func brief(rows []Row) (out []string) {
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s %s %s", r.Kind, r.Memory, r.Text))
	}
	return out
}

func wantRows(t *testing.T, c memory.LedgerChange, want ...string) []Row {
	t.Helper()
	rows := Rows(c, live, korean(t))
	if !slices.Equal(brief(rows), want) {
		t.Errorf("%q\n바라는 것 %q", brief(rows), want)
	}
	return rows
}

func TestRows_설계의_줄_표(t *testing.T) {
	a := mem("a", "배포 시간", "금요일 오후에 배포한다")
	b := mem("b", "빌드", "Node 20으로 빌드한다")

	t.Run("저장", func(t *testing.T) {
		rows := wantRows(t, line(memory.ChangeSave, nil, a), "saved a 저장했습니다")
		if rows[0].Title != "배포 시간" || rows[0].Words != nil || rows[0].Change != "l-1" || !rows[0].Button || !rows[0].Bulk || rows[0].Count != 1 {
			t.Errorf("%+v", rows[0])
		}
	})
	t.Run("고침: 글", func(t *testing.T) {
		after := next(b, func(m *memory.Memory) { m.Body = "Node 22로 빌드한다" })
		rows := wantRows(t, line(memory.ChangeUpdate, []memory.Memory{b}, after), "edited b 글을 고쳤습니다")
		if x, y := sides(rows[0].Words); x != b.Body || y != after.Body {
			t.Errorf("%q %q", x, y)
		}
	})
	t.Run("고침: 제목만", func(t *testing.T) {
		rows := wantRows(t, line(memory.ChangeUpdate, []memory.Memory{b}, next(b, func(m *memory.Memory) { m.Title = "빌드 도구" })), "edited b 제목을 바꿨습니다")
		if x, y := sides(rows[0].Words); x != "빌드" || y != "빌드 도구" {
			t.Errorf("%q %q", x, y)
		}
	})
	for name, x := range map[string]struct {
		kind string
		edit func(*memory.Memory)
		want string
	}{
		"태그":    {memory.ChangeUpdate, func(m *memory.Memory) { m.Tags = []string{"운영"} }, "태그를 바꿨습니다"},
		"적용 대상": {memory.ChangeUpdate, func(m *memory.Memory) { m.Scope = "product:bookmark" }, "적용 대상을 바꿨습니다"},
		"핵심 올림": {memory.ChangePin, func(m *memory.Memory) { m.Pinned = true }, "핵심에 올렸습니다"},
		"종류":    {memory.ChangeUpdate, func(m *memory.Memory) { m.Kind = memory.KindRule }, "종류를 바꿨습니다"},
		"주제":    {memory.ChangeUpdate, func(m *memory.Memory) { m.Topic = "배포" }, "주제를 바꿨습니다"},
		"찾는 말":  {memory.ChangeUpdate, func(m *memory.Memory) { m.Aliases = []string{"ship"} }, "찾는 말을 바꿨습니다"},
		"보관 설정": {memory.ChangeUpdate, func(m *memory.Memory) { m.ReviewDays = 30 }, "보관 설정을 바꿨습니다"},
		"확인":    {memory.ChangeReviewed, func(m *memory.Memory) { m.ReviewAt = 5 }, "맞다고 확인했습니다"},
		"되살림":   {memory.ChangeRestore, func(m *memory.Memory) { m.Pinned = true }, "앞 버전으로 되살렸습니다"},
	} {
		t.Run("고침: "+name, func(t *testing.T) {
			rows := wantRows(t, line(x.kind, []memory.Memory{a}, next(a, x.edit)), "edited a "+x.want)
			if rows[0].Words != nil {
				t.Errorf("%+v", rows[0].Words)
			}
		})
	}
	t.Run("고침: 치운 것을 되살림", func(t *testing.T) {
		gone := mem("a", "배포 시간", "글", removed("낡음"))
		wantRows(t, line(memory.ChangeUpdate, []memory.Memory{gone}, next(gone, func(m *memory.Memory) { m.State, m.StaleReason = memory.StateCurrent, "" })), "edited a 다시 쓰게 했습니다")
	})
	t.Run("고침: 핵심 내림", func(t *testing.T) {
		up := mem("a", "배포 시간", "글", func(m *memory.Memory) { m.Pinned = true })
		wantRows(t, line(memory.ChangeUnpin, []memory.Memory{up}, next(up, func(m *memory.Memory) { m.Pinned = false })), "edited a 핵심에서 내렸습니다")
	})
	t.Run("고침: 확인만 하고 버전이 그대로", func(t *testing.T) {
		c := line(memory.ChangeSave, []memory.Memory{a}, a)
		c.Notes = map[string]any{memory.NoteReviewMoved: []any{}}
		wantRows(t, c, "edited a 맞다고 확인했습니다")
	})
	t.Run("고침: 출처", func(t *testing.T) {
		c := line(memory.ChangeUpdate, []memory.Memory{a}, next(a))
		c.Before.SourceIDs = []string{"src-1"}
		wantRows(t, c, "edited a 출처를 더했습니다")
		c = line(memory.ChangeUpdate, nil, next(a))
		c.Before.SourcesGone = []memory.GoneSource{{MemoryID: "a"}}
		wantRows(t, c, "edited a 출처를 뺐습니다")
	})
	t.Run("고침: 연결", func(t *testing.T) {
		c := line(memory.ChangeLink, nil, next(b), next(a))
		c.Before.Created, c.Before.Links = nil, []string{"k-1", "k-2"}
		c.Linked = []memory.Link{{ID: "k-1", A: "b", B: "a", Note: "함께 본다"}}
		// 원장은 어느 쪽이 이었는지 말하지 않는다: 두 기억을 함께 말하고, 한 기억의 제목을 줄의 제목으로 두지 않는다.
		rows := wantRows(t, c, "edited b 「빌드」, 「배포 시간」 기억을 이었습니다")
		if rows[0].Title != "" {
			t.Errorf("제목 %q", rows[0].Title)
		}
		c.Before.Links, c.Before.LinksGone = nil, []string{"k-1"}
		c.ProposalKind = memory.ChangeUnlink
		wantRows(t, c, "edited b 「빌드」, 「배포 시간」 기억의 연결을 뗐습니다")
	})
	t.Run("고침: 저장하며 이음", func(t *testing.T) {
		// 줄이 b를 저장했으니 연결을 쓴 것은 b다. id가 작은 a가 아니다.
		c := line(memory.ChangeSave, nil, b)
		c.After["a"] = a
		c.Before.Links = []string{"k-1"}
		c.Linked = []memory.Link{{ID: "k-1", A: "a", B: "b"}}
		rows := wantRows(t, c, "saved b 저장했습니다", "edited b 「배포 시간」 기억과 이었습니다")
		if rows[1].Title != "빌드" {
			t.Errorf("제목 %q", rows[1].Title)
		}
	})
	t.Run("고침: 한 기억을 둘과 이음", func(t *testing.T) {
		other := mem("c", "백업", "글")
		c := line(memory.ChangeLink, nil, next(a), next(b), next(other))
		c.Before.Created, c.Before.Links = nil, []string{"k-1", "k-2"}
		c.Linked = []memory.Link{{ID: "k-1", A: "a", B: "b"}, {ID: "k-2", A: "a", B: "c"}}
		wantRows(t, c, "edited a 「빌드」, 「백업」 기억과 이었습니다")
	})
	t.Run("대체: 새로 저장한 것이 옛것을 대신함", func(t *testing.T) {
		n := mem("n", "배포 요일", "목요일에 배포한다")
		c := line(memory.ChangeSupersede, []memory.Memory{a}, next(a, superseded("n")), n)
		rows := wantRows(t, c, "replaced n 「배포 시간」 대신 씁니다")
		if x, y := sides(rows[0].Words); x != a.Body || y != n.Body || rows[0].Title != "배포 요일" || rows[0].Lookup {
			t.Errorf("%+v", rows[0])
		}
	})
	t.Run("대체: 있던 기억이 대신하면 제목은 부른 쪽이 읽는다", func(t *testing.T) {
		rows := wantRows(t, line(memory.ChangeSupersede, []memory.Memory{a}, next(a, superseded("n"))), "replaced n 「배포 시간」 대신 씁니다")
		if !rows[0].Lookup || rows[0].Title != "" {
			t.Errorf("%+v", rows[0])
		}
	})
	t.Run("합침", func(t *testing.T) {
		keep := mem("c", "말투", "존댓말")
		other := mem("d", "안내 글", "쉬운 말")
		old := mem("e", "타이머 소리", "다섯 가지")
		c := line(memory.ChangeLearnReport, []memory.Memory{keep, a, other, old},
			next(keep, func(m *memory.Memory) { m.Body = "쉬운 존댓말" }), next(a, superseded("c")), next(other, superseded("c")), next(old, removed("")))
		c.Channel = memory.ChannelLearnReport
		c.Reasons = map[string]string{"e": "배우는 정리 치움: 배우는 정리 run-1\n새 결정이 있습니다"}
		rows := wantRows(t, c, "merged c 「배포 시간」, 「안내 글」 기억을 여기에 합쳤습니다", "removed e 치웠습니다")
		if rows[1].Reason != "새 결정이 있습니다" || rows[0].Button || rows[0].Block != BlockLearn || rows[0].Why == "" || !rows[0].Bulk {
			t.Errorf("%+v", rows)
		}
	})
	t.Run("합침: 정리가 하나를 새 기억 하나로 바꾸면 대체다", func(t *testing.T) {
		c := line(memory.ChangeLearnReport, []memory.Memory{a}, next(a, superseded("n")), mem("n", "새 것", "글"))
		c.Channel = memory.ChannelLearnReport
		wantRows(t, c, "replaced n 「배포 시간」 대신 씁니다")
		c = line(memory.ChangeLearnReport, []memory.Memory{a, b}, next(a, superseded("n")), next(b, superseded("n")), mem("n", "새 것", "글"))
		c.Channel = memory.ChannelLearnReport
		wantRows(t, c, "merged n 「배포 시간」, 「빌드」 기억을 여기에 합쳤습니다")
	})
	t.Run("치움", func(t *testing.T) {
		c := line(memory.ChangeRemove, []memory.Memory{a}, next(a, removed("")))
		c.Reasons = map[string]string{"a": "이제 안 씁니다"}
		rows := wantRows(t, c, "removed a 치웠습니다")
		if rows[0].Reason != "이제 안 씁니다" {
			t.Errorf("%+v", rows[0])
		}
	})
	t.Run("치움: 기한 만료", func(t *testing.T) {
		c := line(memory.ChangeExpire, []memory.Memory{a}, next(a, removed("")))
		c.Reasons = map[string]string{"a": "휘발 기한 지남"}
		rows := wantRows(t, c, "removed a 기한이 지나 치웠습니다")
		if rows[0].Reason != "" {
			t.Errorf("저장된 설명은 쓰지 않는다: %q", rows[0].Reason)
		}
	})
}

func TestRows_두_글에서_고르기와_가리키지_않는_되돌리기와_모르는_종류(t *testing.T) {
	a := mem("a", "배포 시간", "금요일")
	other := next(a, func(m *memory.Memory) { m.Body = "목요일" })
	wantRows(t, line(memory.ChangeChoose, []memory.Memory{a}, a), "edited a 지금 글을 그대로 두었습니다")
	rows := wantRows(t, line(memory.ChangeChoose, []memory.Memory{a}, other), "edited a 다른 글로 바꿨습니다")
	if rows[0].Words == nil {
		t.Error("바뀐 낱말이 없다")
	}
	wantRows(t, line(memory.ChangeRevert, []memory.Memory{a}, other), "edited a 앞의 글로 되돌렸습니다")
	wantRows(t, line(memory.ChangeRevert, []memory.Memory{a}, next(a, removed(""))), "removed a 앞의 글로 되돌렸습니다")
	// 아무것도 바꾸지 않은 것은 단추가 없다. 버전만 오른 것도 같다
	for _, after := range []memory.Memory{a, next(a)} {
		rows := wantRows(t, line(memory.ChangeRevert, []memory.Memory{a}, after), "edited a 이미 되돌린 것을 되돌리려 했습니다")
		if rows[0].Button || rows[0].Bulk || rows[0].Block != BlockNothing || rows[0].Why == "" {
			t.Errorf("%+v", rows[0])
		}
	}
	wantRows(t, line("product_rename", []memory.Memory{a}, next(a, func(m *memory.Memory) { m.Scope = "product:new" })), "edited a 제품 이름을 바꿨습니다")
	wantRows(t, line("나중에 생긴 종류", []memory.Memory{a}, next(a)), "edited a 기억을 바꿨습니다")
	wantRows(t, line("나중에 생긴 종류", nil, a), "saved a 저장했습니다")
	wantRows(t, line("나중에 생긴 종류", []memory.Memory{a}, a), "edited a 기억을 바꿨습니다")
	wantRows(t, memory.LedgerChange{}, "edited  기억을 바꿨습니다")
	file := memory.LedgerChange{LedgerEntry: memory.LedgerEntry{ID: "l-1", ProposalKind: "apply_file", TargetKind: memory.TargetInstruction,
		Targets: []string{"/home/me/AGENTS.md"}, Before: memory.LedgerBefore{File: &memory.FileBefore{Path: "/home/me/AGENTS.md"}}}}
	file.Stuck = memory.ErrNotRevertable
	rows = wantRows(t, file, "edited  파일을 바꿨습니다")
	if rows[0].Block != BlockFile || rows[0].Title != "" {
		t.Errorf("%+v", rows[0])
	}
}

func TestRows_여러_기억에_한_같은_일은_한_줄이다(t *testing.T) {
	var before, after []memory.Memory
	for i := range 12 {
		m := mem(fmt.Sprint("m", i), fmt.Sprint("기억 ", i), "글", func(m *memory.Memory) { m.Scope = "product:old" })
		before = append(before, m)
		after = append(after, next(m, func(m *memory.Memory) { m.Scope = "product:new" }))
	}
	rows := wantRows(t, line(memory.ChangeProductRename, before, after...), "edited m0 기억 12개의 제품 이름을 바꿨습니다")
	if rows[0].Count != 12 || rows[0].Title != "" {
		t.Errorf("%+v", rows[0])
	}
	wantRows(t, line(memory.ChangeMapMove, before, after...), "edited m0 기억 12개의 적용 대상을 옮겼습니다")
	// 글을 고친 것과 저장은 모으지 않는다
	if rows := Rows(line(memory.ChangeLearnReport, nil, mem("x", "하나", "글"), mem("y", "둘", "글")), live, korean(t)); len(rows) != 2 {
		t.Errorf("%q", brief(rows))
	}
}

func TestRows_완전히_지운_기억은_글도_제목도_남기지_않는다(t *testing.T) {
	kept := mem("k", "남는 기억", "남는 글")
	c := line(memory.ChangeLearnReport, []memory.Memory{kept}, next(kept, func(m *memory.Memory) { m.Body = "고친 글" }))
	// 완전히 지우면 원장에는 id만 남는다(forget_audit.go)
	c.Before.Created, c.Before.Forgotten = []string{"g"}, []string{"g", "h"}
	c.Targets = append(c.Targets, "g", "h")
	c.Basis, c.Stuck = "완전히 지운 기억 g, h", memory.ErrLedgerForgotten
	rows := wantRows(t, c, "saved g 완전히 지운 기억", "edited k 글을 고쳤습니다", "edited h 완전히 지운 기억")
	for _, r := range rows {
		if r.Button || r.Bulk || r.Block != BlockForgotten || r.Why == "" {
			t.Errorf("%+v", r)
		}
	}
	for _, r := range []Row{rows[0], rows[2]} {
		if r.Title != "" || r.Words != nil || r.Reason != "" || !r.Gone {
			t.Errorf("%+v", r)
		}
	}
	// After에 남아 있어도 지운 것의 글은 내지 않는다
	c = line(memory.ChangeRemove, []memory.Memory{kept}, next(kept, removed("비밀 글")))
	c.Reasons = map[string]string{kept.ID: "비밀 글"} // 저장소는 싣지 않지만, 지운 글을 담은 줄에서는 어느 까닭도 보이지 않는다
	c.Before.Forgotten, c.Stuck = []string{"k"}, memory.ErrLedgerForgotten
	rows = Rows(c, live, korean(t))
	if s := fmt.Sprintf("%+v", rows); strings.Contains(s, "남는") || strings.Contains(s, "비밀") {
		t.Errorf("%s", s)
	}
	// 스냅샷이 없던 줄(출처, 연결)은 Forgotten에 id가 남지 않고 After에서만 빠진다
	c = line(memory.ChangeSave, nil)
	c.Targets, c.Stuck = []string{"k"}, memory.ErrLedgerForgotten
	wantRows(t, c, "edited k 완전히 지운 기억")
	c = line(memory.ChangeLink, nil, next(mem("o", "다른 기억", "글")))
	c.Before.Links, c.Targets, c.Stuck = []string{"k-1"}, []string{"o", "k"}, memory.ErrLedgerForgotten
	rows = wantRows(t, c, "edited k 완전히 지운 기억")
	if rows[0].Lookup || !rows[0].Gone {
		t.Errorf("%+v", rows[0])
	}
	// 옮긴 기억은 완전히 지운 것이라고 하지 않는다
	c = line(memory.ChangeUpdate, []memory.Memory{kept})
	c.Targets, c.Stuck = []string{"k"}, memory.ErrLedgerMoved
	wantRows(t, c, "edited k 다른 곳으로 옮긴 기억")
}

func TestRows_되돌릴_수_없는_까닭과_되돌린_줄(t *testing.T) {
	a := mem("a", "배포 시간", "글")
	for name, x := range map[string]struct {
		stuck error
		want  Block
	}{
		"함께":  {memory.ErrMovesTogether, BlockTogether},
		"옮김":  {memory.ErrLedgerMoved, BlockMoved},
		"그 밖": {memory.ErrNotRevertable, BlockOther},
		"모름":  {errors.New("x"), BlockOther},
	} {
		c := line(memory.ChangeSave, nil, a)
		c.Stuck = x.stuck
		r := Rows(c, live, korean(t))[0]
		if r.Block != x.want || r.Button || r.Bulk || r.Why == "" {
			t.Errorf("%s: %+v", name, r)
		}
	}
	by := memory.LedgerHead{ID: "l-9", At: 7, Actor: memory.ActorUser, Channel: memory.ChannelWeb}
	r := Rows(line(memory.ChangeSave, nil, a), memory.ChangeStanding{Last: by, With: []string{"l-2"}}, korean(t))[0]
	if !r.Reverted || r.By == nil || *r.By != by || r.Moves != 2 || !slices.Equal(r.With, []string{"l-2"}) || !r.Button {
		t.Errorf("%+v", r)
	}
	if r := Rows(line(memory.ChangeSave, nil, a), live, korean(t))[0]; r.Reverted || r.By != nil || r.Moves != 1 {
		t.Errorf("%+v", r)
	}
}

func TestFold_옮겨_온_연결과_핵심은_한_줄이다(t *testing.T) {
	var rows []Row
	standings := map[string]memory.ChangeStanding{}
	add := func(id, kind string) {
		a, b := mem("a"+id, "하나", "글"), mem("b"+id, "둘", "글")
		c := line(kind, nil, next(a), next(b))
		c.Before.Created = nil
		if kind == memory.ChangeLink {
			c.Before.Links = []string{"k" + id}
			c.Linked = []memory.Link{{ID: "k" + id, A: a.ID, B: b.ID}}
		} else {
			c = line(kind, []memory.Memory{a}, next(a, func(m *memory.Memory) { m.Pinned = true }))
		}
		c.ID, c.Imported = id, true
		standings[id] = memory.ChangeStanding{Live: true, Last: memory.LedgerHead{ID: id}}
		rows = append(rows, Rows(c, standings[id], korean(t))...)
	}
	for i := range 300 {
		add(fmt.Sprintf("l-%03d", i), memory.ChangeLink)
	}
	plain := Rows(line(memory.ChangeSave, nil, mem("s", "저장", "글")), live, korean(t))
	got := Fold(append(slices.Clone(rows), plain...), korean(t))
	if len(got) != 2 || got[0].Text != "옮겨 온 연결 300개" || got[0].Count != 300 || len(got[0].Changes) != 300 || got[0].Title != "" || got[1].Text != "저장했습니다" {
		t.Fatalf("%d줄 %+v", len(got), got[0].Text)
	}
	if n, seen := Bulk(got[:1], standings, false); n != 1 || len(seen) != 300 {
		t.Errorf("%d %d", n, len(seen))
	}
	if got[0].Kind != RowImported {
		t.Errorf("옮겨 온 줄의 종류 %q", got[0].Kind)
	}
	add("l-pin", memory.ChangePin)
	if got := Fold(rows, korean(t)); len(got) != 1 || got[0].Text != "옮겨 온 연결 300개, 핵심 1개" {
		t.Errorf("%q", brief(got))
	}
	rows = rows[300:]
	if got := Fold(rows, korean(t)); len(got) != 1 || got[0].Text != "옮겨 온 핵심 1개" {
		t.Errorf("%q", brief(got))
	}
}

// 밀린 쓰기의 줄은 밀린 글의 버전과 지금 글 그대로의 버전을 남긴다. 이력과 같이 「고쳤지만 쓰이지 않았습니다」라고 적는다.
func TestRows_밀려서_쓰이지_않은_고침은_바꿨다고_적지_않는다(t *testing.T) {
	a := mem("a", "휴지통", "30일 동안 둔다.")
	c := line(memory.ChangeUpdate, []memory.Memory{a}, next(next(a)))
	c.Lost = []string{"a"}
	rows := wantRows(t, c, "edited a 고쳤지만 쓰이지 않았습니다")
	if rows[0].Words != nil {
		t.Errorf("바뀐 낱말 %+v", rows[0].Words)
	}
	c.Before.SourceIDs = []string{"s-1"} // 말을 함께 온 밀린 쓰기
	wantRows(t, c, "edited a 고쳤지만 쓰이지 않았습니다")
	two := line(memory.ChangeUpdate, []memory.Memory{a, mem("b", "보관함", "7일")}, next(next(a)), next(next(mem("b", "보관함", "7일"))))
	two.Lost = []string{"a", "b"}
	wantRows(t, two, "edited a 고쳤지만 쓰이지 않은 기억 2개")
}

func TestHeld_함께_움직이는_변경이_화면의_묶음이_다르면_모두_단추가_없다(t *testing.T) {
	g := Group{Changes: []string{"l-1", "l-2"}}
	c := line(memory.ChangeSave, nil, mem("a", "t", "b"))
	if got := Held(c, memory.ChangeStanding{With: []string{"l-2"}}, g); got.Stuck != nil {
		t.Errorf("%v", got.Stuck)
	}
	got := Held(c, memory.ChangeStanding{With: []string{"l-2", "l-3"}}, g)
	if got.Stuck != memory.ErrMovesTogether {
		t.Errorf("%v", got.Stuck)
	}
	c.Stuck = memory.ErrLedgerForgotten
	if got := Held(c, memory.ChangeStanding{With: []string{"l-3"}}, g); got.Stuck != memory.ErrLedgerForgotten {
		t.Errorf("앞선 까닭을 덮지 않는다: %v", got.Stuck)
	}
}

func TestBulk_화면의_줄_수와_첫_변경과_끝줄(t *testing.T) {
	standings := map[string]memory.ChangeStanding{
		"c1": {Live: true, Last: memory.LedgerHead{ID: "c1"}},
		"c2": {Live: false, Last: memory.LedgerHead{ID: "r2"}},
		"c3": {Live: true, Last: memory.LedgerHead{ID: "r3"}, With: []string{"c4"}},
		"c4": {Live: true, Last: memory.LedgerHead{ID: "c4"}, With: []string{"c3"}},
	}
	row := func(change string, bulk bool) Row {
		st := standings[change]
		return Row{Change: change, Changes: []string{change}, With: st.With, Reverted: !st.Live, Bulk: bulk}
	}
	// 정리 한 번은 줄이 둘이고 변경이 하나다
	rows := []Row{row("c4", true), row("c3", true), row("c2", true), row("c1", true), row("c1", true), row("c1", false)}
	n, seen := Bulk(rows, standings, false)
	if want := []Seen{{"c1", "c1"}, {"c3", "r3"}, {"c4", "c4"}}; n != 4 || !slices.Equal(seen, want) {
		t.Errorf("%d %+v", n, seen)
	}
	n, seen = Bulk(rows, standings, true)
	if want := []Seen{{"c2", "r2"}}; n != 1 || !slices.Equal(seen, want) {
		t.Errorf("다시 적용: %d %+v", n, seen)
	}
	// 한 줄의 단추는 그 줄과 With의 모두다
	if n, seen := Bulk(rows[1:2], standings, false); n != 1 || len(seen) != 2 {
		t.Errorf("%d %+v", n, seen)
	}
}

func TestSeenHash_차례를_타지_않고_하나라도_다르면_다르다(t *testing.T) {
	a := []Seen{{"c1", "r1"}, {"c2", "c2"}}
	base := SeenHash(a)
	if SeenHash([]Seen{a[1], a[0]}) != base || len(base) != 64 {
		t.Error("차례를 탄다")
	}
	for _, other := range [][]Seen{nil, a[:1], {{"c1", "c1"}, {"c2", "c2"}}, {{"c1r1", ""}, {"c2", "c2"}}, {{"c1", "r1c2"}, {"", "c2"}}} {
		if SeenHash(other) == base {
			t.Errorf("%+v", other)
		}
	}
}

// 줄이 낼 수 있는 모든 글이 두 언어에 있다.
func TestKeys_이_패키지의_글은_두_언어에_있다(t *testing.T) {
	say := korean(t)
	for _, id := range sentences {
		if id.args == 0 {
			say("web.memory.change." + id.name)
		}
		if id.many {
			say("web.memory.change."+id.name+".many", 2)
		}
	}
	for _, id := range []string{"linked", "unlinked", "replaced", "merged"} {
		say("web.memory.change."+id, "x")
	}
	say("web.memory.change.linked.both", "x", "y")
	say("web.memory.change.unlinked.both", "x", "y")
	say("web.memory.change.imported.links", 2)
	say("web.memory.change.imported.pins", 2)
	say("web.memory.change.imported.both", 2, 1)
	say("web.memory.name", "x")
	say("web.memory.gone")
	for _, b := range blocks {
		say("web.memory.block." + string(b))
	}
	for _, k := range []PlaceKind{PlaceAll, PlaceUnknown} {
		if (Place{Kind: k}).Label(say) == "" {
			t.Error(k)
		}
	}
	if got := (Place{Kind: PlaceRepo, Name: "web"}).Label(say); got != "web" {
		t.Error(got)
	}
}

// 연결은 id가 작은 쪽이 앞이라 주어가 될 끝은 어느 쪽이든 될 수 있다.
func TestRows_만들거나_뗀_연결은_방향이_어느_쪽이든_모두_나온다(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	ids := []string{"a", "b", "c", "d", "e"}
	for n := range 500 {
		var before, after []memory.Memory
		for _, id := range ids {
			m := mem(id, "제목 "+id, "글")
			before = append(before, m)
			if rng.IntN(4) == 0 { // 이미 다른 일의 줄이 있는 기억
				m = next(m, func(m *memory.Memory) { m.Body = "고친 글" })
			}
			after = append(after, m)
		}
		c := line(memory.ChangeLearnReport, before, after...)
		c.Channel = memory.ChannelLearnReport
		var pairs [][2]string
		for i, a := range ids {
			for _, b := range ids[i+1:] {
				if rng.IntN(4) == 0 {
					pairs = append(pairs, [2]string{a, b})
				}
			}
		}
		for i, p := range pairs {
			if rng.IntN(2) == 0 {
				p[0], p[1] = p[1], p[0]
			}
			id := fmt.Sprint("k", i)
			c.Linked = append(c.Linked, memory.Link{ID: id, A: p[0], B: p[1]})
			if i%3 == 2 {
				c.Before.LinksGone = append(c.Before.LinksGone, id)
			} else {
				c.Before.Links = append(c.Before.Links, id)
			}
			pairs[i] = p
		}
		rows := Rows(c, live, korean(t))
		for i, p := range pairs {
			end, both := " 기억과 이었습니다", " 기억을 이었습니다"
			if i%3 == 2 {
				end, both = " 기억과의 연결을 뗐습니다", " 기억의 연결을 뗐습니다"
			}
			name := func(id string) string { return "「제목 " + id + "」" }
			if !slices.ContainsFunc(rows, func(r Row) bool {
				if r.Memory != p[0] && r.Memory != p[1] {
					return strings.HasSuffix(r.Text, both) && strings.Contains(r.Text, name(p[0])) && strings.Contains(r.Text, name(p[1]))
				}
				other := p[0]
				if r.Memory == p[0] {
					other = p[1]
				}
				return strings.HasSuffix(r.Text, end) && strings.Contains(r.Text, name(other)) ||
					strings.HasSuffix(r.Text, both) && strings.Contains(r.Text, name(p[0])) && strings.Contains(r.Text, name(p[1]))
			}) {
				t.Fatalf("%d번째: 연결 %v가 없다: %q", n, p, brief(rows))
			}
		}
	}
}

func TestRows_여러_기억을_모은_줄에는_한_기억의_낱말_차이와_까닭이_없다(t *testing.T) {
	var before, after []memory.Memory
	reasons := map[string]string{}
	for _, id := range []string{"a", "b"} {
		m := mem(id, "제목 "+id, "처음 "+id, removed(""))
		before = append(before, m)
		after = append(after, next(m, func(m *memory.Memory) { m.State, m.Body = memory.StateCurrent, "고친 "+id }))
		reasons[id] = id + "의 까닭"
	}
	for _, kind := range []string{memory.ChangeUpdate, memory.ChangeRestore} {
		c := line(kind, before, after...)
		c.Reasons = reasons
		rows := Rows(c, live, korean(t))
		if len(rows) != 1 || rows[0].Count != 2 || rows[0].Words != nil || rows[0].Reason != "" || rows[0].Title != "" {
			t.Errorf("%s: %+v", kind, rows)
		}
	}
}

// 까닭을 가진 줄이 모이는 것은 되돌리기가 치울 때다.
func TestRows_여러_기억을_치운_되돌리기의_줄에는_까닭이_없다(t *testing.T) {
	a, b := mem("a", "배포", "글"), mem("b", "빌드", "글")
	c := line(memory.ChangeRevert, []memory.Memory{a, b}, next(a, removed("")), next(b, removed("")))
	c.Reasons = map[string]string{"a": "a의 까닭", "b": "b의 까닭"}
	if rows := Rows(c, live, korean(t)); len(rows) != 1 || rows[0].Kind != RowRemoved || rows[0].Count != 2 || rows[0].Reason != "" {
		t.Errorf("%+v", rows)
	}
}

func TestLookedUp_찾은_제목을_넣고_없으면_지운_기억이라고만_한다(t *testing.T) {
	a := mem("a", "합칠 것", "글")
	c := line(memory.ChangeLearnReport, []memory.Memory{a}, next(a, superseded("z")))
	c.Channel = memory.ChannelLearnReport
	r := Rows(c, live, korean(t))[0]
	if !r.Lookup {
		t.Fatalf("%+v", r)
	}
	got := LookedUp(r, "남긴 것", true, korean(t))
	if got.Lookup || got.Gone || got.Title != "남긴 것" || got.Text != r.Text {
		t.Errorf("찾음: %+v", got)
	}
	got = LookedUp(r, "", false, korean(t))
	if got.Lookup || !got.Gone || got.Title != "" || got.Text != "완전히 지운 기억" || got.Words != nil || got.Reason != "" || got.Change != r.Change {
		t.Errorf("없음: %+v", got)
	}
	r.Lookup, r.Title = false, "그대로"
	if got = LookedUp(r, "", false, korean(t)); got.Title != "그대로" || got.Text != r.Text {
		t.Errorf("찾을 것이 없는 줄: %+v", got)
	}
}

func TestRows_변경_하나의_단추는_첫_줄에만_있고_첫_줄은_주된_일이다(t *testing.T) {
	a, b := mem("a", "확인한 것", "글"), mem("b", "고친 것", "글")
	c := line(memory.ChangeUpdate, []memory.Memory{a, b},
		next(a, func(m *memory.Memory) { m.ReviewAt = 5 }), next(b, func(m *memory.Memory) { m.Body = "고친 글" }))
	c.Linked = []memory.Link{{ID: "k", A: "a", B: "b"}}
	c.Before.Links = []string{"k"}
	rows := wantRows(t, c, "edited b 글을 고쳤습니다", "edited a 맞다고 확인했습니다", "edited a 「확인한 것」, 「고친 것」 기억을 이었습니다")
	for i, r := range rows {
		if r.Parts != 3 || !r.Bulk {
			t.Errorf("%d: %+v", i, r)
		}
		if i == 0 && (!r.Button || r.Block != "" || r.Why != "") {
			t.Errorf("첫 줄: %+v", r)
		}
		if i > 0 && (r.Button || r.Block != BlockSame || r.Why != "위의 변경과 함께 되돌리거나 다시 적용합니다") {
			t.Errorf("다음 줄: %+v", r)
		}
	}
	if n, seen := Bulk(rows, map[string]memory.ChangeStanding{"l-1": live}, false); n != 3 || len(seen) != 1 {
		t.Errorf("%d %v", n, seen)
	}

	// 정리의 줄과 막힌 줄의 까닭은 줄마다 같다
	c.Channel = memory.ChannelLearnReport
	for _, r := range Rows(c, live, korean(t)) {
		if r.Button || r.Block != BlockLearn || !r.Bulk {
			t.Errorf("정리: %+v", r)
		}
	}
	c.Stuck = memory.ErrNotRevertable
	for _, r := range Rows(c, live, korean(t)) {
		if r.Button || r.Block != BlockOther || r.Bulk {
			t.Errorf("막힘: %+v", r)
		}
	}
}
