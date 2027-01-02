package memory

import (
	"database/sql"
	"flag"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 갈라짐이 생긴 뒤 서버의 앱과 정리가 아무 일이나 해도, 밀린 글의 표시가 있어야 할 때만 하나 있는지 본다. 앱은 모든 글을 보고 쓰므로 모형이
// 단순하다. 밀린 글의 표시가 열려 있는 것은 다음이 모두 참일 때다.
//
//   - 그 글을 말한 줄이 살아 있다.
//   - 갈라짐을 끝낸 일이 살아 있지 않다. 끝낸 일은 합침, 그대로 둠, 치우기, 그 글이 현재값일 때 글을 바꾸거나 기억을 물린 것, 표시가 곁에
//     열려 있을 때 기억을 물린 것, 그리고 합친 글처럼 밀린 글을 알고 쓴 글에서 이어 쓴 것이다. 되돌리기는 끝낸 일이 아니다.
//   - 대신하는 기억이 현재값이고 글이 밀린 글과 다르다.
//
// 모형은 제품의 판정 함수를 쓰지 않는다: 원장에서 읽는 것은 줄의 id와 reverted_by뿐이다.
//
//	go test ./internal/memory -run 'TestSplitApp_무엇을/씨앗_17$' -mixed.shorten
//	go test ./internal/memory -run TestSplitApp_ -app.seeds 2000

var appSeeds = flag.Int("app.seeds", 120, "seeds TestSplitApp_ runs")

const (
	appTag       = "태그"
	appEdit      = "글"
	appToLost    = "밀린 글로 고침"
	appReview    = "확인"
	appAgain     = "다시 저장"
	appRemove    = "치움"
	appReplace   = "대체"
	appRestore   = "되살리기"
	appRevert    = "되돌리기"
	appSession   = "세션 되돌리기"
	appMerge     = "합침"
	appKeep      = "그대로 둠"
	appDismiss   = "치우기"
	appSplits    = 2  // 처음에 생기는 갈라짐은 많아야 둘이다
	appMostSteps = 12 // 그 뒤에 하는 일
)

// appKinds에 여러 번 적은 것은 그만큼 자주 나온다.
var appKinds = []string{appTag, appEdit, appEdit, appEdit, appToLost, appReview, appAgain, appRemove, appReplace, appRestore, appRestore,
	appRevert, appRevert, appRevert, appRevert, appSession, appMerge, appMerge, appKeep, appDismiss}

// appSaid는 밀린 글을 말한 줄 하나와, 그 뒤에 그것을 끝낸 줄들이다.
type appSaid struct {
	line, body string
	ends       []string
	chose      []string // 그 글을 도로 고른 앱의 줄
	moved      bool     // 그렇게 고른 글이 앞의 일을 되살린 되돌리기에 물러났다: 표시되어도 고른 줄의 것이다
	settled    bool     // 되돌릴 줄이 없는 치우기나, 표시를 보고 한 고침·확인
}

type appWorld struct {
	t     *testing.T
	s     *Store
	c     *clock
	said  []*appSaid
	knows map[string][]string // 글 → 그 글이 지닌 밀린 글들
	lines []string            // 바탕을 저장한 줄 뒤의 원장 줄
	n     int
}

func appSteps(seed int64) []step {
	r := rand.New(rand.NewSource(seed))
	steps := make([]step, 0, appMostSteps)
	for range 3 + r.Intn(appMostSteps-2) {
		steps = append(steps, step{appKinds[r.Intn(len(appKinds))], r.Intn(2), r.Intn(1000), r.Intn(1000), 0, time.Duration(1+r.Intn(60)) * time.Minute})
	}
	return steps
}

// runApp은 씨앗이 정하는 갈라짐에서 steps를 하고, 처음 어긋난 것을 준다. guarded는 쓰는 쪽이 앱인 저장소다: 앱이 글을 고치거나 확인하면
// 곁의 표시를 보고 한 것이라 아주 닫힌다.
func runApp(t *testing.T, seed int64, guarded bool, steps []step) string {
	t.Helper()
	w := &appWorld{t: t, c: &clock{t: time.Date(2026, 10, 27, 10, 0, 0, 0, time.Local)}, knows: map[string][]string{}}
	w.s = orderStore(t, w.c, nil)
	defer w.s.Close()
	w.split(rand.New(rand.NewSource(seed)))
	if bad := w.look(); bad != "" {
		return "처음: " + bad
	}
	w.s.Guarded = guarded
	for i, p := range steps {
		w.c.t = w.c.t.Add(p.wait)
		if bad := w.do(p); bad != "" {
			return fmt.Sprintf("%d번째 %v: %s", i+1, p, bad)
		}
	}
	return ""
}

// split은 끊긴 컴퓨터 둘이나 셋이 저마다 고친 것을 아무 차례로나 보낸다. 때가 가장 늦은 글이 현재값이다.
func (w *appWorld) split(r *rand.Rand) {
	must(w.t, asLate(w.s, &Late{Op: "l-1111000000aa", Memory: oldID}, w.c.t, w.c.t, saveBy(fact("기억", "바탕", ""))))
	base := Basis{Content: ContentOf(mustGet(w.t, w.s, oldID)), At: w.c.t.UnixMilli()}
	bodies := []string{"밀린 글 1", "밀린 글 2"}[:1+r.Intn(appSplits)]
	if r.Intn(3) == 0 { // 두 컴퓨터가 같은 글을 쓴다
		bodies = append(bodies, bodies[0])
	}
	bodies = append(bodies, "이긴 글")
	left := w.c.t
	w.c.t = left.Add(24 * time.Hour)
	for _, i := range r.Perm(len(bodies)) {
		w.c.t = w.c.t.Add(time.Minute)
		mine := base.Content
		mine.Body = bodies[i]
		l := &Late{Op: fmt.Sprintf("l-2222%08d", i), Seen: map[string]Basis{oldID: base}, Mine: map[string]Content{oldID: mine}}
		who := Who{Actor: ActorAI, Session: fmt.Sprintf("s-%d", i), Connection: DeviceConnection(fmt.Sprintf("d-%d", i))}
		must(w.t, asLate(w.s, l, left.Add(time.Duration(i+1)*time.Hour), w.c.t, updateAs(UpdateInput{ID: oldID, Body: textOf(bodies[i]), Who: who})))
		if i < len(bodies)-1 {
			w.said = append(w.said, &appSaid{line: l.Op, body: bodies[i]})
		}
		w.lines = append(w.lines, l.Op)
	}
}

// do는 p를 하고 모형을 고친다. 저장소가 거절한 것은 아무 일도 아니다.
func (w *appWorld) do(p step) string {
	before, open := w.heir(), w.open()
	who := Who{Actor: ActorAI, Session: fmt.Sprintf("s-app-%d", p.pc), Host: "claude-code"}
	w.n++
	body := fmt.Sprintf("고친 글 %d", w.n)
	var mark Split
	if p.what == appMerge || p.what == appKeep || p.what == appDismiss {
		all, err := w.s.OpenSplits(nil)
		must(w.t, err)
		of := all[before.ID]
		if len(of) == 0 {
			return ""
		}
		slices.SortFunc(of, func(a, b Split) int { return strings.Compare(a.Lost.Body, b.Lost.Body) })
		mark = of[p.a%len(of)]
	}
	resolve := func(it LearnItem) {
		it.Kind, it.MemoryID, it.Split = LearnResolve, before.ID, mark.ID
		_, _, err := w.s.ApplyLearn([]LearnItem{it}, learnRoomy())
		must(w.t, err)
	}
	switch p.what {
	case appTag:
		w.try(UpdateInput{ID: before.ID, Tags: &[]string{fmt.Sprint(w.n)}, Who: who})
	case appEdit:
		w.try(UpdateInput{ID: before.ID, Body: &body, Who: who})
	case appToLost:
		body = w.said[p.a%len(w.said)].body
		w.try(UpdateInput{ID: before.ID, Body: &body, Who: who})
	case appReview:
		_, _, _ = w.s.ReviewedWith(before.ID, 0, who)
	case appAgain, appReplace:
		in := fact(before.Title, before.Body, before.Topic)
		if p.what == appReplace {
			in = fact(fmt.Sprintf("새 기억 %d", w.n), body, "")
			in.Supersedes = []string{before.ID}
		}
		in.Session, in.Who = who.Session, who
		_, _, _ = w.s.SaveWith(in)
	case appRemove:
		w.try(UpdateInput{ID: before.ID, State: textOf(StateRemoved), Action: "remove", Who: who})
	case appRestore:
		_, _ = w.s.RestoreVersion(before.ID, 1+p.a%max(1, before.Version), who)
	case appRevert:
		_, _ = w.s.Revert(w.lines[len(w.lines)-1-p.a%min(len(w.lines), 6)], who)
	case appSession:
		_, _ = w.s.RevertSession(who.Session, who)
	case appMerge:
		resolve(LearnItem{Body: body})
	case appKeep:
		resolve(LearnItem{Keep: true})
	case appDismiss:
		must(w.t, w.s.ResolveFlag(mark.ID, resolutionDismissed, Who{Actor: ActorUser}))
		for _, d := range w.said {
			d.settled = d.settled || d.body == mark.Lost.Body
		}
	}
	w.learn(p.what, before, open, mark.Lost.Body)
	for _, d := range w.said {
		d.moved = d.moved || (p.what == appRevert || p.what == appSession) && says(before, d.body) && !says(w.heir(), d.body) && slices.ContainsFunc(d.chose, w.alive)
	}
	return w.look()
}

func (w *appWorld) try(in UpdateInput) { _, _, _ = w.s.UpdateWith(in) }

// learn은 방금 적힌 원장 줄에서 모형이 알 것을 적는다. before와 open은 그 일을 하기 전의 현재값과 열려 있어야 했던 밀린 글이다.
func (w *appWorld) learn(what string, before Memory, open []string, settled string) {
	rows, err := w.s.db.Query(`SELECT id FROM ledger WHERE id<>'l-1111000000aa' ORDER BY rowid`)
	must(w.t, err)
	defer rows.Close()
	had := len(w.lines)
	w.lines = w.lines[:0]
	for rows.Next() {
		var id string
		must(w.t, rows.Scan(&id))
		w.lines = append(w.lines, id)
	}
	must(w.t, rows.Err())
	rows.Close()
	if len(w.lines) == had || what == appRevert || what == appSession {
		return
	}
	line, now := w.lines[len(w.lines)-1], w.heir()
	away := before.State == StateCurrent && (now.ID != before.ID || now.State != StateCurrent)
	changed := before.State == StateCurrent && (away || now.Body != before.Body)
	for _, d := range w.said {
		stands, shown := says(before, d.body), slices.Contains(open, d.body)
		switch {
		case (what == appMerge || what == appKeep) && d.body == settled,
			changed && stands, changed && !shown && slices.Contains(w.knows[before.Body], d.body), away && shown:
			d.ends = append(d.ends, line)
		}
		if knows := w.knows[now.Body]; !slices.Contains(knows, d.body) &&
			(what == appMerge && d.body == settled || changed && now.ID != "" && (stands || !shown && slices.Contains(w.knows[before.Body], d.body))) {
			w.knows[now.Body] = append(knows, d.body)
		}
		if changed && says(now, d.body) {
			d.chose = append(d.chose, line)
		}
		if w.s.Guarded && shown && !says(now, d.body) && (what == appReview || what == appAgain || !away && changed && what != appMerge) {
			d.settled = true
		}
	}
}

func (w *appWorld) heir() Memory { return heirOf(w.t, w.s, oldID) }

// says는 기억의 글이 밀린 글 body인지다. 대신한 기억은 본문이 같아도 제목이 다르다.
func says(m Memory, body string) bool { return m.Title == "기억" && m.Body == body }

func (w *appWorld) alive(line string) bool {
	var by string
	if err := w.s.db.QueryRow(`SELECT reverted_by FROM ledger WHERE id=?`, line).Scan(&by); err != sql.ErrNoRows {
		must(w.t, err)
	}
	return by == "" || !w.alive(by)
}

// open은 모형이 바라는 열린 글이다.
func (w *appWorld) open() (out []string) {
	now := w.heir()
	if now.State != StateCurrent {
		return nil
	}
	for _, d := range w.said {
		if !d.settled && !says(now, d.body) && w.alive(d.line) && !slices.ContainsFunc(d.ends, w.alive) {
			out = append(out, d.body)
		}
	}
	return uniq(out)
}

func (w *appWorld) look() string {
	all, err := w.s.OpenSplits(nil)
	must(w.t, err)
	got, want, now := []string{}, w.open(), w.heir()
	for id, of := range all {
		for _, one := range of {
			if id != now.ID {
				return fmt.Sprintf("표시가 %s 곁에 있다: 지금은 %s", id, now.ID)
			}
			got = append(got, one.Lost.Body)
		}
	}
	got = slices.DeleteFunc(got, func(body string) bool {
		return !slices.Contains(want, body) && slices.ContainsFunc(w.said, func(d *appSaid) bool { return d.body == body && d.moved })
	})
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Sprintf("열린 표시 %q, 바라는 것 %q, 현재 %s %q", got, want, now.State, now.Body)
	}
	return ""
}

func TestSplitApp_무엇을_해도_끝낸_일이_살아_있지_않은_밀린_글만_보인다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for seed := range int64(*appSeeds) {
		guarded := seed%2 == 1
		t.Run(fmt.Sprintf("씨앗 %d", seed+1), func(t *testing.T) {
			steps := appSteps(seed + 1)
			bad := runApp(t, seed+1, guarded, steps)
			if bad == "" {
				return
			}
			t.Errorf("씨앗 %d(-run 'TestSplitApp_무엇을/씨앗_%d$'로 다시 돌고, -mixed.shorten이면 줄인다): %s", seed+1, seed+1, bad)
			if *mixedShorten {
				short := shorten(steps, func(less []step) bool { return runApp(t, seed+1, guarded, less) != "" })
				for _, p := range short {
					t.Logf("%v,", p)
				}
				t.Logf("앱 %v: %s", guarded, runApp(t, seed+1, guarded, short))
			}
		})
	}
}

// 합친 뒤에 무엇을 했다가 되돌렸든, 합침까지 되돌리면 밀린 글이 다시 보인다.
func TestSplitApp_합친_뒤에_한_일과_합침을_모두_되돌리면_밀린_글이_다시_보인다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	do := func(what string, a int) step { return step{what, 0, a, 0, 0, time.Minute} }
	for name, between := range map[string][]step{
		"없음":       {do(appRevert, 0)},
		"태그":       {do(appTag, 0), do(appRevert, 0), do(appRevert, 2)},
		"고침":       {do(appEdit, 0), do(appRevert, 0), do(appRevert, 2)},
		"고침 둘의 세션": {do(appEdit, 0), do(appEdit, 0), do(appSession, 0), do(appRevert, 4)},
		"되살리기":     {do(appRestore, 0), do(appRevert, 0), do(appRevert, 2)},
		"치움":       {do(appRemove, 0), do(appRevert, 0), do(appRevert, 2)},
		"대체":       {do(appReplace, 0), do(appRevert, 0), do(appRevert, 2)},
	} {
		for _, guarded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/앱 %v", name, guarded), func(t *testing.T) {
				for seed := range int64(4) { // 처음에 온 차례와 밀린 글의 수가 다르다
					if bad := runApp(t, seed+1, guarded, slices.Concat([]step{do(appMerge, 0)}, between)); bad != "" {
						t.Errorf("씨앗 %d: %s", seed+1, bad)
					}
				}
			})
		}
	}
}

// 무작위 시험이 찾은 것이다. 씨앗은 앞의 쓰기가 온 모양을 정한다.
func TestSplitApp_무작위로_찾은_걸음(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for _, k := range []struct {
		name    string
		seed    int64
		guarded bool
		steps   []step
	}{
		{"밀린 글을 골랐다가 모두 되돌림", 1176, true, []step{
			{appToLost, 1, 702, 451, 0, 57 * time.Minute}, {appEdit, 1, 131, 846, 0, 28 * time.Minute}, {appSession, 1, 506, 53, 0, 38 * time.Minute}}},
		{"대신한 기억만 이어 쓴 뒤 대체를 되돌림", 3320, true, []step{
			{appReplace, 1, 177, 903, 0, 60 * time.Minute}, {appEdit, 1, 457, 497, 0, 4 * time.Minute},
			{appRestore, 0, 112, 260, 0, 20 * time.Minute}, {appSession, 1, 302, 806, 0, 13 * time.Minute}}},
		{"같은 글의 표시 둘이 있는 기억을 치움", 2103, false, []step{
			{appRevert, 0, 957, 593, 0, 16 * time.Minute}, {appReview, 0, 848, 158, 0, 60 * time.Minute}, {appRemove, 1, 900, 748, 0, 17 * time.Minute},
			{appRestore, 1, 340, 671, 0, 56 * time.Minute}, {appRevert, 0, 927, 888, 0, 33 * time.Minute}}},
		{"그대로 둔 것을 되돌림", 5842, true, []step{
			{appKeep, 1, 174, 78, 0, 19 * time.Minute}, {appRestore, 0, 77, 529, 0, 54 * time.Minute},
			{appRevert, 1, 983, 143, 0, 16 * time.Minute}, {appRevert, 0, 747, 99, 0, 41 * time.Minute}}},
	} {
		t.Run(k.name, func(t *testing.T) {
			if why := runApp(t, k.seed, k.guarded, k.steps); why != "" {
				t.Error(why)
			}
		})
	}
}
