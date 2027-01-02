package memory

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// 화면이 읽는 변경 기록이다(ledger_read.go).

func headsOf(t *testing.T, s *Store) []LedgerHead {
	t.Helper()
	heads, err := s.LedgerHeads()
	if err != nil {
		t.Fatal(err)
	}
	return heads
}

func changesOf(t *testing.T, s *Store, ids ...string) []LedgerChange {
	t.Helper()
	got, err := s.LedgerChanges(ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(ids) {
		t.Fatalf("%q의 변경이 %d개다", ids, len(got))
	}
	return got
}

func changeOfLine(t *testing.T, s *Store, id string) LedgerChange {
	t.Helper()
	return changesOf(t, s, id)[0]
}

func lineIDs(changes []LedgerChange) (out []string) {
	for _, c := range changes {
		out = append(out, c.ID)
	}
	return out
}

func setLedger(t *testing.T, s *Store, set, id string) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE ledger SET `+set+` WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
}

func TestLedgerReadHeads_적힌_차례이고_때가_같아도_흔들리지_않는다(t *testing.T) {
	s, _ := newTestStore(t) // 시계가 멈춰 있어 모든 줄의 때가 같다
	var want []string
	var id string
	want = append(want, changeBy(t, s, func(s *Store) error {
		m, _, err := s.SaveWith(lateSave("배포 시간", "금요일 오후", ""))
		id = m.ID
		return err
	}))
	for i := range 20 {
		want = append(want, changeBy(t, s, bodyEdit(id, fmt.Sprintf("글 %d", i))))
	}
	want = append(want, changeBy(t, s, reverting(want[len(want)-1])))
	// 때가 거꾸로인 줄도 적힌 자리에 있다
	setLedger(t, s, `at=1`, want[3])

	heads := headsOf(t, s)
	var got []string
	for _, h := range heads {
		got = append(got, h.ID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("차례 %q, 바라는 것 %q", got, want)
	}
	first, last := heads[0], heads[len(heads)-1]
	e, err := s.LedgerEntry(first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w := (LedgerHead{ID: e.ID, At: e.At, Written: e.At, Kind: ChangeSave, Actor: ActorAI, Channel: e.Channel, Connection: ConnectionLocal}); first != w {
		t.Errorf("첫 줄 %+v, 바라는 것 %+v", first, w)
	}
	if last.RevertOf != want[len(want)-2] || heads[len(heads)-2].RevertedBy != last.ID || last.Kind != ChangeRevert {
		t.Errorf("되돌리기 %+v, 그 앞 %+v", last, heads[len(heads)-2])
	}
}

func TestLedgerReadStandings_되돌리기와_다시_적용을_이어도_글이_선_것과_같다(t *testing.T) {
	s, c := newTestStore(t)
	type one struct{ id, first, base, edited, last string }
	var all []*one
	for i := range 3 {
		o := &one{base: fmt.Sprintf("바탕 %d", i), edited: fmt.Sprintf("고침 %d", i)}
		m, _, err := s.SaveWith(lateSave(fmt.Sprintf("기억 %d", i), o.base, ""))
		if err != nil {
			t.Fatal(err)
		}
		o.id, o.first = m.ID, changeBy(t, s, bodyEdit(m.ID, o.edited))
		o.last = o.first
		all = append(all, o)
	}
	live := map[string]bool{}
	for _, o := range all {
		live[o.id] = true
	}
	r := rand.New(rand.NewPCG(1, 2))
	for step := range 40 {
		c.t = c.t.Add(time.Duration(r.IntN(2)) * time.Minute)
		o := all[r.IntN(len(all))]
		res, err := s.Revert(o.last, ai)
		if err != nil {
			t.Fatal(step, err)
		}
		o.last, live[o.id] = res.ChangeID, !live[o.id]

		standings := Standings(headsOf(t, s))
		if len(standings) != 2*len(all) { // 저장과 고침이 첫 변경이고 되돌리기는 아니다
			t.Fatalf("%d: 첫 변경 %d개", step, len(standings))
		}
		for _, o := range all {
			got := standings[o.first]
			m, err := s.Get(o.id)
			if err != nil {
				t.Fatal(err)
			}
			if got.Live != (m.Body == o.edited) || got.Live != live[o.id] || got.Last.ID != o.last || len(got.With) != 0 {
				t.Fatalf("%d: %s %+v, 글 %q", step, o.id, got, m.Body)
			}
			if change := changeOfLine(t, s, got.Last.ID); change.Stuck != nil || change.After[o.id].Body != m.Body {
				t.Fatalf("%d: 끝줄 %v %q, 글 %q", step, change.Stuck, change.After[o.id].Body, m.Body)
			}
		}
	}
}

func TestLedgerReadChanges_남긴_버전과_연결을_준다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("옛 기억", "옛 글", ""))
	seedMemory(t, s, cID, fact("다른 기억", "다른 글", ""))
	linked := changeBy(t, s, func(s *Store) error {
		_, _, err := s.Link(LinkInput{From: oldID, To: cID, Note: "함께 본다", Origin: LinkOriginAI, Who: ai})
		return err
	})
	unlinked := changeBy(t, s, func(s *Store) error { _, err := s.Unlink(oldID, cID, LinkOriginAI, "", ai); return err })
	var newID string
	replaced := changeBy(t, s, func(s *Store) error {
		in := lateSave("새 기억", "새 글", "")
		in.Supersedes = []string{oldID}
		m, _, err := s.SaveWith(in)
		newID = m.ID
		return err
	})

	got := changesOf(t, s, replaced, linked, unlinked)
	if !slices.Equal(lineIDs(got), []string{replaced, linked, unlinked}) {
		t.Errorf("준 차례가 아니다: %q", lineIDs(got))
	}
	r, l, u := got[0], got[1], got[2]
	if r.After[newID].Body != "새 글" || r.After[oldID].State != StateSuperseded || r.After[oldID].SupersededBy != newID {
		t.Errorf("대체 %+v", r.After)
	}
	for _, c := range []LedgerChange{l, u} {
		if len(c.Linked) != 1 || c.Linked[0].Note != "함께 본다" || c.Imported || c.Stuck != nil {
			t.Errorf("%s의 연결 %+v %v %v", c.ProposalKind, c.Linked, c.Imported, c.Stuck)
		}
	}
	// 없는 id는 빠지고 같은 id는 한 번이다
	some, err := s.LedgerChanges([]string{"l-000000000000", linked, linked})
	if err != nil || !slices.Equal(lineIDs(some), []string{linked}) {
		t.Errorf("%q %v", lineIDs(some), err)
	}
}

func TestLedgerReadAbout_기억_하나의_줄만_새것부터_준다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("하나", "하나의 글", ""))
	seedMemory(t, s, cID, fact("둘", "둘의 글", ""))
	edit := changeBy(t, s, bodyEdit(oldID, "고친 글"))
	changeBy(t, s, bodyEdit(cID, "둘의 고친 글"))
	undo := changeBy(t, s, reverting(edit))
	link := changeBy(t, s, func(s *Store) error {
		_, _, err := s.Link(LinkInput{From: cID, To: oldID, Origin: LinkOriginAI, Who: ai})
		return err
	})
	got, err := s.LedgerAbout(oldID)
	if err != nil {
		t.Fatal(err)
	}
	// seedMemory의 저장 줄이 맨 끝이다
	if ids := lineIDs(got); len(ids) != 4 || !slices.Equal(ids[:3], []string{link, undo, edit}) {
		t.Fatalf("%q", ids)
	}
	if got[2].After[oldID].Body != "고친 글" || got[1].After[oldID].Body != "하나의 글" {
		t.Errorf("%q %q", got[2].After[oldID].Body, got[1].After[oldID].Body)
	}
	// 없는 기억도, id가 아닌 글도 남의 줄을 주지 않는다
	for _, id := range []string{"m-ffffffffffff", "%"} {
		if none, err := s.LedgerAbout(id); err != nil || len(none) != 0 {
			t.Errorf("%q: %q %v", id, lineIDs(none), err)
		}
	}
}

// 대체한 줄은 대신한 기억을 Targets에 적지 않을 수 있고, 되돌린 대체는 지금의 상태에 없다.
func TestLedgerReadReplacedBy_되돌린_대체도_주고_다른_줄은_주지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	winner, loser := "m-0000000000a1", "m-0000000000a2"
	seedMemory(t, s, winner, fact("새것", "새 글", ""))
	seedMemory(t, s, loser, fact("옛것", "옛 글", ""))
	c.t = c.t.Add(time.Hour)
	changeBy(t, s, bodyEdit(loser, "고친 옛 글"))
	if got, err := s.LedgerReplacedBy(winner); err != nil || len(got) != 0 {
		t.Fatalf("대체하기 전: %v %v", lineIDs(got), err)
	}
	c.t = c.t.Add(time.Hour)
	if _, err := s.SupersedeAs(loser, winner, "새것", ai); err != nil {
		t.Fatal(err)
	}
	heads := headsOf(t, s)
	line := heads[len(heads)-1].ID
	about, err := s.LedgerAbout(winner)
	if err != nil || slices.Contains(lineIDs(about), line) {
		t.Fatalf("바탕: 대체한 줄이 대신한 기억의 줄이다: %v %v", lineIDs(about), err)
	}
	want := func(at string, ids ...string) {
		t.Helper()
		if got, err := s.LedgerReplacedBy(winner); err != nil || !slices.Equal(lineIDs(got), ids) {
			t.Errorf("%s: %v %v, 바라는 것 %v", at, lineIDs(got), err, ids)
		}
	}
	want("대체한 뒤", line)
	c.t = c.t.Add(time.Hour)
	back := changeBy(t, s, reverting(line))
	want("되돌린 뒤", line)
	c.t = c.t.Add(time.Hour)
	want("다시 적용한 뒤", changeBy(t, s, reverting(back)), line)
	if got, err := s.LedgerReplacedBy(loser); err != nil || len(got) != 0 {
		t.Errorf("대체된 쪽: %v %v", lineIDs(got), err)
	}
}

func TestLedgerReadLinking_그_기억들의_연결을_더하거나_뗀_줄만_준다(t *testing.T) {
	s, c := newTestStore(t)
	a, b, other, far := "m-0000000000a1", "m-0000000000a2", "m-0000000000a3", "m-0000000000a4"
	for i, id := range []string{a, b, other, far} {
		seedMemory(t, s, id, fact(fmt.Sprintf("사실 %d", i), fmt.Sprintf("%d번 글", i), ""))
	}
	last := func() string {
		heads := headsOf(t, s)
		return heads[len(heads)-1].ID
	}
	link := func(from, to string) string {
		c.t = c.t.Add(time.Hour)
		if _, _, err := s.Link(LinkInput{From: from, To: to, Origin: LinkOriginAI, Who: ai}); err != nil {
			t.Fatal(err)
		}
		return last()
	}
	made, away := link(a, b), link(other, far)
	c.t = c.t.Add(time.Hour)
	changeBy(t, s, bodyEdit(a, `"links":["l-1"]을 말하는 글`)) // 연결을 말하는 글이지 연결이 아니다
	c.t = c.t.Add(time.Hour)
	if _, err := s.Unlink(a, b, LinkOriginAI, "", ai); err != nil {
		t.Fatal(err)
	}
	gone := last()
	back := changeBy(t, s, reverting(gone))
	for _, x := range []struct {
		ids, want []string
	}{{[]string{a}, []string{back, gone, made}}, {[]string{b}, []string{back, gone, made}}, {[]string{far}, []string{away}},
		{[]string{a, other}, []string{back, gone, away, made}}, {nil, nil}} {
		if got, err := s.LedgerLinking(x.ids); err != nil || !slices.Equal(lineIDs(got), x.want) {
			t.Errorf("%v: %v %v, 바라는 것 %v", x.ids, lineIDs(got), err, x.want)
		}
	}
}

// 원장의 한 줄이 깨져도(빈 글, 끊긴 JSON) 기억 화면이 쓰는 읽기는 된다: 그 줄만 넘긴다(scanLedger가 하는 대로).
func TestLedgerRead_깨진_줄이_있어도_대체와_연결을_읽는다(t *testing.T) {
	for name, broken := range map[string]string{
		"빈 targets":    `targets=''`,
		"끊긴 targets":   `targets='["m-'`,
		"빈 before":     `before=''`,
		"끊긴 links":     `before='{"links":["'`,
		"끊긴 linksGone": `before='{"linksGone":["'`,
		"끊긴 link":      `before='{"link":"'`,
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			winner, loser, other := "m-0000000000a1", "m-0000000000a2", "m-0000000000a3"
			for i, id := range []string{winner, loser, other} {
				seedMemory(t, s, id, fact(fmt.Sprintf("사실 %d", i), fmt.Sprintf("%d번 글", i), ""))
			}
			last := func() string {
				heads := headsOf(t, s)
				return heads[len(heads)-1].ID
			}
			c.t = c.t.Add(time.Hour)
			bad := changeBy(t, s, bodyEdit(other, "고친 글"))
			c.t = c.t.Add(time.Hour)
			if _, err := s.SupersedeAs(loser, winner, "새것", ai); err != nil {
				t.Fatal(err)
			}
			replaced := last()
			c.t = c.t.Add(time.Hour)
			if _, _, err := s.Link(LinkInput{From: winner, To: other, Origin: LinkOriginAI, Who: ai}); err != nil {
				t.Fatal(err)
			}
			linked := last()
			if _, err := s.DB().Exec(`UPDATE ledger SET `+broken+` WHERE id=?`, bad); err != nil {
				t.Fatal(err)
			}
			if got, err := s.LedgerReplacedBy(winner); err != nil || !slices.Equal(lineIDs(got), []string{replaced}) {
				t.Errorf("대체: %v %v", lineIDs(got), err)
			}
			if got, err := s.LedgerLinking([]string{winner}); err != nil || !slices.Equal(lineIDs(got), []string{linked}) {
				t.Errorf("연결: %v %v", lineIDs(got), err)
			}
		})
	}
}

// schema 8 전에 연결 제안을 받아들인 줄은 만든 연결을 before.link 하나에만 적는다: links만 보면 그 줄이 빠진다.
func TestLedgerReadLinking_links가_없는_연결_제안의_줄도_준다(t *testing.T) {
	s, _ := newTestStore(t)
	a, b := "m-0000000000a1", "m-0000000000a2"
	seedMemory(t, s, a, fact("하나", "하나의 글", ""))
	seedMemory(t, s, b, fact("둘", "둘의 글", ""))
	p, err := s.Propose(ProposalInput{Kind: ProposalLink, Title: "잇기", MemoryIDs: []string{a, b}, Payload: Payload{Note: "함께 본다"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Decide(DecideInput{ID: p.ID, Decision: "approve"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE ledger SET before=json_remove(before,'$.links') WHERE id=?`, res.LedgerID); err != nil {
		t.Fatal(err)
	}
	got, err := s.LedgerLinking([]string{a})
	if err != nil || !slices.Equal(lineIDs(got), []string{res.LedgerID}) {
		t.Fatalf("%v %v, 바라는 줄 %s", lineIDs(got), err, res.LedgerID)
	}
	if got[0].Before.Link == "" || len(got[0].Before.Links) != 0 {
		t.Fatalf("바탕: 줄이 link만 적지 않는다: %+v", got[0].Before)
	}
}

// 줄마다 버전 이력이나 연결을 다시 훑으면 기억과 변경이 함께 늘 때 화면이 열리지 않는다: 찾을 것은 한 번만 읽어 둔다.
func TestLedgerRead_줄마다_다른_표를_다시_읽지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	for name, cond := range map[string]string{"LedgerReplacedBy": replacedByCond, "LedgerLinking": linkingCond} {
		rows, err := s.DB().Query(`EXPLAIN QUERY PLAN SELECT `+ledgerCols+` FROM ledger WHERE `+cond+` ORDER BY rowid DESC`, `["`+oldID+`"]`, oldID)
		if err != nil {
			t.Fatal(name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil || len(plan) == 0 {
			t.Fatal(name, plan, err)
		}
		rows.Close()
		if got := strings.Join(plan, "\n"); strings.Contains(got, "CORRELATED") {
			t.Errorf("%s의 질의 계획:\n%s", name, got)
		}
	}
}

func TestLedgerReadChanges_완전히_지운_기억은_남긴_버전이_없고_되돌릴_수_없다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("지울 기억", "지울 글", ""))
	seedMemory(t, s, cID, fact("남는 기억", "남는 글", ""))
	gone := changeBy(t, s, bodyEdit(oldID, "지울 고친 글"))
	kept := changeBy(t, s, bodyEdit(cID, "남는 고친 글"))
	if _, err := s.Forget(ForgetInput{IDs: []string{oldID}, Who: Who{Actor: ActorUser}}); err != nil {
		t.Fatal(err)
	}
	got := changesOf(t, s, gone, kept)
	if _, ok := got[0].After[oldID]; ok || !errors.Is(got[0].Stuck, ErrLedgerForgotten) {
		t.Errorf("%+v %v", got[0].After, got[0].Stuck)
	}
	if got[1].After[cID].Body != "남는 고친 글" || got[1].Stuck != nil {
		t.Errorf("%+v %v", got[1].After, got[1].Stuck)
	}
}

func TestLedgerReadChanges_다른_저장소로_옮긴_기억과_파일을_바꾼_줄은_되돌릴_수_없다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("옮길 기억", "옮길 글", ""))
	seedMemory(t, s, cID, fact("기억", "글", ""))
	moved := changeBy(t, s, bodyEdit(oldID, "옮길 고친 글"))
	file := changeBy(t, s, bodyEdit(cID, "고친 글"))
	setLedger(t, s, `before=json_set(before,'$.file',json('{"path":"AGENTS.md"}'))`, file)
	pos, err := s.Clock()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.MoveOut([]string{oldID}, pos.Seq); err != nil || len(out.Moved) != 1 {
		t.Fatal(out, err)
	}
	got := changesOf(t, s, moved, file)
	if !errors.Is(got[0].Stuck, ErrLedgerMoved) || len(got[0].After) != 0 {
		t.Errorf("옮긴 것 %v %+v", got[0].Stuck, got[0].After)
	}
	if !errors.Is(got[1].Stuck, ErrNotRevertable) {
		t.Errorf("파일 줄 %v", got[1].Stuck)
	}
}

func TestLedgerRead_쓴_이와_세션이_빈_옛_기록도_준다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	var made string
	create := changeBy(t, s, func(s *Store) error {
		m, _, err := s.SaveWith(lateSave("새 기억", "새 글", ""))
		made = m.ID
		return err
	})
	edit := changeBy(t, s, bodyEdit(oldID, "고친 글"))
	for _, id := range []string{create, edit} {
		setLedger(t, s, `actor='', channel='', session='', host='', notes='', before=json_remove(before,'$.after')`, id)
	}
	heads := headsOf(t, s)
	last := heads[len(heads)-1]
	if last.ID != edit || last.Actor != "" || last.Channel != "" || last.Session != "" || last.Op != "" {
		t.Errorf("%+v", last)
	}
	// 바꾼 뒤의 버전을 적지 않은 줄은 바로 다음 버전을 남긴 것이다
	got := changesOf(t, s, create, edit)
	if got[0].After[made].Body != "새 글" || got[1].After[oldID].Body != "고친 글" {
		t.Errorf("%+v %+v", got[0].After, got[1].After)
	}
}

func TestLedgerReadChanges_서버로_옮길_때_생긴_연결과_핵심은_Imported다(t *testing.T) {
	s, _ := newTestStore(t)
	reason := ImportReason("dev:d-1")
	who := Who{Actor: ActorUser, Connection: DeviceConnection("d-1")}
	for _, id := range []string{oldID, cID} {
		m := Memory{ID: id, Kind: KindRule, Scope: ScopeGlobal, State: StateCurrent, Title: "옮긴 " + id, Body: "글", Version: 1}
		if res, err := s.ImportWith(m, reason, false); err != nil || res.Status != ImportDone {
			t.Fatal(res, err)
		}
	}
	pinned := changeBy(t, s, func(s *Store) error { _, _, err := s.SetPin(oldID, true, who); return err })
	linked := changeBy(t, s, func(s *Store) error {
		_, _, err := s.Link(LinkInput{From: oldID, To: cID, Origin: LinkOriginAI, OriginRef: reason, Who: who})
		return err
	})
	// 옮긴 뒤에 한 것은 아니다
	changeBy(t, s, bodyEdit(cID, "고친 글"))
	later := changeBy(t, s, func(s *Store) error { _, _, err := s.SetPin(cID, true, who); return err })
	unpinned := changeBy(t, s, func(s *Store) error { _, _, err := s.SetPin(oldID, false, who); return err })

	own := changeBy(t, s, func(s *Store) error { _, err := s.Unlink(oldID, cID, LinkOriginAI, "", ai); return err })
	again := changeBy(t, s, func(s *Store) error {
		_, _, err := s.Link(LinkInput{From: oldID, To: cID, Origin: LinkOriginAI, OriginRef: "s-1", Who: ai})
		return err
	})

	got := changesOf(t, s, pinned, linked, later, unpinned, own, again)
	var imported []bool
	for _, c := range got {
		imported = append(imported, c.Imported)
	}
	if want := []bool{true, true, false, false, false, false}; !slices.Equal(imported, want) {
		t.Errorf("%v, 바라는 것 %v", imported, want)
	}
}

// 옮겨 오기(server/import.go)는 넣고 곧바로 같은 연결로 핵심에 올린다. 그 뒤에 사람이 처음 올린 것은 아니다.
func TestLedgerReadChanges_옮긴_뒤에_따로_올린_핵심은_Imported가_아니다(t *testing.T) {
	s, c := newTestStore(t)
	reason := ImportReason("dev:d-1")
	pin := func(id, device string, after time.Duration) string {
		t.Helper()
		m := Memory{ID: id, Kind: KindRule, Scope: ScopeGlobal, State: StateCurrent, Title: "옮긴 " + id, Body: "글", Version: 1}
		if res, err := s.ImportWith(m, reason, false); err != nil || res.Status != ImportDone {
			t.Fatal(res, err)
		}
		c.t = c.t.Add(after)
		who := Who{Actor: ActorUser, Connection: DeviceConnection(device)}
		return changeBy(t, s, func(s *Store) error { _, _, err := s.SetPin(id, true, who); return err })
	}
	for name, x := range map[string]struct {
		id, device string
		after      time.Duration
		want       bool
	}{
		"옮길 때":       {oldID, "d-1", time.Second, true},
		"1분 안":       {cID, "d-1", time.Minute, true},
		"하루 뒤":       {bID, "d-1", 24 * time.Hour, false},
		"바로 뒤 다른 연결": {"m-00000000000d", "d-2", time.Second, false},
	} {
		if got := changeOfLine(t, s, pin(x.id, x.device, x.after)).Imported; got != x.want {
			t.Errorf("%s: Imported %v", name, got)
		}
	}
}

// 끊겨 있던 컴퓨터가 세션을 되돌릴 때의 바탕: 세션 s-1이 두 기억을 세 번 고쳤다.
func lateSession(t *testing.T, s *Store) []string {
	t.Helper()
	in := func(run UpdateInput) func(*Store) error {
		run.Who = Who{Actor: ActorAI, Session: "s-1"}
		return func(s *Store) error { _, _, err := s.UpdateWith(run); return err }
	}
	seedMemory(t, s, oldID, fact("하나", "하나의 처음", "주제 하나"))
	seedMemory(t, s, cID, fact("둘", "둘의 처음", "주제 둘"))
	one, two, moved, taken := "하나의 고침", "둘의 고침", "주제 셋", "주제 하나"
	ids := []string{"l-2222000000b1", "l-2222000000b2", "l-2222000000b3"}
	alreadyDone(t, s, ids[0], "", in(UpdateInput{ID: oldID, Body: &one, Link: []LinkTo{{ID: cID}}}))
	alreadyDone(t, s, ids[1], "", in(UpdateInput{ID: oldID, Topic: &moved}))
	alreadyDone(t, s, ids[2], "", in(UpdateInput{ID: cID, Body: &two, Topic: &taken}))
	return ids
}

// oneBlock은 first가 서로를 With로 가리키는 한 덩어리인지 본다.
func oneBlock(t *testing.T, standings map[string]ChangeStanding, first []string) {
	t.Helper()
	for _, id := range first {
		want := slices.DeleteFunc(slices.Clone(first), func(x string) bool { return x == id })
		if got := standings[id].With; !slices.Equal(got, want) {
			t.Errorf("%s의 With %q, 바라는 것 %q", id, got, want)
		}
	}
}

func allStuck(t *testing.T, s *Store, why error, ids ...string) {
	t.Helper()
	for _, c := range changesOf(t, s, ids...) {
		if !errors.Is(c.Stuck, why) {
			t.Errorf("%s: %v, 바라는 것 %v", c.ID, c.Stuck, why)
		}
	}
}

func TestLedgerRead_갈라진_늦은_세션_되돌리기는_한_덩어리다(t *testing.T) {
	for _, order := range orders(1, 1) {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			s, c := newTestStore(t)
			first := lateSession(t, s)
			c.t = c.t.Add(time.Hour)
			w := goOffline(t, s, c, 2)
			w.pcs[0].writes(h12, "", []string{oldID, cID}, revertingSession("s-1"))
			w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
			c.t = c.t.Add(24 * time.Hour)
			for _, pc := range order {
				w.mustSend(w.pcs[pc].waiting[0])
			}
			standings := Standings(headsOf(t, s))
			oneBlock(t, standings, first)
			for _, id := range first {
				st := standings[id]
				if st.Live || st.Last.RevertOf != id || st.Last.Op == "" {
					t.Errorf("%s %+v", id, st)
				}
				change := changesOf(t, s, id, st.Last.ID)
				if change[0].Stuck != nil || change[1].Stuck != nil {
					t.Errorf("%s: %v %v", id, change[0].Stuck, change[1].Stuck)
				}
			}
		})
	}
}

func TestLedgerRead_덩어리는_다시_적용하고_되돌려도_그대로고_일부만_움직였으면_되돌릴_수_없다(t *testing.T) {
	s, c := newTestStore(t)
	first := lateSession(t, s)
	c.t = c.t.Add(time.Hour)
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h10, "", []string{oldID, cID}, revertingSession("s-1"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(undo)

	// 끝줄을 새것부터 하나씩 되돌리면 모두 뒤집힌다
	flip := func(live bool) {
		t.Helper()
		heads := headsOf(t, s)
		standings := Standings(heads)
		// 뒤의 변경이 앞의 것을 막지 않게, 끝줄이 나중에 적힌 것부터 되돌린다
		wrote := func(id string) int {
			return slices.IndexFunc(heads, func(h LedgerHead) bool { return h.ID == standings[id].Last.ID })
		}
		newest := slices.SortedFunc(slices.Values(first), func(a, b string) int { return wrote(b) - wrote(a) })
		for i, id := range newest {
			c.t = c.t.Add(time.Minute)
			if _, err := s.Revert(standings[id].Last.ID, ai); err != nil {
				t.Fatal(err)
			}
			now := Standings(headsOf(t, s))
			oneBlock(t, now, first)
			if now[id].Live != live {
				t.Fatalf("%s의 Live %v", id, now[id].Live)
			}
			if i < len(newest)-1 {
				allStuck(t, s, ErrMovesTogether, first...)
				allStuck(t, s, ErrNotRevertable, now[first[0]].Last.ID)
			}
		}
		for _, change := range changesOf(t, s, first...) {
			if change.Stuck != nil {
				t.Errorf("%s: %v", change.ID, change.Stuck)
			}
		}
	}
	flip(true)
	flip(false)
}

func TestLedgerRead_제_것을_고치고_앞_세션을_되돌린_세션의_늦은_되돌리기는_되돌릴_수_없다(t *testing.T) {
	for _, order := range orders(1, 1) {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("하나", "하나의 처음", ""))
			seedMemory(t, s, cID, fact("둘", "둘의 처음", ""))
			in := func(session, id, body string) func(*Store) error {
				return updateAs(UpdateInput{ID: id, Body: &body, Who: Who{Actor: ActorAI, Session: session}})
			}
			const before, own = "l-2222000000c1", "l-2222000000c2"
			alreadyDone(t, s, before, "", in("s-0", cID, "앞 세션의 고침"))
			alreadyDone(t, s, own, "", in("s-1", oldID, "제 고침"))
			alreadyDone(t, s, "l-2222000000c3", "", func(s *Store) error {
				_, err := s.Revert(before, Who{Actor: ActorAI, Session: "s-1"})
				return err
			})
			c.t = c.t.Add(time.Hour)
			w := goOffline(t, s, c, 2)
			w.pcs[0].writes(h12, "", []string{oldID, cID}, revertingSession("s-1"))
			w.pcs[1].writes(h11, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
			c.t = c.t.Add(24 * time.Hour)
			for _, pc := range order {
				w.mustSend(w.pcs[pc].waiting[0])
			}
			standings := Standings(headsOf(t, s))
			oneBlock(t, standings, []string{before, own})
			if !standings[before].Live || standings[own].Live {
				t.Fatalf("Live %v %v", standings[before].Live, standings[own].Live)
			}
			allStuck(t, s, ErrMovesTogether, before, own, standings[before].Last.ID, standings[own].Last.ID)
		})
	}
}

func TestLedgerRead_덩어리의_하나가_완전히_지워졌으면_모두_되돌릴_수_없다(t *testing.T) {
	s, c := newTestStore(t)
	first := lateSession(t, s)
	c.t = c.t.Add(time.Hour)
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h10, "", []string{oldID, cID}, revertingSession("s-1"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(undo)
	if _, err := s.Forget(ForgetInput{IDs: []string{cID}, Who: Who{Actor: ActorUser}}); err != nil {
		t.Fatal(err)
	}
	// 지운 기억을 고친 줄은 그 까닭이고, 가리키지 않는 줄도 함께 움직이는 것이라 되돌릴 수 없다
	allStuck(t, s, ErrLedgerForgotten, first[2])
	allStuck(t, s, ErrMovesTogether, first[1])
}

// 이미 되돌린 것을 늦게 온 쓰기가 또 되돌리면 RevertOf가 빈 되돌리기 줄이 남는다(late_revert.go).
func TestLedgerRead_가리키는_줄이_없는_되돌리기는_첫_변경이고_되돌릴_수_없다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	edit := changeBy(t, s, bodyEdit(oldID, "고친 글"))
	c.t = c.t.Add(time.Hour)
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(edit))
	c.t = c.t.Add(time.Hour)
	if _, err := s.Revert(edit, ai); err != nil {
		t.Fatal(err)
	}
	changeBy(t, s, bodyEdit(oldID, "또 고친 글"))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(undo)
	heads := headsOf(t, s)
	blank := heads[len(heads)-1]
	if blank.Kind != ChangeRevert || blank.RevertOf != "" {
		t.Fatalf("바탕이 되는 줄이 아니다: %+v", blank)
	}
	st := Standings(heads)[blank.ID]
	if !st.Live || st.Last != blank || len(st.With) != 0 {
		t.Errorf("%+v", st)
	}
	allStuck(t, s, ErrNotRevertable, blank.ID)
}

// 끊긴 컴퓨터가 고침의 되돌리기를 적어 둔 사이 여기서 되돌리고 다시 적용하면, 도착한 쓰기의 줄은 RevertOf 없이 글을 바꾼다.
func TestLedgerRead_가리키는_줄이_없어도_글을_바꾼_되돌리기는_되돌릴_수_있다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	edit := changeBy(t, s, bodyEdit(oldID, "고친 글"))
	c.t = c.t.Add(time.Hour)
	w := goOffline(t, s, c, 1)
	undo := w.pcs[0].writes(h10, "", []string{oldID}, reverting(edit))
	c.t = c.t.Add(time.Hour)
	back := changeBy(t, s, reverting(edit))
	changeBy(t, s, reverting(back))
	c.t = c.t.Add(24 * time.Hour)
	w.mustSend(undo)
	bodyIs(oldID, "바탕")(t, s)
	heads := headsOf(t, s)
	blank := heads[len(heads)-1]
	if blank.Kind != ChangeRevert || blank.RevertOf != "" {
		t.Fatalf("바탕이 되는 줄이 아니다: %+v", blank)
	}
	standings := Standings(heads)
	if !standings[edit].Live || !standings[blank.ID].Live {
		t.Errorf("Live %v %v", standings[edit].Live, standings[blank.ID].Live)
	}
	if got := changeOfLine(t, s, blank.ID); got.Stuck != nil {
		t.Errorf("%v", got.Stuck)
	}
	if _, err := s.Revert(blank.ID, ai); err != nil {
		t.Fatal(err)
	}
	bodyIs(oldID, "고친 글")(t, s)
}

func TestLedgerRead_끝줄은_괜찮아도_첫_줄을_되돌릴_수_없으면_막는다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	edit := changeBy(t, s, bodyEdit(oldID, "고친 글"))
	undo := changeBy(t, s, reverting(edit))
	setLedger(t, s, `before=json_set(before,'$.file',json('{"path":"AGENTS.md"}'))`, edit)
	allStuck(t, s, ErrNotRevertable, edit, undo)
}

// 이미 쌓인 기록과 같은 글자여야 옮겨 온 것을 알아본다.
func TestImportReason_까닭의_글자는_그대로다(t *testing.T) {
	if got := ImportReason("dev:d-1"); got != "import: dev:d-1" {
		t.Errorf("%q", got)
	}
}

func TestStandings_두_늦은_쓰기에_걸친_사슬은_세_변경을_한_덩어리로_잇는다(t *testing.T) {
	// 사슬 a는 쓰기 x와 y의 되돌리기를 모두 가진다. b와 c는 a보다 먼저 적혔다.
	heads := []LedgerHead{{ID: "b"}, {ID: "c"}, {ID: "a"},
		{ID: "b1", RevertOf: "b", Op: "x"}, {ID: "a1", RevertOf: "a", Op: "x"},
		{ID: "c1", RevertOf: "c", Op: "y"}, {ID: "a2", RevertOf: "a1", Op: "y"}}
	got := Standings(heads)
	oneBlock(t, got, []string{"b", "c", "a"})
	if got["a"].Last.ID != "a2" || !got["a"].Live || got["b"].Live {
		t.Errorf("%+v %+v", got["a"], got["b"])
	}
}

// 쓰기 트랜잭션 안에서 부르므로 덩어리가 커도 한 줄에 드는 일은 같아야 한다. 시간 대신 할당 수를 잰다: 8배 덩어리에서 제곱이면 64배가 된다.
func TestLedgerRead_덩어리를_판정하는_일은_덩어리_크기에_비례한다(t *testing.T) {
	cost := func(size int) float64 {
		s, _ := newTestStore(t)
		seedMemory(t, s, oldID, fact("기억", "바탕", ""))
		var ids []string
		for i := range size {
			first, undo := fmt.Sprintf("l-%012x", 2*i+1), fmt.Sprintf("l-%012x", 2*i+2)
			for _, e := range []LedgerEntry{{ID: first}, {ID: undo, RevertOf: first, Notes: map[string]any{NoteOp: "l-00000000ffff"}}} {
				e.ProposalKind, e.TargetKind, e.Targets = ChangeUpdate, TargetMemory, []string{oldID}
				if err := insertLedgerTx(s.db, e); err != nil {
					t.Fatal(err)
				}
			}
			ids = append(ids, first, undo)
		}
		heads := headsOf(t, s)
		return testing.AllocsPerRun(1, func() {
			stuck, err := blockStuck(s.db, heads, ids)
			if err != nil || len(stuck) != len(ids) || stuck[ids[0]] != nil {
				t.Fatal(len(stuck), stuck[ids[0]], err)
			}
		})
	}
	if small, big := cost(50), cost(400); big > 16*small {
		t.Errorf("덩어리 50에 %.0f번, 400에 %.0f번", small, big)
	}
}

func TestLedgerRead_읽기만_하게_연_저장소에서도_된다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "바탕", ""))
	edit := changeBy(t, s, bodyEdit(oldID, "고친 글"))
	for name, open := range map[string]func(string) (*Store, SchemaInfo, error){"ReadOnly": OpenReadOnly, "Read": OpenRead} {
		t.Run(name, func(t *testing.T) {
			r, _, err := open(s.path)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if heads := headsOf(t, r); len(heads) != 2 {
				t.Errorf("%d줄", len(heads))
			}
			if got := changeOfLine(t, r, edit); got.After[oldID].Body != "고친 글" || got.Stuck != nil {
				t.Errorf("%+v %v", got.After, got.Stuck)
			}
			if about, err := r.LedgerAbout(oldID); err != nil || len(about) != 2 {
				t.Errorf("%d %v", len(about), err)
			}
		})
	}
}

func TestLedgerReadChanges_남긴_버전의_까닭을_싣고_완전히_지운_기억의_것은_뺀다(t *testing.T) {
	s, _ := newTestStore(t)
	m, err := s.Save(SaveInput{Kind: KindFact, Title: "서버 주소", Body: "시험 서버", Scope: ScopeGlobal,
		Source: Source{Kind: SourceQuote, Excerpt: "시험 서버"}})
	if err != nil {
		t.Fatal(err)
	}
	line := changeBy(t, s, func(s *Store) error { _, err := s.SetState(m.ID, StateRemoved, "서버를 없앴다"); return err })
	if got := changeOfLine(t, s, line).Reasons; len(got) != 1 || got[m.ID] != "서버를 없앴다" {
		t.Errorf("%q", got)
	}
	if _, err := s.Forget(ForgetInput{IDs: []string{m.ID}, Who: Who{Actor: ActorUser}}); err != nil {
		t.Fatal(err)
	}
	if got := changeOfLine(t, s, line).Reasons; len(got) != 0 {
		t.Errorf("완전히 지운 기억의 까닭 %q", got)
	}
}

// 저장소가 치우며 스스로 적은 까닭은 비우고, 배우는 정리의 것은 AI가 적은 말만 남긴다.
func TestLearnRemoveNote_사람이나_AI가_적은_말만_남긴다(t *testing.T) {
	for in, want := range map[string]string{
		learnRemoveHead + learnBasis("run-1", "안 쓰는 규칙"): "안 쓰는 규칙",
		learnRemoveHead + learnBasis("run-1", "두 줄\n까닭"): "두 줄\n까닭",
		learnRemoveHead + learnBasis("run-1", ""):        "",
		proposalApprovedHead + "p-0123456789ab: 낡은 기억":   "",
		revertReasonHead + "l-0123456789ab":              "",
		JournalReason + ": s-1":                          "",
		"서버를 없앴다":                                        "서버를 없앴다",
		"되돌림 절차가 바뀌었다":                                   "되돌림 절차가 바뀌었다",
		"제안 승인 없이 쓰던 것":                                  "제안 승인 없이 쓰던 것",
		"":                                               "",
	} {
		if got := RemovalNote(in); got != want {
			t.Errorf("%q → %q, 바라는 것 %q", in, got, want)
		}
	}
}

// 목록을 읽는 사이 기억이 완전히 지워지면 그 버전이 없다.
func TestLedgerReadChanges_읽는_사이_지워진_버전의_까닭은_건너뛴다(t *testing.T) {
	s, _ := newTestStore(t)
	got, err := leftVersionsOf(s.DB(), []LedgerEntry{{Before: LedgerBefore{After: map[string]int{"m-000000000000": 1}}}})
	if err != nil || len(got) != 0 {
		t.Errorf("%v %v", got, err)
	}
}
