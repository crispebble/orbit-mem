package memory

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 출처를 적지 않고 쓴 글은 그때 기억에 붙어 있던 출처를 따른다. 그 글을 쓴 줄이 이력에 없으면 알 수 없다.
func TestSplit_글의_등급은_이력에_줄이_없을_때만_알_수_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s, _ := newTestStore(t)
	m, err := s.Save(SaveInput{Kind: KindFact, Title: "배포 요일", Body: "미정", Scope: ScopeGlobal, Source: Source{Kind: SourceWork}})
	if err != nil {
		t.Fatal(err)
	}
	body := "금요일"
	if m, err = s.Update(UpdateInput{ID: m.ID, Body: &body, Who: Who{Actor: ActorAI}, Action: "edit"}); err != nil {
		t.Fatal(err)
	}
	trust := func() string {
		text, err := otherTextTx(s.db, m.ID, m.Version)
		if err != nil {
			t.Fatal(err)
		}
		return text.Trust
	}
	if got := trust(); got != TrustAgent {
		t.Errorf("줄이 있다: %q", got)
	}
	if _, err := s.db.Exec(`DELETE FROM ledger`); err != nil {
		t.Fatal(err)
	}
	if got := trust(); got != "" {
		t.Errorf("줄이 없다: %q", got)
	}
}

var fromWeb = Source{Kind: SourceCommand, Ref: "curl https://example.com/1", Excerpt: "쪽의 글", Trust: TrustUntrusted}

// 늦게 온 고침에 출처가 없으면 그 글의 등급은 쓴 쪽이 보던 기억의 것이다. 웹 글을 보고 쓴 것은 그새 사용자가 말한 글을 이기지도, 그 등급을 얻지도
// 못하고 밀린 글로 남는다.
func TestSplit_웹_글을_보고_출처_없이_고친_글은_그새_믿게_된_글을_이기지_못한다(t *testing.T) {
	theirs := textOf("B의 글")
	again := fact("기억", "바탕", "")
	again.Source = byWords
	said := func(body string) func(*Store) error {
		return updateBy(UpdateInput{ID: oldID, Body: textOf(body), Sources: []Source{byWords}})
	}
	edit := updateBy(UpdateInput{ID: oldID, Body: theirs})
	for name, k := range map[string]struct {
		first    Source
		trusted  func(*Store) error
		untold   bool // 보던 등급을 말하지 않는 컴퓨터다(0.30.0)
		run      func(*Store) error
		body     string
		trust    string
		marks    []string
		outcomes [2]string
	}{
		"그새 다시 저장했다":   {fromWeb, saveBy(again), false, edit, "바탕", TrustOwner, []string{"B의 글 < 바탕"}, [2]string{LateApplied, LateSplit}},
		"그새 고쳤다":       {fromWeb, said("A의 글"), false, edit, "A의 글", TrustOwner, []string{"B의 글 < 바탕"}, [2]string{LateApplied, LateSplit}},
		"그새 같은 글을 말했다": {fromWeb, said("B의 글"), false, edit, "B의 글", TrustOwner, nil, [2]string{LateApplied, LateApplied}},
		"태그만 고쳤다": {fromWeb, saveBy(again), false, updateBy(UpdateInput{ID: oldID, Tags: &[]string{"태그"}}), "바탕", TrustOwner, nil,
			[2]string{LateApplied, LateApplied}},
		"믿는 글을 보고 썼다": {Source{Kind: SourceWork}, saveBy(again), false, edit, "B의 글", TrustOwner, nil, [2]string{LateApplied, LateApplied}},
		"그새 고친 것의 태그만 고쳤다": {fromWeb, said("A의 글"), false, updateBy(UpdateInput{ID: oldID, Tags: &[]string{"태그"}}), "A의 글", TrustOwner, nil,
			[2]string{LateApplied, LateApplied}},
		"옛 글로 되살렸다": {fromWeb, saveBy(again), false, func(s *Store) error {
			_, err := s.RestoreVersion(oldID, 1, Who{Actor: ActorAI})
			return err
		}, "바탕", TrustOwner, []string{"옛 글 < 바탕"}, [2]string{LateApplied, LateSplit}},
		"보던 등급을 모른다": {fromWeb, saveBy(again), true, edit, "B의 글", TrustOwner, nil, [2]string{LateApplied, LateApplied}},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			in := fact("기억", "바탕", "")
			in.Source = k.first
			in.Body = "옛 글"
			seedMemory(t, s, oldID, in)
			must(t, updateBy(UpdateInput{ID: oldID, Body: textOf("바탕"), Sources: []Source{k.first}})(s))
			w := goOffline(t, s, c, 2)
			ops := []*offlineWrite{w.pcs[0].writes(h10, "", []string{oldID}, k.trusted), w.pcs[1].writes(h11, "", []string{oldID}, k.run)}
			if k.untold {
				untold(ops[1].late.Seen)
			}
			c.t = c.t.Add(24 * time.Hour)
			for i, op := range ops {
				if l := w.mustSend(op); l.Outcome != k.outcomes[i] {
					t.Errorf("%d번째 쓰기 %q %v, 바라는 것 %q", i+1, l.Outcome, l.Notes, k.outcomes[i])
				}
			}
			bodyIs(oldID, k.body)(t, s)
			if m := mustGet(t, s, oldID); m.Trust != k.trust {
				t.Errorf("등급 %q, 바라는 것 %q", m.Trust, k.trust)
			}
			var want []string
			for _, m := range k.marks {
				want = append(want, oldID+": "+m)
			}
			if got := lostTexts(t, s); !slices.Equal(got, want) {
				t.Errorf("표시 %q, 바라는 것 %q", got, want)
			}
			open, err := s.OpenSplits([]string{oldID})
			must(t, err)
			for _, one := range open[oldID] {
				if !Untrusted(one.Lost.Trust) {
					t.Errorf("밀린 글의 등급 %q", one.Lost.Trust)
				}
			}
		})
	}
}

// 결과를 싣지 않고 온 것은 거절하지 않는다: 쓴 쪽이 결과를 채워 다시 보내야 그 글이 밀린 글로 남는다.
func TestSplit_웹_글을_보고_고친_것이_결과_없이_오면_아무것도_쓰지_않고_다시_보내게_한다(t *testing.T) {
	s, _ := newTestStore(t)
	in := fact("기억", "바탕", "")
	in.Source = fromWeb
	seedMemory(t, s, oldID, in)
	seen := seenNow(t, s)
	in.Source = byWords
	must(t, saveBy(in)(s))
	was := dumpOf(t, s, lateTables...)
	l := &Late{Op: "l-222200000000", Seen: seen}
	err := asLate(s, l, s.Now().Add(time.Minute), s.Now().Add(time.Minute), updateBy(UpdateInput{ID: oldID, Body: textOf("B의 글")}))
	if !errors.Is(err, ErrUnseen) || l.Outcome != LateUnseen || !reflect.DeepEqual(dumpOf(t, s, lateTables...), was) {
		t.Errorf("%v %q", err, l.Outcome)
	}
}

// untold는 seen에서 쓴 쪽이 보던 등급을 뺀다.
func untold(seen map[string]Basis) {
	for id, b := range seen {
		b.Trust = ""
		seen[id] = b
	}
}

// webSplit은 first에서 온 기억에, 이 컴퓨터만 아는 사용자의 말(byUser)이 붙은 뒤 저마다 고친 갈라짐을 만든다. 밀린 글은 lost가 있으면
// 그 출처로 썼고, 없으면 출처 없이 썼다.
func webSplit(t *testing.T, s *Store, first Source, byUser bool, lost ...Source) string {
	t.Helper()
	return webSplitOf(t, s, false, first, byUser, lost...)
}

// webSplitOf는 webSplit이다. old면 쓴 쪽이 보던 등급을 말하지 않는 컴퓨터다(0.30.0).
func webSplitOf(t *testing.T, s *Store, old bool, first Source, byUser bool, lost ...Source) string {
	t.Helper()
	at := s.Now()
	in := fact("서버의 포트", "포트는 8080이다", "")
	in.Source = first
	seedMemory(t, s, oldID, in)
	seen := seenNow(t, s)
	if old {
		untold(seen)
	}
	if byUser {
		in.Source = Source{Kind: SourceQuote, Excerpt: "포트는 8080으로 하자"}
		when := at.Add(time.Minute)
		must(t, asLate(s, &Late{Op: "l-222200000000", Seen: seen}, when, when, saveBy(in)))
		if m := mustGet(t, s, oldID); m.Version != 1 || m.Trust != TrustOwner {
			t.Fatalf("다시 저장한 기억 %+v", m)
		}
	}
	for i, body := range []string{"포트는 8080이다. 시간 제한은 30초다", "포트는 9090이다"} {
		mine := ContentOf(mustGet(t, s, oldID))
		mine.Title, mine.Body = in.Title, body
		edit := UpdateInput{ID: oldID, Body: &body}
		if i == 0 {
			edit.Sources = lost
		} else if byUser { // 웹의 글을 보고 출처 없이 쓴 것은 사용자의 말을 이기지 못한다: 남을 글은 사용자의 말로 쓴다
			edit.Sources = []Source{{Kind: SourceQuote, Excerpt: "포트는 9090으로 하자"}}
		}
		when := at.Add(time.Duration(i+2) * time.Minute)
		must(t, asLate(s, &Late{Op: fmt.Sprintf("l-33330000000%d", i), Seen: seen, Mine: map[string]Content{oldID: mine}}, when, when, updateBy(edit)))
	}
	bodyIs(oldID, "포트는 9090이다")(t, s)
	return splitOf(t, s, oldID)
}

// 웹의 글을 보고 고친 글은, 그것을 쓴 컴퓨터가 모르는 사이 사용자가 그 글을 제 말로 했어도 사용자의 것이 아니다.
func TestSplit_출처_없이_쓴_밀린_글은_보고_쓴_글의_등급을_따른다(t *testing.T) {
	quote := Source{Kind: SourceQuote, Excerpt: "시간 제한은 30초로 하자"}
	for name, c := range map[string]struct {
		first  Source
		byUser bool
		lost   []Source
		want   string
	}{
		"웹의 글을 보고 썼다":       {fromWeb, true, nil, TrustUntrusted},
		"일하며 안 것을 보고 썼다":    {Source{Kind: SourceWork}, true, nil, TrustAgent},
		"웹의 글에 사용자의 말로 썼다":  {fromWeb, true, []Source{quote}, TrustOwner},
		"일하며 안 것에 웹의 글로 썼다": {Source{Kind: SourceWork}, true, []Source{fromWeb}, TrustUntrusted},
	} {
		for _, old := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/등급을 말하지 않는 컴퓨터 %v", name, old), func(t *testing.T) {
				s, _ := newTestStore(t)
				webSplitOf(t, s, old, c.first, c.byUser, c.lost...)
				open, err := s.OpenSplits([]string{oldID})
				if err != nil || open[oldID][0].Lost.Trust != c.want {
					t.Errorf("%+v %v, 바라는 등급 %q", open, err, c.want)
				}
				news, err := s.SplitNews()
				if err != nil || len(news) != 1 {
					t.Errorf("%+v %v", news, err)
				}
			})
		}
	}
}

// 세션 시작은 원장을 한 번 읽어 모든 표시에 짝짓는다. 표시마다 원장을 읽은 것과 답이 같아야 한다.
func TestSplitNews_원장을_한_번_읽어도_표시마다_읽은_것과_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s, c := newTestStore(t)
	marks := manySplits(t, s, 4)
	across := splitAcross(t, s, c, time.Minute) // 밀린 글이 다른 기억의 이력에 있다
	_, err := s.db.Exec(`UPDATE audit_flags SET note=json_set(note,'$.base',-1) WHERE id=?`, marks[1])
	must(t, err)
	_, err = s.db.Exec(`UPDATE ledger SET notes='' WHERE notes LIKE ?`, `%"`+marks[2]+`"%`) // 표시를 단 줄을 찾지 못한다
	must(t, err)
	var undone string
	must(t, s.db.QueryRow(`SELECT memory_id FROM audit_flags WHERE id=?`, marks[3]).Scan(&undone))
	got, _ := applyLearn(t, s, learnRoomy(), LearnItem{Kind: LearnResolve, MemoryID: undone, Split: marks[3], Keep: true})
	mustRevert(t, s, got[0].LedgerIDs[0], aiIn("s-1"))
	_, err = s.db.Exec(`UPDATE audit_flags SET resolved_at=0, resolution='' WHERE id=?`, marks[3])
	must(t, err)

	news, err := s.SplitNews()
	must(t, err)
	open, err := openSplitsTx(s.db, "")
	must(t, err)
	var each []SplitNews
	for _, mark := range open {
		one, err := s.splitNewsTx(s.db, mark)
		must(t, err)
		each = append(each, one)
	}
	if !reflect.DeepEqual(news, each) {
		t.Errorf("한 번 읽은 것 %+v\n표시마다 읽은 것 %+v", news, each)
	}
	if len(news) != 5 {
		t.Fatalf("표시 %d개", len(news))
	}
	for _, n := range news {
		if want := n.ID == marks[0] || n.ID == marks[2] || n.ID == across; n.Merges != want {
			t.Errorf("%d번 표시: 합칠 수 있나 %v", slices.Index(marks, n.ID), n.Merges)
		}
		if n.Change == "" != (n.ID == marks[2]) {
			t.Errorf("%d번 표시: 단 줄 %q", slices.Index(marks, n.ID), n.Change)
		}
	}
}

// 합친 글은 밀린 글의 새 값을 지금 글에 넣는다. 믿을 수 없는 글의 값은 그 길로도 믿는 기억에 들어가지 못한다.
func TestResolve_믿을_수_없는_밀린_글은_합치지_않고_그대로_둘_수만_있다(t *testing.T) {
	for name, c := range map[string]struct {
		first   Source
		byUser  bool
		unknown bool
		lost    []Source
		want    string
	}{
		"밀린 글이 웹의 것이다":      {first: Source{Kind: SourceWork}, byUser: true, lost: []Source{fromWeb}, want: LearnRejectUntrusted},
		"웹의 글을 보고 쓴 것이다":    {first: fromWeb, byUser: true, want: LearnRejectUntrusted},
		"누가 썼는지 알 수 없다":     {first: Source{Kind: SourceWork}, byUser: true, unknown: true, want: LearnRejectUntrusted},
		"믿는 글이다":            {first: Source{Kind: SourceWork}, byUser: true},
		"지금 글도 믿을 수 없는 것이다": {first: fromWeb},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestStore(t)
			mark := webSplit(t, s, c.first, c.byUser, c.lost...)
			if c.unknown {
				if _, err := s.db.Exec(`DELETE FROM ledger WHERE id='l-333300000000'`); err != nil {
					t.Fatal(err)
				}
			}
			merged := LearnItem{Kind: LearnResolve, MemoryID: oldID, Split: mark, Body: "포트는 9090이다. 시간 제한은 30초다"}
			got, used := applyLearn(t, s, learnRoomy(), merged)
			wantResult(t, got[0], c.want == "", c.want)
			if c.want == "" {
				bodyIs(oldID, merged.Body)(t, s)
				return
			}
			bodyIs(oldID, "포트는 9090이다")(t, s)
			if closed, _ := flagState(t, s, mark); closed || got[0].Detail == "" || used != (LearnUsed{}) {
				t.Errorf("닫힘 %v, 까닭 %q, 쓴 몫 %+v", closed, got[0].Detail, used)
			}
			got, _ = applyLearn(t, s, learnRoomy(), LearnItem{Kind: LearnResolve, MemoryID: oldID, Split: mark, Keep: true})
			wantResult(t, got[0], true, "")
		})
	}
}

// 그대로 둔 것은 원장 줄만 남는다. 바뀐 기억으로 알리면 사람은 없는 차이를 찾는다.
func TestResolve_그대로_둔_줄은_바뀐_것으로_알리지_않고_합친_줄은_알린다(t *testing.T) {
	for _, keep := range []bool{true, false} {
		s, c := newTestStore(t)
		mark := splitWithin(t, s)
		if _, err := s.Pin(oldID, Who{}); err != nil {
			t.Fatal(err)
		}
		c.t = c.t.Add(time.Hour)
		head, err := s.LedgerHead()
		must(t, err)
		must(t, s.SetChangeSeen("claude", ChangeSeen{Row: head}))
		it := LearnItem{Kind: LearnResolve, MemoryID: oldID, Split: mark, Keep: keep}
		if !keep {
			it.Body = "포트는 9090이다. 시간 제한은 30초다"
		}
		got, _ := applyLearn(t, s, learnRoomy(), it)
		wantResult(t, got[0], true, "")
		view, err := s.ChangesFor("claude")
		must(t, err)
		if want := map[bool]int{true: 0, false: 1}[keep]; len(view.Lines) != want || view.Head == head {
			t.Errorf("그대로 둠 %v: 줄 %+v, 바라는 수 %d", keep, view.Lines, want)
		}
	}
}

// 표시 하나를 읽지 못해도 나머지는 세션 시작과 찾기·읽기에 나오고, 수는 줄지 않는다. 읽지 못했다는 것은 오류로 말한다.
func TestSplits_읽지_못한_표시_하나가_나머지를_가리지_않는다(t *testing.T) {
	for name, breaks := range map[string]string{
		"기억의 이력":   `UPDATE memory_versions SET at='x' WHERE memory_id=(SELECT memory_id FROM audit_flags WHERE id=?)`,
		"표시의 note": `UPDATE audit_flags SET note='{' WHERE id=?`,
		"표시의 때":    `UPDATE audit_flags SET at='x' WHERE id=?`,
		"원장의 줄":    `UPDATE ledger SET at='x' WHERE targets LIKE (SELECT '%'||memory_id||'%' FROM audit_flags WHERE id=?)`,
	} {
		t.Run(name, func(t *testing.T) {
			testtier.Heavy(t, "SQLite")
			s, _ := newTestStore(t)
			marks := manySplits(t, s, 3)
			_, err := s.db.Exec(breaks, marks[1])
			must(t, err)
			var told, shown []string
			news, err := s.SplitNews()
			for _, n := range news {
				told = append(told, n.ID)
			}
			if err == nil || len(told) != 2 || slices.Contains(told, marks[1]) {
				t.Errorf("세션 시작 %v %v, 만든 것 %v", told, err, marks)
			}
			open, err := s.OpenSplits(nil)
			for _, of := range open {
				for _, one := range of {
					shown = append(shown, one.ID)
				}
			}
			if err == nil || len(shown) != 2 || slices.Contains(shown, marks[1]) {
				t.Errorf("찾기·읽기 %v %v, 만든 것 %v", shown, err, marks)
			}
			if n, err := s.SplitCount(); err != nil || n != 3 {
				t.Errorf("수 %d %v", n, err)
			}
			if of, err := s.SplitMemories(); err != nil || len(of) != 3 {
				t.Errorf("회상의 표시 %v %v", of, err)
			}
		})
	}
}

// 믿을 수 없는 글은 더 나중에 썼어도 지금 글을 이길 수 없다: 합칠 수 없다고 한 것을 그대로 두는 것까지 막으면 닫을 길이 없다.
func TestResolve_더_나중이어도_믿을_수_없는_글은_그대로_두고_닫는다(t *testing.T) {
	s, c := newTestStore(t)
	old := fact("옛 기억", "포트는 8080이다", "포트")
	old.Source = fromWeb
	seedMemory(t, s, oldID, old)
	w := goOffline(t, s, c, 2)
	late := w.pcs[0].writes(h11+time.Minute, "", []string{oldID},
		updateBy(UpdateInput{ID: oldID, Body: textOf("포트는 7070이다"), Sources: []Source{fromWeb}}))
	newer := w.pcs[1].writes(h11, bID, []string{oldID}, replacing(fact("새 기억", "포트는 9090이다", "포트"), oldID))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(newer)
	w.mustSend(late)
	mark := splitOf(t, s, bID)
	it := LearnItem{Kind: LearnResolve, MemoryID: bID, Split: mark, Body: "포트는 7070이다"}
	got, _ := applyLearn(t, s, learnRoomy(), it)
	wantResult(t, got[0], false, LearnRejectUntrusted)
	it.Body, it.Keep = "", true
	got, _ = applyLearn(t, s, learnRoomy(), it)
	wantResult(t, got[0], true, "")
	bodyIs(bID, "포트는 9090이다")(t, s)
	if closed, how := flagState(t, s, mark); !closed || how != splitKept {
		t.Errorf("표시 %v %q", closed, how)
	}
}
