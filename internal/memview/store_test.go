package memview

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 손으로 채운 줄은 저장소가 실제로 적는 것과 어긋날 수 있다. 이 파일은 실제로 쓰고 읽는다.

type real struct {
	t   *testing.T
	s   *memory.Store
	now time.Time
	say Say
}

func newReal(t *testing.T) *real {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	r := &real{t: t, s: s, now: time.Date(2027, 1, 2, 10, 0, 0, 0, time.Local), say: korean(t)}
	s.Now, s.LocalFiles = func() time.Time { return r.now }, true
	return r
}

func (r *real) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

var talk = memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "s-1"}

func (r *real) save(title, body string, edit ...func(*memory.SaveInput)) string {
	r.t.Helper()
	in := memory.SaveInput{Kind: memory.KindFact, Title: title, Body: body, Scope: memory.ScopeGlobal, Who: talk,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: body}}
	for _, f := range edit {
		f(&in)
	}
	m, err := r.s.Save(in)
	r.must(err)
	return m.ID
}

// put는 id를 골라 기억을 넣는다. 연결은 id가 작은 쪽이 앞이라, 방향을 정하려면 id를 정해야 한다.
func (r *real) put(id, title string) string {
	r.t.Helper()
	res, err := r.s.ImportWith(memory.Memory{ID: id, Kind: memory.KindFact, Scope: memory.ScopeGlobal, State: memory.StateCurrent,
		Title: title, Body: title + "의 글", Version: 1}, "시험", false)
	r.must(err)
	if res.Status != memory.ImportDone {
		r.t.Fatal(res)
	}
	return id
}

func (r *real) update(in memory.UpdateInput) {
	r.t.Helper()
	if in.Who.Channel == "" {
		in.Who = talk
	}
	_, err := r.s.Update(in)
	r.must(err)
}

func (r *real) link(a, b string) {
	r.t.Helper()
	_, _, err := r.s.Link(memory.LinkInput{From: a, To: b, Origin: memory.LinkOriginAI, Who: talk})
	r.must(err)
}

func (r *real) learn(items ...memory.LearnItem) {
	r.t.Helper()
	res, _, err := r.s.ApplyLearn(items, memory.LearnApply{Run: "run-1", Changes: 50, CoreDown: 5})
	r.must(err)
	for _, i := range res.Items {
		if !i.Applied {
			r.t.Fatalf("%+v", i)
		}
	}
}

func (r *real) forget(id string) {
	r.t.Helper()
	_, err := r.s.Forget(memory.ForgetInput{IDs: []string{id}, Who: memory.Who{Actor: memory.ActorUser}})
	r.must(err)
}

// last는 마지막 첫 변경의 줄 id다.
func (r *real) last() string {
	r.t.Helper()
	heads, err := r.s.LedgerHeads()
	r.must(err)
	for _, h := range slices.Backward(heads) {
		if h.RevertOf == "" {
			return h.ID
		}
	}
	r.t.Fatal("원장이 비었다")
	return ""
}

// rows는 화면이 첫 변경 id를 보이는 길 그대로 만든 줄이다.
func (r *real) rows(id string) []Row {
	r.t.Helper()
	heads, err := r.s.LedgerHeads()
	r.must(err)
	st := memory.Standings(heads)[id]
	var g Group
	for _, x := range Groups(heads, time.UTC) {
		if slices.Contains(x.Changes, id) {
			g = x
		}
	}
	cs, err := r.s.LedgerChanges([]string{id})
	r.must(err)
	if len(cs) != 1 {
		r.t.Fatalf("줄 %d개", len(cs))
	}
	return Rows(Held(cs[0], st, g), st, r.say)
}

// want는 줄 id가 보이는 글이다. 차례는 id를 따라 달라지므로 보지 않는다.
func (r *real) want(id string, want ...string) []Row {
	r.t.Helper()
	rows := r.rows(id)
	var got []string
	for _, row := range rows {
		got = append(got, string(row.Kind)+" "+row.Text)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		r.t.Errorf("%q\n바라는 것 %q", got, want)
	}
	return rows
}

func TestRows_실제_원장의_설계의_줄_표(t *testing.T) {
	r := newReal(t)
	a := r.save("배포 시간", "금요일 오후에 배포한다")
	r.want(r.last(), "saved 저장했습니다")

	body := "목요일 오전에 배포한다"
	r.update(memory.UpdateInput{ID: a, Body: &body})
	r.want(r.last(), "edited 글을 고쳤습니다")

	b := r.save("새 배포 시간", "월요일에 배포한다", func(in *memory.SaveInput) { in.Supersedes = []string{a} })
	r.want(r.last(), "replaced 「배포 시간」 대신 씁니다")

	_, _, err := r.s.SetPin(b, true, talk)
	r.must(err)
	r.want(r.last(), "edited 핵심에 올렸습니다")

	c := r.save("빌드", "Node 20으로 빌드한다")
	r.link(b, c)
	rows := r.rows(r.last())
	if len(rows) != 1 || !strings.HasSuffix(rows[0].Text, " 기억을 이었습니다") || !strings.Contains(rows[0].Text, "「새 배포 시간」") || !strings.Contains(rows[0].Text, "「빌드」") {
		t.Errorf("%q", brief(rows))
	}

	_, err = r.s.Unlink(b, c, memory.LinkOriginAI, "", talk)
	r.must(err)
	rows = r.rows(r.last())
	if len(rows) != 1 || !strings.HasSuffix(rows[0].Text, " 기억의 연결을 뗐습니다") || !strings.Contains(rows[0].Text, "「새 배포 시간」") || !strings.Contains(rows[0].Text, "「빌드」") {
		t.Errorf("%q", brief(rows))
	}

	_, err = r.s.Reviewed(c, talk)
	r.must(err)
	r.want(r.last(), "edited 맞다고 확인했습니다")

	_, err = r.s.SetState(c, memory.StateRemoved, "서버를 없앴다")
	r.must(err)
	if rows := r.want(r.last(), "removed 치웠습니다"); rows[0].Reason != "서버를 없앴다" {
		t.Errorf("까닭 %q", rows[0].Reason)
	}

	_, err = r.s.RestoreVersion(c, 1, talk)
	r.must(err)
	r.want(r.last(), "edited 앞 버전으로 되살렸습니다")

	d := r.save("임시 주소", "시험 서버는 10.0.0.1이다", func(in *memory.SaveInput) { in.Retention, in.TTLDays = memory.RetentionVolatile, 1 })
	r.now = r.now.AddDate(0, 0, 3)
	res, err := r.s.ReviewDue()
	r.must(err)
	if res.Expired != 1 {
		t.Fatalf("%+v %s", res, d)
	}
	if rows := r.want(r.last(), "removed 기한이 지나 치웠습니다"); rows[0].Reason != "" {
		t.Errorf("까닭 %q", rows[0].Reason)
	}

	e := r.save("옛 규칙", "탭으로 들여쓴다")
	f := r.save("들여쓰기", "탭을 쓴다")
	r.learn(memory.LearnItem{Kind: memory.LearnMerge, MemoryID: f, Absorb: []string{e}})
	r.want(r.last(), "merged 「옛 규칙」 기억을 여기에 합쳤습니다")
	r.learn(memory.LearnItem{Kind: memory.LearnRemove, MemoryID: f, Note: "안 쓰는 규칙"})
	if rows := r.want(r.last(), "removed 치웠습니다"); rows[0].Reason != "안 쓰는 규칙" {
		t.Errorf("까닭 %q", rows[0].Reason)
	}

	r.save("제품 사실", "책갈피 제품은 SQLite를 쓴다", func(in *memory.SaveInput) { in.Scope = "product:bookmark" })
	_, err = r.s.RenameProduct("bookmark", "shelf", false, nil)
	r.must(err)
	r.want(r.last(), "edited 제품 이름을 바꿨습니다")

	g := r.save("지울 것", "지울 글이다")
	saved := r.last()
	r.forget(g)
	r.want(saved, "saved 완전히 지운 기억")
}

func TestRows_실제_원장의_여러_연결(t *testing.T) {
	// m0의 id가 가장 커서 모든 연결의 뒤쪽 끝이다.
	t.Run("한 번에 셋", func(t *testing.T) {
		r := newReal(t)
		m0 := r.put("m-ffffffffff00", "가운데")
		var to []memory.LinkTo
		for _, n := range []string{"1", "2", "3"} {
			to = append(to, memory.LinkTo{ID: r.put("m-00000000000"+n, "끝"+n)})
		}
		r.update(memory.UpdateInput{ID: m0, Link: to})
		rows := r.rows(r.last())
		if len(rows) != 1 || rows[0].Memory != m0 {
			t.Fatalf("%q", brief(rows))
		}
		for _, title := range []string{"「끝1」", "「끝2」", "「끝3」"} {
			if !strings.Contains(rows[0].Text, title) {
				t.Errorf("%q에 %s가 없다", rows[0].Text, title)
			}
		}
	})
	t.Run("배우는 정리의 고침과 연결", func(t *testing.T) {
		r := newReal(t)
		m0 := r.save("가운데", "처음 글")
		m1 := r.save("끝1", "다른 글")
		r.learn(memory.LearnItem{Kind: memory.LearnEdit, MemoryID: m0, Body: "고친 글"},
			memory.LearnItem{Kind: memory.LearnLink, MemoryID: m0, OtherID: m1})
		rows := r.rows(r.last())
		if !slices.ContainsFunc(rows, func(x Row) bool {
			return strings.HasSuffix(x.Text, "」 기억과 이었습니다") && (x.Memory == m0 && strings.Contains(x.Text, "「끝1」") ||
				x.Memory == m1 && strings.Contains(x.Text, "「가운데」"))
		}) {
			t.Errorf("연결이 없다: %q", brief(rows))
		}
	})
}

func TestRows_실제_원장의_완전히_지운_대신한_기억(t *testing.T) {
	gone := func(t *testing.T, r *real, line string) {
		t.Helper()
		rows := r.rows(line)
		for _, x := range rows {
			if x.Text != "완전히 지운 기억" || x.Title != "" || x.Words != nil || x.Reason != "" {
				t.Errorf("%+v", x)
			}
		}
	}
	t.Run("대체", func(t *testing.T) {
		r := newReal(t)
		a := r.save("곧 대체", "옛 글")
		b := r.save("새것", "새 글", func(in *memory.SaveInput) { in.Supersedes = []string{a} })
		line := r.last()
		r.forget(b)
		gone(t, r, line)
	})
	t.Run("합침", func(t *testing.T) {
		r := newReal(t)
		a := r.save("합칠 것", "옛 글")
		b := r.save("남길 것", "남는 글")
		r.learn(memory.LearnItem{Kind: memory.LearnEdit, MemoryID: b, Body: "옛 글과 남는 글"},
			memory.LearnItem{Kind: memory.LearnMerge, MemoryID: b, Absorb: []string{a}})
		line := r.last()
		r.forget(b)
		gone(t, r, line)
	})
	t.Run("합침만 한 줄", func(t *testing.T) {
		r := newReal(t)
		a := r.save("합칠 것", "옛 글")
		b := r.save("남길 것", "남는 글")
		r.learn(memory.LearnItem{Kind: memory.LearnMerge, MemoryID: b, Absorb: []string{a}})
		line := r.last()
		rows := r.rows(line)
		if len(rows) != 1 || !rows[0].Lookup {
			t.Fatalf("%+v", rows)
		}
		r.forget(b)
		// 남은 기억은 이 줄이 바꾸지 않아 줄에 흔적이 없다. 읽는 쪽이 제목을 찾지 못한다.
		x := LookedUp(r.rows(line)[0], "", false, r.say)
		if x.Text != "완전히 지운 기억" || !x.Gone {
			t.Errorf("%+v", x)
		}
	})
}

func TestPage_실제_원장의_쪽_넘기는_사이의_변경(t *testing.T) {
	r := newReal(t)
	write := func(session, title string) {
		r.now = r.now.Add(time.Minute)
		r.save(title, title+"의 글", func(in *memory.SaveInput) { in.Who.Session = session })
	}
	for _, x := range [][2]string{{"s-a", "하나"}, {"s-b", "둘"}, {"s-c", "셋"}, {"s-d", "넷"}, {"s-a", "다섯"}} {
		write(x[0], x[1])
	}
	heads, err := r.s.LedgerHeads()
	r.must(err)
	through := heads[len(heads)-1].ID
	all := Groups(heads, time.UTC)
	first := Page(all, "", 2)

	write("s-d", "여섯") // 남은 묶음에도, 본 묶음에도 새 줄이 든다
	write("s-a", "일곱")
	write("s-e", "여덟")

	heads, err = r.s.LedgerHeads()
	r.must(err)
	n := slices.IndexFunc(heads, func(h memory.LedgerHead) bool { return h.ID == through })
	rest := Page(Groups(heads[:n+1], time.UTC), first[len(first)-1].ID, 0)
	var got, want []string
	for _, g := range slices.Concat(first, rest) {
		got = append(got, g.ID)
	}
	for _, g := range all {
		want = append(want, g.ID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%v, 바라는 것 %v", got, want)
	}
}

func TestRows_실제_원장의_저장하거나_고치며_이은_변경의_단추는_하나다(t *testing.T) {
	check := func(t *testing.T, r *real, main, other string, want ...string) {
		t.Helper()
		rows := r.rows(r.last())
		if len(rows) != 2 {
			t.Fatalf("%q", brief(rows))
		}
		first, second := rows[0], rows[1]
		if string(first.Kind)+" "+first.Text != want[0] || first.Memory != main || !first.Button || first.Parts != 2 {
			t.Errorf("첫 줄: %+v", first)
		}
		if second.Memory != main || second.Text != "「"+other+"」 기억과 이었습니다" || second.Button || second.Block != BlockSame ||
			!second.Bulk || second.Parts != 2 {
			t.Errorf("연결 줄: %+v", second)
		}
	}
	for name, id := range map[string]string{"다른 끝의 id가 작다": "m-000000000000", "다른 끝의 id가 크다": "m-ffffffffffff"} {
		t.Run("저장: "+name, func(t *testing.T) {
			r := newReal(t)
			r.put(id, "다른 것")
			m := r.save("새 것", "새 글", func(in *memory.SaveInput) { in.Links = []memory.LinkTo{{ID: id}} })
			check(t, r, m, "다른 것", "saved 저장했습니다")
		})
		t.Run("고침: "+name, func(t *testing.T) {
			r := newReal(t)
			r.put(id, "다른 것")
			m := r.put("m-888888888888", "고칠 것")
			body := "고친 글"
			r.update(memory.UpdateInput{ID: m, Body: &body, Link: []memory.LinkTo{{ID: id}}})
			check(t, r, m, "다른 것", "edited 글을 고쳤습니다")
		})
	}
}

// 저장소가 스스로 적은 까닭은 보이지 않는다.
func TestRows_실제_원장의_저장소가_적은_치움의_까닭은_비운다(t *testing.T) {
	r := newReal(t)
	m := r.save("지난 일", "끝난 일이다")
	p, err := r.s.Propose(memory.ProposalInput{Kind: memory.ProposalStale, Title: "낡은 기억", MemoryIDs: []string{m}})
	r.must(err)
	_, err = r.s.Decide(memory.DecideInput{ID: p.ID, Decision: "approve", Who: memory.Who{Actor: memory.ActorUser}})
	r.must(err)
	if rows := r.rows(r.last()); rows[0].Kind != RowRemoved || rows[0].Reason != "" {
		t.Errorf("%+v", rows)
	}
}
