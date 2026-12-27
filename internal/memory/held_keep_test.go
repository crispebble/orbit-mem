package memory

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/place"
)

// 확인 전까지 넣지 않는 기억은 제목·본문이 바뀌지 않는 변경으로는 돌아오지 않는다. 누가 하든 같다. 돌아오는 길은
// 재검토(reviewed), 제목·본문의 고침, 다시 저장, 판 되살리기뿐이다.

const heldPeriod = 30

func lapse(c *clock) { c.t = c.t.Add((heldPeriod + 1) * 24 * time.Hour) }

// heldMemory saves in with a period of heldPeriod days and lets it pass.
func heldMemory(t *testing.T, s *Store, c *clock, in SaveInput) Memory {
	t.Helper()
	in.ReviewAfterDays = heldPeriod
	m, _ := mustSave(t, s, in)
	lapse(c)
	stillHeld(t, s, c, "저장 뒤", m)
	return stateOf(t, s, m.ID)
}

func stillHeld(t *testing.T, s *Store, c *clock, when string, m Memory) {
	t.Helper()
	got := stateOf(t, s, m.ID)
	if !got.HeldForReview(c.t) || (m.ReviewAt != 0 && got.ReviewAt != m.ReviewAt) {
		t.Errorf("%s: 확인하지 않았는데 재검토일이 %d에서 %d로 바뀌었습니다(held %v)", when, m.ReviewAt, got.ReviewAt, got.HeldForReview(c.t))
	}
}

func backAgain(t *testing.T, s *Store, c *clock, when string, m Memory) {
	t.Helper()
	got := stateOf(t, s, m.ID)
	if got.HeldForReview(c.t) || got.ReviewAt != c.t.UnixMilli()+heldPeriod*dayMs {
		t.Errorf("%s: 확인했는데 돌아오지 않았습니다(재검토일 %d)", when, got.ReviewAt)
	}
}

func TestHeld_제목과_본문이_그대로인_고침은_돌려놓지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	m := heldMemory(t, s, c, aiLearns(KindLesson, "배포 창은 화요일이다", ""))
	other, _ := mustSave(t, s, aiLearns(KindFact, "함께 읽을 사실", ""))
	str := func(v string) *string { return &v }
	list := func(v ...string) *[]string { return &v }
	body, title := m.Body, m.Title
	for _, c2 := range []struct {
		name string
		in   UpdateInput
	}{
		{"별칭", UpdateInput{Aliases: list("릴리스 창")}},
		{"태그", UpdateInput{Tags: list("배포")}},
		{"주제", UpdateInput{Topic: str("배포 창")}},
		{"도구", UpdateInput{Tools: list("Bash")}},
		{"종류", UpdateInput{Kind: str(KindFact)}},
		{"범위", UpdateInput{Scope: str("product:desk")}},
		{"출처", UpdateInput{Sources: []Source{{Kind: SourceSession, Ref: "host-a:other"}}}},
		{"같은 제목·본문", UpdateInput{Title: &title, Body: &body, Action: "merge"}},
		{"연결", UpdateInput{Link: []LinkTo{{ID: other.ID}}}},
	} {
		in := c2.in
		in.ID, in.Who = m.ID, Who{Actor: ActorUser}
		if in.Action == "" {
			in.Action = "edit"
		}
		if _, err := s.Update(in); err != nil {
			t.Fatalf("%s: %v", c2.name, err)
		}
		stillHeld(t, s, c, c2.name, m)
	}
	if _, _, err := s.SetPin(m.ID, true, Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	stillHeld(t, s, c, "고정", m)
	if _, err := s.Relink(m.ID, nil, []UnlinkOf{{ID: other.ID}}, Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	stillHeld(t, s, c, "연결 떼기", m)
}

func TestHeld_제품_지도로_옮겨도_돌아오지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	in := aiLearns(KindLesson, "하단바는 타일이다", "")
	in.Scope, in.Project = place.ScopeUnknown, "/Users/u/w/desk"
	m := heldMemory(t, s, c, in)
	moved, err := s.MoveUnknownIn(place.Map{"desk": {Match: []string{"~/w/desk"}}}, "/Users/u")
	if err != nil || len(moved) != 1 {
		t.Fatalf("옮김 %+v %v", moved, err)
	}
	stillHeld(t, s, c, "지도 옮김", m)
}

func TestHeld_배우는_정리는_제목과_본문을_두면_돌려놓지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	in := aiLearns(KindLesson, "로그는 한 줄로 남긴다", "")
	in.Body = "로그 한 줄에 사건 하나를 적는다"
	in.Scope = ScopeGlobal
	m := heldMemory(t, s, c, in)
	tk, ids := materialRun(t, s, LearnOptions{})
	sup := addItem(ids[0], m.Title, m.Body)
	sup.Kind, sup.MemoryID, sup.MemoryKind, sup.Tags = LearnSupersede, m.ID, KindLesson, []string{"로그"}
	rs := report(t, s, tk, LearnOptions{}, sup, LearnItem{Kind: LearnEdit, MemoryID: m.ID, Tags: []string{"기록"}, Host: learnHost, Session: ids[1]},
		LearnItem{Kind: LearnTopic, MemoryID: m.ID, Topic: "로그 형식"})
	for _, r := range rs {
		wantResult(t, r, true, "")
	}
	if got := stateOf(t, s, m.ID); got.Topic == "" || len(got.Tags) != 1 {
		t.Fatalf("고침이 남지 않았습니다: %+v", got)
	}
	stillHeld(t, s, c, "배우는 정리", m)
}

func TestHeld_재검토_제목_본문_고침_다시_저장_판_되살리기는_돌려놓는다(t *testing.T) {
	s, c := newTestStore(t)
	in := aiLearns(KindLesson, "배포 창은 화요일이다", "")
	m := heldMemory(t, s, c, in)
	if _, err := s.Reviewed(m.ID, Who{Actor: ActorAI}); err != nil {
		t.Fatal(err)
	}
	backAgain(t, s, c, "reviewed", m)
	lapse(c)
	title := "배포 창은 수요일이다"
	if _, err := s.Update(UpdateInput{ID: m.ID, Title: &title, Action: "edit", Who: Who{Actor: ActorAI}}); err != nil {
		t.Fatal(err)
	}
	backAgain(t, s, c, "제목 고침", m)
	lapse(c)
	body := "수요일 오전에 연다"
	if _, err := s.Update(UpdateInput{ID: m.ID, Body: &body, Action: "edit", Who: Who{Actor: ActorAI}}); err != nil {
		t.Fatal(err)
	}
	backAgain(t, s, c, "본문 고침", m)
	lapse(c)
	again := aiLearns(KindLesson, title, "")
	again.Body = body
	if saved, _ := mustSave(t, s, again); saved.ID != m.ID {
		t.Fatalf("다시 저장이 새 기억 %s", saved.ID)
	}
	backAgain(t, s, c, "다시 저장", m)
	lapse(c)
	if _, err := s.RestoreVersion(m.ID, 1, Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	backAgain(t, s, c, "판 되살리기", m)
}

func TestHeld_넣고_있는_기억은_태그만_고쳐도_확인이다(t *testing.T) {
	s, c := newTestStore(t)
	in := aiLearns(KindLesson, "린트를 먼저 돈다", "")
	in.ReviewAfterDays = heldPeriod
	m, _ := mustSave(t, s, in)
	c.t = c.t.Add(10 * 24 * time.Hour)
	tags := []string{"린트"}
	if _, err := s.Update(UpdateInput{ID: m.ID, Tags: &tags, Action: "edit", Who: Who{Actor: ActorAI}}); err != nil {
		t.Fatal(err)
	}
	backAgain(t, s, c, "확인 전", m)
}

// 합친 기억은 원본 가운데 가장 짧은 주기를 잇는다.
func TestProposal_합친_기억은_가장_짧은_주기를_잇는다(t *testing.T) {
	s, c := newTestStore(t)
	save := func(title string, days int) Memory {
		in := inSession(aiLearns(KindLesson, title, ""), "s1")
		in.ReviewAfterDays = days
		m, _ := mustSave(t, s, in)
		return m
	}
	merge := func(auto bool, title, body string, ids ...string) Memory {
		payload := Payload{MergedTitle: title, MergedBody: body}
		var res DecideResult
		var err error
		if auto {
			res, err = s.AutoApply(AutoInput{Kind: ProposalMerge, Title: "합치기 " + title, MemoryIDs: ids, Payload: payload})
		} else {
			p, perr := s.Propose(ProposalInput{Kind: ProposalMerge, Title: "합치기 " + title, MemoryIDs: ids, Payload: payload})
			if perr != nil {
				t.Fatal(perr)
			}
			res, err = s.Decide(DecideInput{ID: p.ID, Decision: "approve"})
		}
		if err != nil {
			t.Fatal(err)
		}
		if res.Created != "" {
			return stateOf(t, s, res.Created)
		}
		return stateOf(t, s, res.Changed[0])
	}
	want := func(when string, m Memory, days int, at int64) {
		t.Helper()
		if m.ReviewDays != days || m.ReviewAt != at {
			t.Errorf("%s: 주기 %d 재검토일 %d, want %d %d", when, m.ReviewDays, m.ReviewAt, days, at)
		}
	}
	now := func(days int) int64 { return c.t.UnixMilli() + int64(days)*dayMs }

	a, b := save("가 교훈", 200), save("나 교훈", 30)
	want("자동, 새 제목", merge(true, "가나 교훈", "합친 본문", a.ID, b.ID), 30, b.ReviewAt)
	d, e := save("다 교훈", 0), save("라 교훈", 45)
	want("승인, 새 제목", merge(false, "다라 교훈", "합친 본문", d.ID, e.ID), 45, now(45))
	f, g := save("마 교훈", 200), save("바 교훈", 120)
	if got := merge(false, "마바 교훈", "합친 본문", f.ID, g.ID); got.ReviewDays != 120 {
		t.Errorf("긴 주기끼리: %d", got.ReviewDays)
	}
	h, i := save("사 교훈", 200), save("아 교훈", 30)
	want("승인, 같은 제목", merge(false, "사 교훈", "합친 본문", h.ID, i.ID), 30, now(30))

	// 확인 전까지 넣지 않는 기억은 본문이 그대로면 합쳐도 돌아오지 않는다.
	j, k := save("자 교훈", 30), save("차 교훈", 30)
	lapse(c)
	got := merge(true, "자 교훈", "", j.ID, k.ID)
	want("자동, 같은 제목·본문", got, 30, j.ReviewAt)
	// 다른 원본이 확인 전이면 그 내용을 받은 기억도 원본의 가장 이른 재검토일을 잇는다.
	l := save("카 교훈", 30)
	lapse(c)
	n := save("타 교훈", 0)
	got = merge(true, "타 교훈", "카와 타를 합친 본문", n.ID, l.ID)
	want("자동, 같은 제목, 다른 쪽이 확인 전", got, 30, l.ReviewAt)
}

// lineOf is the newest ledger line of kind kind that changed memory id.
func lineOf(t *testing.T, s *Store, id, kind string) LedgerEntry {
	t.Helper()
	lines, err := s.Ledger(LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var out LedgerEntry
	for _, e := range lines {
		if e.ProposalKind == kind && slices.Contains(e.Targets, id) && e.At >= out.At {
			out = e
		}
	}
	if out.ID == "" {
		t.Fatalf("no %s line of %s", kind, id)
	}
	return out
}

func revert(t *testing.T, s *Store, change string) {
	t.Helper()
	if _, err := s.Revert(change, Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
}

// 배우는 정리가 빠진 기억을 제자리에서 고친 뒤 되돌리면, 고치기 전처럼 빠진 채다.
func TestHeld_배우는_정리를_되돌려도_돌아오지_않는다(t *testing.T) {
	for _, c2 := range []struct{ name, body string }{{"같은 본문", "로그 한 줄에 사건 하나를 적는다"}, {"새 본문", "로그는 사건마다 적는다"}} {
		t.Run(c2.name, func(t *testing.T) {
			s, c := newTestStore(t)
			in := aiLearns(KindLesson, "로그는 한 줄로 남긴다", "")
			in.Body, in.Scope = "로그 한 줄에 사건 하나를 적는다", ScopeGlobal
			m := heldMemory(t, s, c, in)
			second := aiLearns(KindLesson, "배포 창은 화요일이다", "")
			second.Body, second.Scope = "화요일 오전에 연다", ScopeGlobal
			other := heldMemory(t, s, c, second)
			m = stateOf(t, s, m.ID)
			tk, ids := materialRun(t, s, LearnOptions{})
			sup := addItem(ids[0], m.Title, c2.body)
			sup.Kind, sup.MemoryID, sup.MemoryKind, sup.Tags = LearnSupersede, m.ID, KindLesson, []string{"로그"}
			// 같은 보고의 다른 항목: 더하기 하나, 출처만 붙어 거절되는 것 하나.
			dup := addItem(ids[1], other.Title, other.Body)
			dup.Kind, dup.MemoryKind = LearnSupersede, KindLesson
			dup.MemoryID = other.ID
			rs := report(t, s, tk, LearnOptions{}, sup, addItem(ids[2], "새로 배운 것", "본문"), dup)
			wantResult(t, rs[0], true, "")
			wantResult(t, rs[1], true, "")
			wantResult(t, rs[2], false, LearnRejectSkipped)
			stillHeld(t, s, c, "거절된 항목", other)
			line := lineOf(t, s, m.ID, ChangeLearnReport)
			if slices.Contains(line.Targets, other.ID) {
				t.Errorf("거절된 항목의 기록이 남았습니다: %v", line.Targets)
			}
			revert(t, s, line.ID)
			if got := stateOf(t, s, m.ID); got.Body != m.Body || len(got.Tags) != 0 {
				t.Fatalf("되돌려지지 않았습니다: %+v", got)
			}
			stillHeld(t, s, c, "정리 되돌리기", m)
			stillHeld(t, s, c, "정리 되돌리기의 거절 항목", other)
		})
	}
}

// 합치기가 이은 주기는 판에도 남는다: 그 판을 되살려도 주기가 그대로다.
func TestProposal_합친_기억의_주기는_판에도_남는다(t *testing.T) {
	for _, c2 := range []struct{ name, title string }{{"새 제목", "가나 교훈"}, {"같은 제목", "가 교훈"}} {
		t.Run(c2.name, func(t *testing.T) {
			s, c := newTestStore(t)
			save := func(title string, days int) Memory {
				in := inSession(aiLearns(KindLesson, title, ""), "s1")
				in.ReviewAfterDays = days
				m, _ := mustSave(t, s, in)
				return m
			}
			a, b := save("가 교훈", 200), save("나 교훈", 30)
			res, err := s.AutoApply(AutoInput{Kind: ProposalMerge, Title: "합치기", MemoryIDs: []string{a.ID, b.ID},
				Payload: Payload{MergedTitle: c2.title, MergedBody: "합친 본문"}})
			if err != nil {
				t.Fatal(err)
			}
			id := res.Created
			if id == "" {
				id = res.Changed[0]
			}
			merged := stateOf(t, s, id)
			body := "고친 본문"
			if _, err := s.Update(UpdateInput{ID: id, Body: &body, Action: "edit", Who: Who{Actor: ActorUser}}); err != nil {
				t.Fatal(err)
			}
			c.t = c.t.Add(time.Hour)
			if _, err := s.RestoreVersion(id, merged.Version, Who{Actor: ActorUser}); err != nil {
				t.Fatal(err)
			}
			if got := stateOf(t, s, id); got.ReviewDays != 30 || got.ReviewAt != c.t.UnixMilli()+30*dayMs {
				t.Errorf("되살린 판의 주기 %d 재검토일 %d", got.ReviewDays, got.ReviewAt)
			}
		})
	}
}

// 같은 본문의 다시 저장은 판을 만들지 않지만, 되돌리면 빠진 상태도 돌아온다.
func TestHeld_다시_저장을_되돌리면_빠진_채다(t *testing.T) {
	s, c := newTestStore(t)
	in := aiLearns(KindLesson, "배포 창은 화요일이다", "")
	in.Body = "화요일 오전에 연다"
	m := heldMemory(t, s, c, in)
	again := func(ref, body string) string {
		c.t = c.t.Add(time.Minute)
		x := in
		x.Source, x.Body = Source{Kind: SourceSession, Ref: ref}, body
		saved, rep := mustSave(t, s, x)
		if saved.ID != m.ID {
			t.Fatalf("새 기억 %s", saved.ID)
		}
		return rep.ChangeID
	}
	one := again("host:1", in.Body)
	backAgain(t, s, c, "다시 저장", m)
	res, err := s.Revert(one, Who{Actor: ActorUser})
	if err != nil {
		t.Fatal(err)
	}
	stillHeld(t, s, c, "다시 저장 되돌리기", m)
	// 되돌리기를 되돌리면 확인이 돌아온다.
	revert(t, s, res.ChangeID)
	if stateOf(t, s, m.ID).HeldForReview(c.t) {
		t.Error("되돌리기의 되돌리기가 확인을 되살리지 않았습니다")
	}
	lapse(c)
	m = stateOf(t, s, m.ID)
	// 두 번 다시 저장한 것을 새것부터 되돌린다.
	first := again("host:2", in.Body)
	second := again("host:3", in.Body)
	mid := c.t.Add(-time.Minute).UnixMilli() + heldPeriod*dayMs
	revert(t, s, second)
	if got := stateOf(t, s, m.ID).ReviewAt; got != mid {
		t.Errorf("나중 저장만 되돌림: %d, want %d", got, mid)
	}
	revert(t, s, first)
	stillHeld(t, s, c, "둘 다 되돌리기", m)
	// 그 뒤에 따로 확인한 것은 옛 저장을 되돌려도 남는다.
	third := again("host:4", in.Body)
	c.t = c.t.Add(time.Hour)
	if _, err := s.Reviewed(m.ID, Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	at := stateOf(t, s, m.ID).ReviewAt
	revert(t, s, third)
	if got := stateOf(t, s, m.ID).ReviewAt; got != at {
		t.Errorf("뒤의 확인이 사라졌습니다: %d, want %d", got, at)
	}
	// 새 본문의 다시 저장도 되돌리면 빠진 채다.
	lapse(c)
	m = stateOf(t, s, m.ID)
	revert(t, s, again("host:5", "수요일에 연다"))
	stillHeld(t, s, c, "새 본문 저장 되돌리기", m)
}

// 다시 저장한 뒤에 무엇을 더 했든, 그것까지 모두 되돌리면 빠진 채다: 판이 올랐는지는 상관없다.
func TestHeld_다시_저장과_뒤의_변경을_모두_되돌리면_빠진_채다(t *testing.T) {
	who := aiIn("s-again")
	body, aliases := "화요일 오후에 연다", []string{"배포 요일"}
	for name, later := range map[string]func(s *Store, id string) error{
		"본문 고침": func(s *Store, id string) error {
			_, err := s.Update(UpdateInput{ID: id, Body: &body, Who: who})
			return err
		},
		"재검토함": func(s *Store, id string) error { _, err := s.Reviewed(id, who); return err },
		"고정":   func(s *Store, id string) error { _, err := s.Pin(id, who); return err },
		"별칭": func(s *Store, id string) error {
			_, err := s.Update(UpdateInput{ID: id, Aliases: &aliases, Who: who})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			in := aiLearns(KindLesson, "배포 창은 화요일이다", "")
			in.Body = "화요일 오전에 연다"
			m := heldMemory(t, s, c, in)
			in.Who, in.Source = who, Source{Kind: SourceSession, Ref: "host:again"}
			if saved, _ := mustSave(t, s, in); saved.ID != m.ID {
				t.Fatalf("새 기억 %s", saved.ID)
			}
			c.t = c.t.Add(time.Minute)
			if err := later(s, m.ID); err != nil {
				t.Fatal(err)
			}
			if stateOf(t, s, m.ID).HeldForReview(c.t) {
				t.Fatal("다시 저장했는데 돌아오지 않았습니다")
			}
			if _, err := s.RevertSession(who.Session, Who{Actor: ActorUser}); err != nil {
				t.Fatal(err)
			}
			stillHeld(t, s, c, name+" 뒤 세션 되돌리기", m)
		})
	}
}

// 고정은 확인이 아니다: 다시 저장만 되돌려도 빠진다.
func TestHeld_다시_저장한_뒤_고정하고_저장만_되돌리면_빠진_채다(t *testing.T) {
	s, c := newTestStore(t)
	in := aiLearns(KindLesson, "배포 창은 화요일이다", "")
	m := heldMemory(t, s, c, in)
	in.Source = Source{Kind: SourceSession, Ref: "host:again"}
	_, rep := mustSave(t, s, in)
	if _, err := s.Pin(m.ID, Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	revert(t, s, rep.ChangeID)
	stillHeld(t, s, c, "고정한 뒤 저장만 되돌리기", m)
	if !stateOf(t, s, m.ID).Pinned {
		t.Error("고정이 사라졌습니다")
	}
}

// 다시 저장 여러 건을 어느 차례로 되돌려도 결과가 같다. 되돌리기를 되돌린 것은 확인으로 남는다.
func TestHeld_다시_저장_여러_건은_어느_차례로_되돌려도_빠진_채다(t *testing.T) {
	for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		s, c := newTestStore(t)
		in := aiLearns(KindLesson, "배포 창은 화요일이다", "")
		m := heldMemory(t, s, c, in)
		var saves []string
		for _, ref := range []string{"host:1", "host:2", "host:3"} {
			c.t = c.t.Add(time.Minute)
			in.Source = Source{Kind: SourceSession, Ref: ref}
			_, rep := mustSave(t, s, in)
			saves = append(saves, rep.ChangeID)
		}
		for i, n := range order {
			if got := stateOf(t, s, m.ID); got.HeldForReview(c.t) {
				t.Errorf("%v: %d건만 되돌렸는데 빠졌습니다", order, i)
			}
			revert(t, s, saves[n])
		}
		stillHeld(t, s, c, "차례 "+fmt.Sprint(order), m)
	}

	s, c := newTestStore(t)
	in := aiLearns(KindLesson, "배포 창은 화요일이다", "")
	m := heldMemory(t, s, c, in)
	var saves []string
	for _, ref := range []string{"host:1", "host:2"} {
		c.t = c.t.Add(time.Minute)
		in.Source = Source{Kind: SourceSession, Ref: ref}
		_, rep := mustSave(t, s, in)
		saves = append(saves, rep.ChangeID)
	}
	res, err := s.Revert(saves[0], Who{Actor: ActorUser})
	if err != nil {
		t.Fatal(err)
	}
	revert(t, s, res.ChangeID) // 첫 저장의 되돌리기를 되돌린다: 그 확인은 다시 산다
	revert(t, s, saves[1])
	if stateOf(t, s, m.ID).HeldForReview(c.t) {
		t.Error("첫 저장의 확인이 살아 있는데 빠졌습니다")
	}
}

// 저장, 판을 올리는 변경, 되돌리기, 되돌리기의 되돌리기를 있을 수 있는 모든 차례로 해 본다. 재검토일은 늘 지금 글을
// 확인한 살아 있는 변경 가운데 마지막 것이 준 날이고, 그런 변경이 없으면 처음의 날이라 빠진 채다.
func TestHeld_모든_차례에서_살아_있는_확인만_남는다(t *testing.T) {
	aliases := []string{"배포 요일"}
	body := "수요일 오전에 연다"
	others := map[string]func(s *Store, id string) (string, error){
		"고정": func(s *Store, id string) (string, error) {
			_, err := s.Pin(id, Who{Actor: ActorUser})
			return lastChange(t, s), err
		},
		"재검토함": func(s *Store, id string) (string, error) {
			_, err := s.Reviewed(id, Who{Actor: ActorUser})
			return lastChange(t, s), err
		},
		"별칭": func(s *Store, id string) (string, error) {
			_, err := s.Update(UpdateInput{ID: id, Aliases: &aliases})
			return lastChange(t, s), err
		},
		"본문": func(s *Store, id string) (string, error) {
			_, err := s.Update(UpdateInput{ID: id, Body: &body})
			return lastChange(t, s), err
		},
	}
	type plan struct {
		start string // S = 다시 저장, X = 판을 올리는 변경
		steps int    // 그 뒤에 할 되돌리기 수
	}
	run := func(t *testing.T, p plan, other func(*Store, string) (string, error), picks []int) {
		s, c := newTestStore(t)
		in := aiLearns(KindLesson, "배포 창은 화요일이다", "")
		in.Body = "화요일 오전에 연다"
		m := heldMemory(t, s, c, in)
		type line struct {
			last  string // 이 변경에서 이어진 마지막 되돌리기
			alive bool
			at    int64  // 이 변경이 준 날(날을 옮기지 않았으면 0)
			body  string // 그때의 글
		}
		var lines []line
		for i, k := range p.start {
			c.t = c.t.Add(time.Minute)
			was := stateOf(t, s, m.ID)
			l := line{alive: true}
			if k == 'X' {
				var err error
				if l.last, err = other(s, m.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				again := in
				again.Body, again.Source = was.Body, Source{Kind: SourceSession, Ref: fmt.Sprint("host:", i)}
				_, rep := mustSave(t, s, again)
				l.last = rep.ChangeID
			}
			if now := stateOf(t, s, m.ID); now.ReviewAt != was.ReviewAt {
				l.at, l.body = now.ReviewAt, now.Body
			}
			lines = append(lines, l)
		}
		for _, n := range picks {
			c.t = c.t.Add(time.Minute)
			res, err := s.Revert(lines[n].last, Who{Actor: ActorUser})
			var conflict *RevertConflict
			if errors.As(err, &conflict) {
				return // 뒤의 변경이 있어 거절되는 차례
			} else if err != nil {
				t.Fatal(err)
			}
			lines[n].last, lines[n].alive = res.ChangeID, !lines[n].alive
			got, want := stateOf(t, s, m.ID), m.ReviewAt
			for _, l := range lines {
				if l.alive && l.at != 0 && l.body == got.Body {
					want = l.at
				}
			}
			if got.ReviewAt != want {
				t.Errorf("%s %v: 재검토일 %d, want %d", p.start, picks, got.ReviewAt, want)
				return
			}
		}
	}
	var all func(p plan, picks []int, f func([]int))
	all = func(p plan, picks []int, f func([]int)) {
		if len(picks) == p.steps {
			f(slices.Clone(picks))
			return
		}
		for n := range len(p.start) {
			all(p, append(picks, n), f)
		}
	}
	for _, p := range []plan{{"SS", 5}, {"SSS", 4}} {
		all(p, nil, func(picks []int) { run(t, p, nil, picks) })
	}
	for name, other := range others {
		t.Run(name, func(t *testing.T) {
			for _, p := range []plan{{"SX", 4}, {"XS", 4}, {"SXS", 3}} {
				all(p, nil, func(picks []int) { run(t, p, other, picks) })
			}
		})
	}
}

// 되돌린 뒤에 다시 저장한 것들은 옮기기 전의 날이 모두 같다. 되돌린 것을 되살리면 그 가운데 마지막 저장의 날이 남는다.
func TestHeld_되돌리고_다시_저장한_것도_마지막_저장의_날이_남는다(t *testing.T) {
	s, c := newTestStore(t)
	in := aiLearns(KindLesson, "배포 창은 화요일이다", "")
	m := heldMemory(t, s, c, in)
	undo := func(change string) string {
		res, err := s.Revert(change, Who{Actor: ActorUser})
		if err != nil {
			t.Fatal(err)
		}
		return res.ChangeID
	}
	var last []string
	var at []int64
	for i := range 3 {
		c.t = c.t.Add(time.Minute)
		in.Source = Source{Kind: SourceSession, Ref: fmt.Sprint("host:", i)}
		_, rep := mustSave(t, s, in)
		at = append(at, stateOf(t, s, m.ID).ReviewAt)
		last = append(last, rep.ChangeID)
		if i < 2 {
			last[i] = undo(last[i])
			stillHeld(t, s, c, "저장마다 되돌리기", m)
		}
	}
	undo(last[1]) // 되돌린 둘을 되살린다
	undo(last[0])
	undo(last[2])
	if got := stateOf(t, s, m.ID).ReviewAt; got != at[1] {
		t.Errorf("재검토일 %d, want %d(살아 있는 마지막 저장)", got, at[1])
	}
}

// 저장은 그때의 글만 확인한다: 합친 글을 다시 저장한 뒤 합치기를 되돌리면, 아무도 확인하지 않은 옛 글은 빠진 채다.
func TestHeld_합친_글의_저장은_옛_글을_확인하지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	learn := func(title, body string) Memory {
		in := aiLearns(KindLesson, title, "")
		in.Body, in.ReviewAfterDays = body, heldPeriod
		m, _ := mustSave(t, s, in)
		return m
	}
	a, b := learn("로그 줄의 모양", "한 줄에 사건 하나"), learn("배포 창의 요일", "화요일 오전")
	lapse(c)
	a = stateOf(t, s, a.ID)
	if _, err := s.AutoApply(AutoInput{Kind: ProposalMerge, Title: "합치기", MemoryIDs: []string{a.ID, b.ID},
		Payload: Payload{MergedTitle: a.Title, MergedBody: "합친 글"}}); err != nil {
		t.Fatal(err)
	}
	merge := lastChange(t, s)
	in := aiLearns(KindLesson, a.Title, "")
	in.Body, in.Source = "합친 글", Source{Kind: SourceSession, Ref: "host:merged"}
	if saved, _ := mustSave(t, s, in); saved.ID != a.ID || saved.HeldForReview(c.t) {
		t.Fatalf("합친 기억의 다시 저장: %s, held %v", saved.ID, saved.HeldForReview(c.t))
	}
	revert(t, s, merge)
	if got := stateOf(t, s, a.ID); got.Body != a.Body {
		t.Fatalf("되돌린 글 %q", got.Body)
	}
	stillHeld(t, s, c, "합치기 되돌리기", a)
}

// 앞의 확인을 되돌려도, 그 뒤에 같은 글을 다시 저장한 확인은 남는다.
func TestHeld_앞의_확인을_되돌려도_뒤의_저장은_남는다(t *testing.T) {
	s, c := newTestStore(t)
	in := aiLearns(KindLesson, "배포 창은 화요일이다", "")
	m := heldMemory(t, s, c, in)
	if _, err := s.Reviewed(m.ID, Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	reviewed := lastChange(t, s)
	c.t = c.t.Add(time.Minute)
	in.Source = Source{Kind: SourceSession, Ref: "host:again"}
	mustSave(t, s, in)
	revert(t, s, reviewed)
	backAgain(t, s, c, "재검토 되돌리기", m)
}

// 다른 세션이 고정한 것까지 세션마다 되돌려도 빠진 채다.
func TestHeld_세션마다_되돌려도_빠진_채다(t *testing.T) {
	for _, order := range [][]string{{"s-x", "s-y"}, {"s-y", "s-x"}} {
		s, c := newTestStore(t)
		in := aiLearns(KindLesson, "배포 창은 화요일이다", "")
		m := heldMemory(t, s, c, in)
		in.Who, in.Source = aiIn("s-x"), Source{Kind: SourceSession, Ref: "host:x"}
		mustSave(t, s, in)
		if _, err := s.Pin(m.ID, aiIn("s-y")); err != nil {
			t.Fatal(err)
		}
		for _, session := range order {
			if _, err := s.RevertSession(session, Who{Actor: ActorUser}); err != nil {
				t.Fatal(err)
			}
		}
		stillHeld(t, s, c, fmt.Sprint("세션 차례 ", order), m)
	}
}

// lastChange is the id of the newest ledger line.
func lastChange(t *testing.T, s *Store) string {
	t.Helper()
	var id string
	if err := s.db.QueryRow(`SELECT id FROM ledger ORDER BY rowid DESC LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// 배우는 정리가 빠진 채로 고친 것은 확인이 아니다: 그 뒤의 다른 변경을 되돌려도 빠진 채다.
func TestHeld_배우는_정리_뒤의_변경을_되돌려도_빠진_채다(t *testing.T) {
	user := Who{Actor: ActorUser}
	in := aiLearns(KindLesson, "로그는 한 줄로 남긴다", "")
	in.Body, in.Scope = "로그 한 줄에 사건 하나를 적는다", ScopeGlobal
	for name, change := range map[string]func(s *Store, id string) error{
		"고정":   func(s *Store, id string) error { _, err := s.Pin(id, user); return err },
		"재검토함": func(s *Store, id string) error { _, err := s.Reviewed(id, user); return err },
		"다시 저장": func(s *Store, id string) error {
			again := in
			again.Source = Source{Kind: SourceSession, Ref: "host:again"}
			_, _, err := s.SaveWith(again)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			m := heldMemory(t, s, c, in)
			tk, ids := materialRun(t, s, LearnOptions{})
			it := addItem(ids[0], m.Title, m.Body)
			it.Kind, it.MemoryID, it.MemoryKind, it.Tags = LearnSupersede, m.ID, KindLesson, []string{"로그"}
			for _, r := range report(t, s, tk, LearnOptions{}, it) {
				if !r.Applied {
					t.Fatalf("정리가 거절됨: %+v", r)
				}
			}
			stillHeld(t, s, c, "정리", m)
			if err := change(s, m.ID); err != nil {
				t.Fatal(err)
			}
			revert(t, s, lastChange(t, s))
			stillHeld(t, s, c, name+" 되돌리기", m)
		})
	}
}

// 합치기는 남는 기억을 두 번 쓴다: 되돌리기를 되돌려도 그 사이 판의 날을 확인으로 읽지 않는다.
func TestHeld_합치기의_되돌리기를_되돌려도_빠진_채다(t *testing.T) {
	s, c := newTestStore(t)
	learn := func(title, body string) Memory {
		in := aiLearns(KindLesson, title, "")
		in.Body, in.ReviewAfterDays = body, heldPeriod
		m, _ := mustSave(t, s, in)
		return m
	}
	a, b := learn("로그 줄의 모양", "한 줄에 사건 하나"), learn("배포 창의 요일", "화요일 오전")
	lapse(c)
	if _, err := s.AutoApply(AutoInput{Kind: ProposalMerge, Title: "합치기", MemoryIDs: []string{a.ID, b.ID},
		Payload: Payload{MergedTitle: a.Title, MergedBody: "합친 글"}}); err != nil {
		t.Fatal(err)
	}
	merged := stateOf(t, s, a.ID)
	stillHeld(t, s, c, "합치기", merged)
	revert(t, s, lastChange(t, s))
	stillHeld(t, s, c, "합치기 되돌리기", stateOf(t, s, a.ID))
	revert(t, s, lastChange(t, s))
	stillHeld(t, s, c, "합치기 되살리기", merged)
}

// 주기를 줄였다가 다시 늘린 기억에서, 줄이기 전의 확인이 되살아나지 않는다.
func TestHeld_주기를_줄이기_전의_확인은_되살아나지_않는다(t *testing.T) {
	user := Who{Actor: ActorUser}
	s, c := newTestStore(t)
	in := aiLearns(KindLesson, "배포 창은 화요일이다", "")
	in.ReviewAfterDays = heldPeriod
	m, _ := mustSave(t, s, in)
	period := func(days int) {
		if _, err := s.Update(UpdateInput{ID: m.ID, ReviewAfterDays: days, Who: user}); err != nil {
			t.Fatal(err)
		}
	}
	c.t = c.t.Add(time.Minute)
	if _, err := s.Reviewed(m.ID, user); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Minute)
	period(7)
	c.t = c.t.Add(8 * 24 * time.Hour)
	period(heldPeriod)
	m = stateOf(t, s, m.ID)
	stillHeld(t, s, c, "주기만 늘리기", m)
	if _, err := s.Pin(m.ID, user); err != nil {
		t.Fatal(err)
	}
	revert(t, s, lastChange(t, s))
	stillHeld(t, s, c, "고정 되돌리기", m)
}
