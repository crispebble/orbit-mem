package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// 서버에 이어진 컴퓨터의 정리 재료. 사본은 DB 하나(far)로 흉내 낸다.

// material은 사본을 둔 컴퓨터의 새 정리 하나의 1쪽이다. settled는 앞당기기에서 지운 표시다.
func (x *learnSpace) material(change func(*LearnOptions)) (LearnTicket, LearnMaterial, []string) {
	x.t.Helper()
	o := x.options()
	o.Space = x.far
	var settled []string
	o.Settled = func(ids []string) { settled = append(settled, ids...) }
	if change != nil {
		change(&o)
	}
	recentSessions(x.t, x.s, NewID("r"), LearnMinSessions)
	tk, err := x.s.LearnAcquireEarly(learnHost)
	must(x.t, err)
	m := mustMaterial(x.t, x.s, tk, o)
	return tk, m, settled
}

func (x *learnSpace) done(tk LearnTicket) {
	x.t.Helper()
	mustDone(x.t, x.s, tk)
	x.c.t = x.c.t.Add(25 * time.Hour)
}

func (x *learnSpace) early(ids ...string) bool {
	o := x.options()
	o.Space, o.Early = x.far, ids
	return x.s.LearnEarly(o)
}

func splitIDs(m LearnMaterial) (out []string) {
	for _, sp := range m.Splits {
		out = append(out, sp.Split)
	}
	return out
}

// manySplits는 서로 다른 기억 n개에 갈라짐을 하나씩 만들고 표시의 id를 준다.
func manySplits(t *testing.T, s *Store, n int) (marks []string) {
	t.Helper()
	for i := range n {
		id := fmt.Sprintf("m-%012d", i+100)
		in := fact(fmt.Sprintf("서버 %d의 설정", i), "포트는 8080이다", "")
		at := s.Now()
		seedMemory(t, s, id, in)
		seen := map[string]Basis{id: {Content: ContentOf(mustGet(t, s, id)), At: at.UnixMilli()}}
		for k, body := range []string{"포트는 8080이다. 시간 제한은 30초다", "포트는 9090이다"} {
			mine := ContentOf(mustGet(t, s, id))
			mine.Body = body
			l := &Late{Op: fmt.Sprintf("l-33%02d%08d", i, k), Seen: seen, Mine: map[string]Content{id: mine}}
			when := at.Add(time.Duration(k+1) * time.Minute)
			must(t, asLate(s, l, when, when, bodyEdit(id, body)))
		}
		marks = append(marks, splitOf(t, s, id))
	}
	return marks
}

func dryPair(t *testing.T, s *Store, a, b string) (Memory, Memory) {
	t.Helper()
	pairCorpus(t, s)
	return pairMemory(t, s, ScopeGlobal, a, "pair-a"), pairMemory(t, s, ScopeGlobal, b, "pair-b")
}

func shownFor(t *testing.T, s *Store, part string) (n int) {
	t.Helper()
	must(t, s.db.QueryRow(`SELECT COUNT(*) FROM learn_shown WHERE instr(key, ?)>0`, part).Scan(&n))
	return n
}

func TestLearnSplits_갈라짐은_첫_쪽_맨_앞에_공통_글과_함께_온다(t *testing.T) {
	x := newLearnSpace(t)
	mark := splitWithin(t, x.far)
	tk, m, _ := x.material(nil)
	if len(m.Splits) != 1 {
		t.Fatalf("갈라짐 %+v", m.Splits)
	}
	sp := m.Splits[0]
	if sp.Split != mark || sp.MemoryID != oldID || sp.Base.Body != "포트는 8080이다" ||
		sp.Now.Body != "포트는 9090이다" || !strings.Contains(sp.Lost.Body, "30초") || sp.Lost.At == 0 || sp.Now.At == 0 {
		t.Errorf("갈라짐 %+v", sp)
	}
	raw := mustJSON(t, m)
	if strings.Index(raw, `"splits"`) > strings.Index(raw, `"sessions"`) {
		t.Errorf("세션보다 뒤에 있다: %s", raw)
	}
	again := mustMaterial(t, x.s, tk, LearnOptions{Space: x.far})
	if !slices.Equal(splitIDs(again), []string{mark}) {
		t.Errorf("다시 청한 첫 쪽 %v", splitIDs(again))
	}
}

// 어느 글의 값을 따를지는 정리가 때를 견줘 짐작하지 않고 재료가 말한다. 보고를 받을 때의 판단과 같아야 한다.
func TestLearnSplits_다른_기억에_밀린_글이_더_나중이면_재료가_말한다(t *testing.T) {
	for _, after := range []time.Duration{-time.Minute, time.Minute} {
		x := newLearnSpace(t)
		mark := splitAcross(t, x.far, x.c, after)
		_, m, _ := x.material(nil)
		if !slices.Equal(splitIDs(m), []string{mark}) || m.Splits[0].LostLater != (after > 0) {
			t.Errorf("%v 뒤에 쓴 글: %+v", after, m.Splits)
		}
	}
}

// 이어지지 않은 컴퓨터의 재료와 본 기록과 도는 때는 갈라짐 표시가 있어도 전과 같다: 새 칸도 새 줄도 없다.
func TestLearnSplits_서버에_이어지지_않은_컴퓨터의_재료와_때는_전과_같다(t *testing.T) {
	s, _ := newTestStore(t)
	mark := splitWithin(t, s)
	dryPair(t, s, pairTitleA, pairTitleB)
	var settled []string
	o := LearnOptions{Early: []string{mark}, Settled: func(ids []string) { settled = ids }}
	if s.LearnEarly(o) {
		t.Error("앞당긴다")
	}
	recentSessions(t, s, "few", LearnMinSessions-1)
	if _, err := s.LearnAcquire(learnHost); !errors.Is(err, ErrLearnNotDue) {
		t.Errorf("도는 때가 아닌데 %v", err)
	}
	recentSessions(t, s, "r", 1)
	tk, err := s.LearnAcquire(learnHost)
	must(t, err)
	m := mustMaterial(t, s, tk, o)
	var keys map[string]any
	must(t, json.Unmarshal([]byte(mustJSON(t, m)), &keys))
	want := []string{"duplicates", "more", "page", "runId", "runes", "sessions", "since", "topicless"}
	if got := slices.Sorted(maps.Keys(keys)); !slices.Equal(got, want) || len(settled) != 0 {
		t.Errorf("재료의 칸 %v, 뺀 것 %v", got, settled)
	}
	var other int
	must(t, s.db.QueryRow(`SELECT COUNT(*) FROM learn_shown WHERE substr(key,1,2) NOT IN ('p:','t:') COLLATE BINARY`).Scan(&other))
	if other != 0 {
		t.Errorf("새 꼴의 본 기록 %d줄", other)
	}
}

func TestLearnSplits_이_컴퓨터의_갈라짐도_이어진_컴퓨터의_재료에_온다(t *testing.T) {
	x := newLearnSpace(t)
	mine := splitWithin(t, x.s)
	_, m, _ := x.material(nil)
	if !slices.Equal(splitIDs(m), []string{mine}) {
		t.Errorf("갈라짐 %v", splitIDs(m))
	}
}

func TestLearnSplits_합칠_수_없는_갈라짐은_싣지도_앞당기지도_않고_앞당기기에서_뺀다(t *testing.T) {
	for name, make := range map[string]func(t *testing.T, far *Store) string{
		"공통 글을 찾지 못한다": func(t *testing.T, far *Store) string {
			mark := splitWithin(t, far)
			_, err := far.db.Exec(`UPDATE audit_flags SET note=json_set(note,'$.base',-1) WHERE id=?`, mark)
			must(t, err)
			return mark
		},
		"밀린 글이 웹의 것이다": func(t *testing.T, far *Store) string {
			return webSplit(t, far, Source{Kind: SourceWork}, true, fromWeb)
		},
		"지금 글도 밀린 글도 웹의 것이다": func(t *testing.T, far *Store) string {
			return webSplit(t, far, fromWeb, false)
		},
		"사람이 합친 것을 되돌렸다": func(t *testing.T, far *Store) string {
			mark := splitWithin(t, far)
			got, _ := applyLearn(t, far, learnRoomy(), LearnItem{Kind: LearnResolve, MemoryID: oldID, Split: mark, Keep: true})
			mustRevert(t, far, got[0].LedgerIDs[0], aiIn("s-1"))
			_, err := far.db.Exec(`UPDATE audit_flags SET resolved_at=0, resolution='' WHERE id=?`, mark)
			must(t, err)
			return mark
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := newLearnSpace(t)
			mark := make(t, x.far)
			if x.early(mark) {
				t.Error("앞당긴다")
			}
			_, m, settled := x.material(func(o *LearnOptions) { o.Early = []string{mark} })
			if len(m.Splits) != 0 || !slices.Equal(settled, []string{mark}) {
				t.Errorf("갈라짐 %v, 뺀 것 %v", splitIDs(m), settled)
			}
		})
	}
}

func TestLearnSplits_공통_글이_처음부터_없던_갈라짐은_싣는다(t *testing.T) {
	x := newLearnSpace(t)
	mark := splitWithin(t, x.far)
	_, err := x.far.db.Exec(`UPDATE audit_flags SET note=json_set(note,'$.base',0) WHERE id=?`, mark)
	must(t, err)
	_, m, _ := x.material(nil)
	if !slices.Equal(splitIDs(m), []string{mark}) || m.Splits[0].Base != (OtherText{}) {
		t.Errorf("갈라짐 %+v", m.Splits)
	}
}

// 아직 받지 않은 표시는 앞당기기에 남는다.
func TestLearnSplits_사본에_없는_표시는_앞당기지_않고_남긴다(t *testing.T) {
	x := newLearnSpace(t)
	if x.early("f-0123456789ab") {
		t.Error("앞당긴다")
	}
	_, _, settled := x.material(func(o *LearnOptions) { o.Early = []string{"f-0123456789ab"} })
	if len(settled) != 0 {
		t.Errorf("뺀 것 %v", settled)
	}
}

func TestLearnSplits_같은_갈라짐은_세_번까지만_나온다(t *testing.T) {
	x := newLearnSpace(t)
	mark := splitWithin(t, x.far)
	for i := range 3 {
		if !x.early(mark) {
			t.Fatalf("%d번째 전에 앞당기지 않는다", i+1)
		}
		tk, m, settled := x.material(func(o *LearnOptions) { o.Early = []string{mark} })
		if !slices.Equal(splitIDs(m), []string{mark}) || !slices.Equal(settled, []string{mark}) {
			t.Fatalf("%d번째: 갈라짐 %v, 뺀 것 %v", i+1, splitIDs(m), settled)
		}
		x.done(tk)
	}
	if x.early(mark) {
		t.Error("네 번째를 앞당긴다")
	}
	if _, m, _ := x.material(nil); len(m.Splits) != 0 {
		t.Errorf("네 번째에 실었다 %v", splitIDs(m))
	}
}

// 끝내지 않은 정리도 센다: 에이전트는 그 글을 이미 받았다.
func TestLearnSplits_끝내지_않은_정리가_실은_것도_센다(t *testing.T) {
	x := newLearnSpace(t)
	splitWithin(t, x.far)
	for range 3 {
		x.material(nil)
		x.c.t = x.c.t.Add(25 * time.Hour)
	}
	if _, m, _ := x.material(nil); len(m.Splits) != 0 {
		t.Errorf("네 번째에 실었다 %v", splitIDs(m))
	}
}

func TestLearnSplits_셋까지_싣고_앞당긴_것이_먼저이며_남은_것은_다음에_온다(t *testing.T) {
	x := newLearnSpace(t)
	marks := manySplits(t, x.far, 4)
	// 앞당기지 않았을 때 빠지는 것을 앞당긴다.
	o := x.options()
	o.Space = x.far
	all, err := x.s.learnSplitCandidates(o, false)
	must(t, err)
	last := []string{all[len(all)-1].Split}
	tk, m, settled := x.material(func(o *LearnOptions) { o.Early = last })
	if len(m.Splits) != 3 || m.Splits[0].Split != last[0] {
		t.Fatalf("실은 것 %v, 만든 것 %v", splitIDs(m), marks)
	}
	if !slices.Equal(settled, last) {
		t.Errorf("뺀 것 %v", settled)
	}
	x.done(tk)
	for _, id := range marks {
		if !slices.Contains(splitIDs(m), id) && !x.early(id) {
			t.Errorf("싣지 못한 %s를 앞당기지 않는다", id)
		}
	}
}

func TestLearnSplits_재료가_가득_차도_갈라짐이_남고_잘린_것은_세지_않는다(t *testing.T) {
	x := newLearnSpace(t)
	marks := manySplits(t, x.far, 3)
	aiMemories(t, x.far, "주제 없는 서버 기억", 20)
	tk, m, settled := x.material(func(o *LearnOptions) { o.Early, o.MaxRunes = marks, 1500 })
	if len(m.Splits) == 0 || len(m.Splits) == 3 {
		t.Fatalf("실은 것 %d개: 일부만 들어가는 한도여야 시험이 된다 (%d룬)", len(m.Splits), m.Runes)
	}
	if !slices.Equal(settled, splitIDs(m)) {
		t.Errorf("뺀 것 %v, 실은 것 %v", settled, splitIDs(m))
	}
	x.done(tk)
	if n := shownFor(t, x.s, "s:"); n != len(m.Splits) {
		t.Errorf("센 것 %d, 실은 것 %d", n, len(m.Splits))
	}
}

// 한 쪽에 담을 수 없는 갈라짐이 앞당기기에 남으면 세션을 열 때마다 정리가 돈다.
func TestLearnSplits_한_쪽에_담을_수_없는_갈라짐은_앞당기기에서_뺀다(t *testing.T) {
	x := newLearnSpace(t)
	mark := splitWithin(t, x.far)
	_, m, settled := x.material(func(o *LearnOptions) { o.Early, o.MaxRunes = []string{mark}, 200 })
	if len(m.Splits) != 0 || !slices.Equal(settled, []string{mark}) {
		t.Errorf("갈라짐 %v, 뺀 것 %v", splitIDs(m), settled)
	}
}

func TestLearnSplits_읽기_전용이면_사본의_것은_재료에_없다(t *testing.T) {
	x := newLearnSpace(t)
	mark := splitWithin(t, x.far)
	dryPair(t, x.far, pairTitleA, pairTitleB)
	o := x.options()
	o.Space, o.SpaceReadOnly, o.Early = x.far, true, []string{mark}
	if x.s.LearnEarly(o) {
		t.Error("앞당긴다")
	}
	_, m, _ := x.material(func(o *LearnOptions) { o.SpaceReadOnly = true })
	if len(m.Splits)+len(m.Duplicates)+len(m.Topicless) != 0 {
		t.Errorf("사본의 것이 있다 %s", mustJSON(t, m))
	}
}

func TestLearnSpaceLists_두_곳의_중복_후보와_주제_없는_기억을_섞고_곳을_걸친_짝은_없다(t *testing.T) {
	x := newLearnSpace(t)
	ma, mb := dryPair(t, x.s, pairTitleA, pairTitleB)
	// 같은 말이 다른 곳에도 있지만 곳을 걸친 짝은 합칠 수 없다.
	fa, fb := dryPair(t, x.far, pairTitleA, pairTitleB)
	var bareHere, bareThere []Memory
	for _, s := range []*Store{x.s, x.far} {
		in := aiLearns(KindLesson, "주제 없는 혼자인 기억", "")
		m, _ := mustSave(t, s, in)
		if s == x.s {
			bareHere = append(bareHere, m)
		} else {
			bareThere = append(bareThere, m)
		}
	}
	tk, m, _ := x.material(nil)
	want := []string{pairOf(ma, mb), pairOf(fa, fb)}
	got := pairKeys(m)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("짝 %v, 바라는 것 %v", got, want)
	}
	bare := topiclessIDs(m)
	if !slices.Contains(bare, bareHere[0].ID) || !slices.Contains(bare, bareThere[0].ID) {
		t.Errorf("주제 없는 기억 %v", bare)
	}
	again := mustMaterial(t, x.s, tk, LearnOptions{Space: x.far})
	if mustJSON(t, again.Duplicates) != mustJSON(t, m.Duplicates) || mustJSON(t, again.Topicless) != mustJSON(t, m.Topicless) {
		t.Errorf("다시 청한 목록이 다르다 %s / %s", mustJSON(t, again), mustJSON(t, m))
	}
	x.done(tk)
	if _, next, _ := x.material(nil); len(next.Duplicates) != 0 {
		t.Errorf("본 짝을 다시 보였다 %+v", next.Duplicates)
	}
	must(t, x.s.inTx(func(tx *sql.Tx) error { return forgetShownTx(tx, []string{fa.ID}) }))
	if n := shownFor(t, x.s, fa.ID); n != 0 {
		t.Errorf("지운 기억의 줄 %d개", n)
	}
}

// 다른 컴퓨터에서 지운 것은 이 컴퓨터의 지우기를 지나지 않는다.
func TestLearnSpaceLists_사본에서_없어진_기억의_본_기록은_다음_정리가_지운다(t *testing.T) {
	x := newLearnSpace(t)
	fa, _ := dryPair(t, x.far, pairTitleA, pairTitleB)
	tk, _, _ := x.material(nil)
	x.done(tk)
	if shownFor(t, x.s, fa.ID) == 0 {
		t.Fatal("본 기록이 없다")
	}
	_, err := x.far.db.Exec(`UPDATE memories SET state='removed' WHERE id=?`, fa.ID)
	must(t, err)
	x.material(nil)
	if n := shownFor(t, x.s, fa.ID); n != 0 {
		t.Errorf("없어진 기억의 줄 %d개", n)
	}
}

func TestLearnSpaceLists_한도는_두_곳을_합쳐_센다(t *testing.T) {
	x := newLearnSpace(t)
	aiMemories(t, x.s, "여기의 것", 20)
	aiMemories(t, x.far, "서버의 것", 20)
	_, m, _ := x.material(nil)
	if len(m.Topicless) != learnTopiclessLimit || len(m.Duplicates) > learnDuplicateLimit {
		t.Errorf("주제 없는 기억 %d, 짝 %d", len(m.Topicless), len(m.Duplicates))
	}
}

// 사본 원장의 때는 서버의 시계다. 이 컴퓨터의 때와 견줘 거르면 시계가 어긋난 만큼 방금 저장한 것이 빠진다.
func TestLearnSaved_서버의_시계가_어긋나도_방금_저장한_기억이_있다(t *testing.T) {
	for name, skew := range map[string]time.Duration{"서버가 5분 빠르다": 5 * time.Minute, "서버가 5분 늦다": -5 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			x := newLearnSpace(t)
			session := recentSessions(t, x.s, "talk", LearnMinSessions)[0]
			x.far.Now = func() time.Time { return x.c.now().Add(skew) }
			direct := x.saveThere(session, "바로 보낸 저장", "본문 하나")
			late := x.lateThere(session, "답을 못 받아 늦게 간 저장", x.far.Now())
			yesterday := x.lateThere(session, "어제 끊긴 채 저장", x.far.Now().Add(-24*time.Hour))
			got := x.savedOf(session)
			for _, id := range []string{direct, late, yesterday} {
				if !slices.Contains(got, id) {
					t.Errorf("저장한 기억 %v에 %s가 없다", got, id)
				}
			}
		})
	}
}

func TestLearnSaved_같은_제목으로_덮어쓴_저장도_있고_도구의_고침은_없다(t *testing.T) {
	x := newLearnSpace(t)
	session := recentSessions(t, x.s, "talk", LearnMinSessions)[0]
	rewritten := x.saveThere("other-1", "배포 절차", "옛 본문")
	confirmed := x.saveThere("other-2", "시험 절차", "같은 본문")
	replaced := x.saveThere("other-3", "낡은 절차", "낡은 본문")
	edited := x.saveThere("other-4", "고치기만 할 기억", "처음 본문")
	x.c.t = x.c.t.Add(time.Minute)
	x.saveThere(session, "배포 절차", "새 본문")
	x.saveThere(session, "시험 절차", "같은 본문", replaced)
	body := "고친 본문"
	_, _, err := x.far.UpdateWith(UpdateInput{ID: edited, Body: &body, Who: Who{Session: session, Host: learnHost, Actor: ActorAI}})
	must(t, err)
	got := x.savedOf(session)
	if !slices.Contains(got, rewritten) || !slices.Contains(got, confirmed) || slices.Contains(got, edited) || slices.Contains(got, replaced) {
		t.Errorf("저장한 기억 %v: 덮어쓴 %s, 다시 확인한 %s, 고친 %s, 대체된 %s", got, rewritten, confirmed, edited, replaced)
	}
}

func (x *learnSpace) saveThere(session, title, body string, supersedes ...string) string {
	x.t.Helper()
	in := fact(title, body, "")
	in.Who, in.Supersedes = Who{Session: session + "/sub", Host: learnHost, Actor: ActorAI}, supersedes
	m, _, err := x.far.SaveWith(in)
	must(x.t, err)
	return m.ID
}

// 도구의 대체도 대체하는 저장과 같은 종류의 줄이다. 그 세션이 저장한 것은 대체된 옛 기억도, 남이 저장해 둔 새 기억도 아니다.
func TestLearnSaved_도구로_대체한_옛_기억은_없다(t *testing.T) {
	x := newLearnSpace(t)
	session := recentSessions(t, x.s, "talk", LearnMinSessions)[0]
	var old []string
	for _, title := range []string{"하나", "둘", "셋"} {
		old = append(old, x.saveThere("other-1", "낡은 절차 "+title, "낡은 본문"))
	}
	neu := x.saveThere("other-2", "남이 저장한 절차", "새 본문")
	x.c.t = x.c.t.Add(time.Minute)
	by := Who{Session: session, Host: learnHost, Actor: ActorAI}
	_, err := x.far.SupersedeAs(old[0], neu, "새 절차로 바꿈", by)
	must(t, err)
	quoted := by
	quoted.UserQuote = "새 절차로 하자" // 사용자의 말은 옛 기억의 출처로 붙는다
	_, err = x.far.SupersedeAs(old[1], neu, "", quoted)
	must(t, err)
	made := x.saveThere(session, "저장하며 대체한 절차", "본문", old[2])
	if got := x.savedOf(session); !slices.Equal(got, []string{made}) {
		t.Errorf("저장한 기억 %v, 바랐던 것 %s, 대체된 것 %v, 남의 것 %s", got, made, old, neu)
	}
}

// lateThere는 made에 쓴 늦은 저장이다. made는 서버의 시계다.
func (x *learnSpace) lateThere(session, title string, made time.Time) (id string) {
	x.t.Helper()
	in := fact(title, title+" 본문", "")
	in.Who = Who{Session: session + "/sub", Host: learnHost, Actor: ActorAI}
	must(x.t, asLate(x.far, &Late{Op: NewID("l-")}, made, x.far.Now(), func(s *Store) error {
		m, _, err := s.SaveWith(in)
		id = m.ID
		return err
	}))
	return id
}

// savedOf는 새 정리의 재료에서 session이 저장한 기억이다.
func (x *learnSpace) savedOf(session string) []string {
	x.t.Helper()
	tk, err := x.s.LearnAcquire(learnHost)
	must(x.t, err)
	o := x.options()
	o.Space = x.far
	m := mustMaterial(x.t, x.s, tk, o)
	i := slices.IndexFunc(m.Sessions, func(s LearnSession) bool { return s.Session == session })
	if i < 0 {
		x.t.Fatalf("세션이 없다 %+v", m.Sessions)
	}
	return m.Sessions[i].Saved
}

// 읽지 못한 표시가 있어도 다른 표시는 싣고, 무엇이 끝났는지 모르니 앞당기기는 지우지 않는다.
func TestLearnSplits_읽지_못한_표시가_있으면_나머지는_싣고_앞당기기를_지우지_않는다(t *testing.T) {
	for name, breaks := range map[string]string{
		"기억의 이력":   `UPDATE memory_versions SET at='x' WHERE memory_id=(SELECT memory_id FROM audit_flags WHERE id=?)`,
		"표시의 note": `UPDATE audit_flags SET note='{' WHERE id=?`,
		"표시의 때":    `UPDATE audit_flags SET at='x' WHERE id=?`,
		"원장의 줄":    `UPDATE ledger SET at='x' WHERE targets LIKE (SELECT '%'||memory_id||'%' FROM audit_flags WHERE id=?)`,
	} {
		t.Run(name, func(t *testing.T) {
			x := newLearnSpace(t)
			marks := manySplits(t, x.far, 3)
			// 새것부터 읽으니 가운데 것을 못 읽게 한다.
			_, err := x.far.db.Exec(breaks, marks[1])
			must(t, err)
			if !x.early(marks...) || x.early(marks[1]) {
				t.Error("읽을 수 있는 표시만 앞당겨야 한다")
			}
			_, m, settled := x.material(func(o *LearnOptions) { o.Early = marks })
			if got := splitIDs(m); len(got) != 2 || !slices.Contains(got, marks[0]) || !slices.Contains(got, marks[2]) || len(settled) != 0 {
				t.Errorf("실은 것 %v, 뺀 것 %v, 만든 것 %v", got, settled, marks)
			}
		})
	}
}

func TestLearnSplits_완전히_지운_서버_기억의_본_횟수는_다음_정리가_지운다(t *testing.T) {
	x := newLearnSpace(t)
	theirs := manySplits(t, x.far, 1)
	mine := splitWithin(t, x.s)
	tk, m, _ := x.material(nil)
	if len(m.Splits) != 2 {
		t.Fatalf("갈라짐 %v", splitIDs(m))
	}
	x.done(tk)
	for _, q := range []string{`DELETE FROM audit_flags WHERE id=?`, `DELETE FROM memories WHERE id=(SELECT 'm-000000000100' WHERE ?<>'')`} {
		_, err := x.far.db.Exec(q, theirs[0])
		must(t, err)
	}
	x.material(nil)
	if shownFor(t, x.s, theirs[0]) != 0 || shownFor(t, x.s, mine) != 1 {
		t.Errorf("지운 것 %d줄, 이 컴퓨터의 것 %d줄", shownFor(t, x.s, theirs[0]), shownFor(t, x.s, mine))
	}
}

// 서버로 가는 세션을 건너뛰던 컴퓨터가 올라온 뒤: 읽지 않고 쌓인 세션이 몇 번에 걸쳐 모두 나온다.
func TestLearnMaterial_읽지_않은_세션이_쌓여_있어도_몇_번에_걸쳐_모두_읽는다(t *testing.T) {
	x := newLearnSpace(t)
	ids := recentSessions(t, x.s, "backlog", 30)
	seen := map[string]bool{}
	runs, added := 0, false
	for ; runs < 30; runs++ {
		tk, err := x.s.LearnAcquire(learnHost)
		if err != nil {
			if added {
				break
			}
			// 남은 것이 도는 조건(5세션)에 못 미치면 새 세션이 쌓인 뒤의 정리가 읽는다.
			added = true
			ids = append(ids, recentSessions(t, x.s, "later", LearnMinSessions)...)
			continue
		}
		o := x.options()
		o.Space, o.MaxRunes, o.Pages = x.far, 3000, 1
		o.Digest = func(_, _ string, w LearnWindow) (LearnDigest, error) {
			return LearnDigest{Turns: []string{LearnTurnUser + strings.Repeat("말", 100)}, Through: w.Until, Readable: true, Spoke: true}, nil
		}
		for page := 1; ; page++ {
			o.Page = page
			m := mustMaterial(t, x.s, tk, o)
			for _, s := range m.Sessions {
				if seen[s.Session] {
					t.Errorf("두 번 읽었다 %s", s.Session)
				}
				seen[s.Session] = true
			}
			if !m.More {
				break
			}
		}
		x.done(tk)
	}
	if len(seen) != len(ids) || runs < 3 {
		t.Errorf("정리 %d번에 읽은 세션 %d, 쌓인 것 %d", runs, len(seen), len(ids))
	}
}

// 같은 쪽을 다시 청했을 때 글이 늘었으면 한도를 넘기지 않는다.
func TestLearnSplits_다시_청한_쪽은_늘어난_갈라짐이_한도를_넘기지_않는다(t *testing.T) {
	x := newLearnSpace(t)
	splitWithin(t, x.far)
	tk, m, _ := x.material(func(o *LearnOptions) { o.MaxRunes = 1500 })
	if len(m.Splits) != 1 {
		t.Fatalf("갈라짐 %+v", m.Splits)
	}
	_, err := x.far.db.Exec(`UPDATE memory_versions SET snapshot=json_set(snapshot,'$.body',?) WHERE memory_id=?`, strings.Repeat("긴 글", 2000), oldID)
	must(t, err)
	again := mustMaterial(t, x.s, tk, LearnOptions{Space: x.far, MaxRunes: 1500})
	if len(again.Splits) != 0 {
		t.Errorf("한도를 넘는 갈라짐 %d룬", again.Runes)
	}
}
