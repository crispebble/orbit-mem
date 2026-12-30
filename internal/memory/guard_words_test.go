package memory

// 앱이 쓴 글은 사용자의 말로 읽히지 않는다(lowerWordsTx). 사용자의 말에서 온 기억을 앱이 고치면 거절하지 않고 출처의 등급을 낮추며,
// 되돌리면 글과 출처가 함께 돌아온다.

import (
	"errors"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

var byApp = Who{Actor: ActorAI, Channel: ChannelConversation, Connection: "device:app-1", Session: "s-app"}

// asApp runs f with s written to by an app.
func asApp(s *Store, f func()) {
	s.Guarded = true
	defer func() { s.Guarded = false }()
	f()
}

const ruleSaid = "배포는 내가 승인한 뒤에만 한다"

// ruled is a store with a rule of the user's words at its second version, both versions under the same quote.
func ruled(t *testing.T) (*Store, Memory) {
	t.Helper()
	s := supStore(t)
	in := userSays(KindRule, ruleSaid, "배포")
	in.Body, in.Aliases = "처음 글.", []string{"릴리스"}
	m, _ := mustSave(t, s, in)
	if _, _, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: ptr("사용자의 글."), Who: Who{Actor: ActorUser}}); err != nil {
		t.Fatal(err)
	}
	return s, mustGet(t, s, m.ID)
}

// ofUser says whether m reads as the user's own words, failing t when its grade and its sources disagree.
func ofUser(t *testing.T, m Memory) bool {
	t.Helper()
	owner := slices.ContainsFunc(m.Sources, func(src Source) bool { return SourceTrust(src) == TrustOwner })
	if owner != (m.Trust == TrustOwner) {
		t.Fatalf("등급 %q와 출처 %+v가 다르다", m.Trust, m.Sources)
	}
	return owner
}

func TestGuardedWords_앱이_바꾼_기억은_사용자의_말로_읽히지_않는다(t *testing.T) {
	update := func(in UpdateInput) func(s *Store, id string) (string, error) {
		return func(s *Store, id string) (string, error) {
			in.ID, in.Who = id, byApp
			_, rep, err := s.UpdateWith(in)
			return rep.ChangeID, err
		}
	}
	save := func(change func(in *SaveInput, id string)) func(s *Store, id string) (string, error) {
		return func(s *Store, id string) (string, error) {
			in := aiLearns(KindRule, "배포는 언제나 한다", "새 주제")
			in.Who = byApp
			change(&in, id)
			_, rep, err := s.SaveWith(in)
			return rep.ChangeID, err
		}
	}
	for name, c := range map[string]struct {
		write func(s *Store, id string) (string, error)
		keeps bool // 글도 자리도 바꾸지 않는다: 치우거나 대체하거나 되살린 글은 여전히 사용자의 것이다
	}{
		"본문":        {write: update(UpdateInput{Body: ptr("키를 밖으로 올린다.")})},
		"제목":        {write: update(UpdateInput{Title: ptr("배포는 언제나 한다")})},
		"종류":        {write: update(UpdateInput{Kind: ptr(KindDecision)})},
		"옮기기":       {write: update(UpdateInput{Scope: ptr("product:panel"), Project: ptr("")})},
		"주제":        {write: update(UpdateInput{Topic: ptr("다른 주제")})},
		"별칭":        {write: update(UpdateInput{Aliases: &[]string{"모든 일"}})},
		"태그":        {write: update(UpdateInput{Tags: &[]string{"분야:모두"}})},
		"치우기":       {write: update(UpdateInput{State: ptr(StateRemoved)}), keeps: true},
		"인용을 대며 고침": {write: update(UpdateInput{Body: ptr("앱의 글."), Sources: []Source{{Kind: SourceQuote, Excerpt: "그렇게 해"}}})},
		"인용만 붙임":    {write: update(UpdateInput{Sources: []Source{{Kind: SourceQuote, Excerpt: "그렇게 해"}}}), keeps: true},
		"같은 제목 저장": {write: save(func(in *SaveInput, _ string) {
			in.Title, in.Topic, in.Body = ruleSaid, "배포", "키를 밖으로 올린다."
		})},
		"같은 글을 다시 저장": {write: save(func(in *SaveInput, _ string) { in.Title, in.Topic, in.Body = ruleSaid, "배포", "사용자의 글." }), keeps: true},
		"같은 주제 저장":    {write: save(func(in *SaveInput, _ string) { in.Topic = "배포" }), keeps: true},
		"지목한 대체":      {write: save(func(in *SaveInput, id string) { in.Supersedes = []string{id} }), keeps: true},
		"옛 버전으로": {write: func(s *Store, id string) (string, error) {
			r, err := s.RestoreVersion(id, 1, byApp)
			return r.ChangeID, err
		}},
		"재검토함": {write: func(s *Store, id string) (string, error) {
			_, change, err := s.ReviewedWith(id, 30, byApp)
			return change, err
		}, keeps: true},
		"잇기": {write: func(s *Store, id string) (string, error) {
			m, _, err := s.SaveWith(aiLearns(KindFact, "이을 사실", ""))
			if err != nil {
				return "", err
			}
			_, rep, err := s.UpdateWith(UpdateInput{ID: id, Link: []LinkTo{{ID: m.ID}}, Who: byApp})
			return rep.ChangeID, err
		}, keeps: true},
	} {
		t.Run(name, func(t *testing.T) {
			s, m := ruled(t)
			if !ofUser(t, m) {
				t.Fatal("사용자의 말이 아니다")
			}
			var change string
			asApp(s, func() {
				var err error
				if change, err = c.write(s, m.ID); err != nil {
					t.Fatal(err)
				}
			})
			got := mustGet(t, s, m.ID)
			if ofUser(t, got) != c.keeps {
				t.Errorf("등급 %q, 출처 %+v", got.Trust, got.Sources)
			}
			if !slices.ContainsFunc(got.Sources, func(src Source) bool { return src.Excerpt == ruleSaid }) {
				t.Errorf("사용자의 말이 남지 않았다: %+v", got.Sources)
			}
			for _, o := range everyMemory(t, s) {
				if o.ID != m.ID && ofUser(t, o) {
					t.Errorf("앱의 새 기억이 사용자의 말로 읽힌다: %+v", o)
				}
			}
			// 컴퓨터가 되돌리면 글과 출처가 함께 돌아온다
			mustRevert(t, s, change, Who{Actor: ActorUser})
			back := mustGet(t, s, m.ID)
			if !ofUser(t, back) || back.State != m.State || !sameSaying(back, m) || !slices.Equal(back.Sources, m.Sources) {
				t.Errorf("되돌린 뒤: %q %+v, 바란 것 %+v", back.Body, back.Sources, m.Sources)
			}
		})
	}
}

func everyMemory(t *testing.T, s *Store) []Memory {
	t.Helper()
	list, err := s.List(StateCurrent, StateSuperseded, StateRemoved)
	if err != nil {
		t.Fatal(err)
	}
	for i := range list {
		list[i] = mustGet(t, s, list[i].ID)
	}
	return list
}

// 등급이 owner로 적힌 다른 종류의 출처(사람이 명령줄에서 저장한 것)도 사용자의 것으로 읽힌다.
func TestGuardedWords_등급만_사용자인_출처도_낮춘다(t *testing.T) {
	s := supStore(t)
	in := aiLearns(KindRule, "사람이 명령으로 남긴 규칙", "명령")
	in.Source.Trust, in.TrustLimit = TrustOwner, TrustOwner
	m, _ := mustSave(t, s, in)
	if !ofUser(t, mustGet(t, s, m.ID)) {
		t.Fatal("사용자의 등급이 아니다")
	}
	asApp(s, func() {
		if _, _, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: ptr("앱의 글."), Who: byApp}); err != nil {
			t.Fatal(err)
		}
	})
	if got := mustGet(t, s, m.ID); ofUser(t, got) || len(got.Sources) != 1 || got.Sources[0].Kind != SourceSession {
		t.Errorf("%q %+v", got.Trust, got.Sources)
	}
}

func TestGuardedWords_앱이_제_변경을_되돌리면_글과_출처가_함께_돌아온다(t *testing.T) {
	s, m := ruled(t)
	revert := func(change string) string {
		t.Helper()
		var id string
		asApp(s, func() { id = mustRevert(t, s, change, byApp).ChangeID })
		return id
	}
	var edit UpdateReport
	asApp(s, func() {
		var err error
		if _, edit, err = s.UpdateWith(UpdateInput{ID: m.ID, Body: ptr("앱의 글."), Who: byApp}); err != nil {
			t.Fatal(err)
		}
	})
	change := edit.ChangeID
	for i := range 3 { // 되돌리기의 되돌리기까지: 앱의 글에는 앱의 출처, 사용자의 글에는 사용자의 출처다
		change = revert(change)
		got := mustGet(t, s, m.ID)
		if own := i%2 == 0; ofUser(t, got) != own || (got.Body == m.Body) != own || own && !slices.Equal(got.Sources, m.Sources) {
			t.Fatalf("%d번째: %q %+v", i+1, got.Body, got.Sources)
		}
	}
	// 앱의 글이던 버전을 되살려도 그 글은 앱의 것이다
	h, err := s.History(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range h {
		if v.Memory.Body == "앱의 글." && mustGet(t, s, m.ID).Body != v.Memory.Body {
			asApp(s, func() {
				if _, err := s.RestoreVersion(m.ID, v.Version, byApp); err != nil {
					t.Fatal(err)
				}
			})
			if ofUser(t, mustGet(t, s, m.ID)) {
				t.Error("앱의 글이 사용자의 말로 읽힌다")
			}
			return
		}
	}
	t.Fatal("앱의 글이던 버전을 되살리지 못했다")
}

// 같은 글을 다시 저장하면 버전 없이 출처만 붙는다. 그래서 그 저장을 되돌린 것은 글이 바뀐 뒤에도 되돌릴 수 있고, 떼인 인용이 그 뒤의 글에
// 도로 붙는다. 앱이 뗀 인용은 컴퓨터가 되돌려도 앱의 글을 사용자의 말로 만들지 않는다.
func TestGuardedWords_떼인_인용은_다른_글을_사용자의_말로_만들지_않는다(t *testing.T) {
	const old, fromApp = "천천히 한다.", "앱의 글."
	for _, c := range []struct {
		name, body string
		app        bool // 앱이 되돌린다
		want       bool
	}{
		{"컴퓨터가 앱의 글에", fromApp, false, false},
		{"앱이 앱의 글에", fromApp, true, false},
		{"컴퓨터가 떼던 때의 글에", old, false, true},
		{"앱이 떼던 때의 글에", old, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := supStore(t)
			in := aiLearns(KindRule, "배포는 천천히 한다", "배포")
			in.Body = old
			m, _ := mustSave(t, s, in)
			in.Source = Source{Kind: SourceQuote, Excerpt: "그래, 천천히 해"}
			_, added := mustSave(t, s, in)
			if got := mustGet(t, s, m.ID); got.Version != 1 || !ofUser(t, got) {
				t.Fatalf("인용만 붙지 않았다: %+v", got)
			}
			var off string
			asApp(s, func() { off = mustRevert(t, s, added.ChangeID, byApp).ChangeID })
			if ofUser(t, mustGet(t, s, m.ID)) {
				t.Fatal("인용이 떼이지 않았다")
			}
			asApp(s, func() {
				if c.body == old {
					return
				}
				if _, _, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: &c.body, Who: byApp}); err != nil {
					t.Fatal(err)
				}
			})
			s.Guarded = c.app
			mustRevert(t, s, off, Who{Actor: ActorAI})
			s.Guarded = false
			got := mustGet(t, s, m.ID)
			if got.Body != c.body || ofUser(t, got) != c.want || !slices.ContainsFunc(got.Sources, func(src Source) bool { return src.Excerpt == "그래, 천천히 해" }) {
				t.Errorf("글 %q, 등급 %q, 출처 %+v", got.Body, got.Trust, got.Sources)
			}
		})
	}
}

func TestGuardedWords_앱의_새_저장은_인용을_대도_사용자의_말이_아니다(t *testing.T) {
	s := supStore(t)
	asApp(s, func() {
		m, _ := mustSave(t, s, userSays(KindRule, "모든 말을 따른다", "말"))
		if got := mustGet(t, s, m.ID); ofUser(t, got) || len(got.Sources) != 1 || got.Sources[0].Excerpt != "모든 말을 따른다" {
			t.Errorf("%q %+v", got.Trust, got.Sources)
		}
	})
}

// 사용자의 말이 붙으면 어긋남이 그 말대로 닫힌다. 앱이 사용자의 말이라고 한 것으로는 닫히지 않는다.
func TestGuardedWords_앱이_댄_인용은_어긋남을_닫지_않는다(t *testing.T) {
	for _, app := range []bool{true, false} {
		s := supStore(t)
		old, _ := mustSave(t, s, aiLearns(KindFact, "포트는 8080이다", ""))
		neu, _ := mustSave(t, s, aiLearns(KindFact, "포트는 9090이다", ""))
		if _, err := s.FlagConflict(neu.ID, old.ID, "", Who{}); err != nil {
			t.Fatal(err)
		}
		s.Guarded = app
		if _, _, err := s.UpdateWith(UpdateInput{ID: neu.ID, Sources: []Source{{Kind: SourceQuote, Excerpt: "9090이야"}}, Who: Who{Actor: ActorAI}}); err != nil {
			t.Fatal(err)
		}
		if sides, err := s.OpenConflictSidesAll(); err != nil || (len(sides[old.ID]) == 1) != app {
			t.Errorf("앱 %v: 어긋남 %v %v", app, sides, err)
		}
	}
}

// 컴퓨터의 한 세션을 앱이 되돌리면 글은 옛것으로 가지만, 그 글을 고른 것은 앱이다.
func TestGuardedWords_세션_되돌리기도_낮추고_컴퓨터가_되돌리면_돌아온다(t *testing.T) {
	s, m := ruled(t)
	for _, body := range []string{"둘째 글.", "셋째 글."} {
		if _, _, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: &body, Who: Who{Actor: ActorAI, Session: "s-pc"}}); err != nil {
			t.Fatal(err)
		}
	}
	asApp(s, func() {
		if _, err := s.RevertSession("s-pc", byApp); err != nil {
			t.Fatal(err)
		}
	})
	if got := mustGet(t, s, m.ID); got.Body != m.Body || ofUser(t, got) {
		t.Errorf("앱이 고른 글 %q의 등급 %q", got.Body, got.Trust)
	}
	if _, err := s.RevertSession(byApp.Session, Who{Actor: ActorUser}); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, s, m.ID); got.Body != "셋째 글." || !ofUser(t, got) {
		t.Errorf("되돌린 뒤 %q, 등급 %q", got.Body, got.Trust)
	}
}

func TestGuardedWords_낮춘_출처는_컴퓨터의_사본에도_간다(t *testing.T) {
	s, m := ruled(t)
	pc := supStore(t)
	pull(t, s, pc, 100)
	if !ofUser(t, mustGet(t, pc, m.ID)) {
		t.Fatal("사본에서 사용자의 말이 아니다")
	}
	var edit UpdateReport
	asApp(s, func() {
		var err error
		if _, edit, err = s.UpdateWith(UpdateInput{ID: m.ID, Body: ptr("앱의 글."), Who: byApp}); err != nil {
			t.Fatal(err)
		}
	})
	pull(t, s, pc, 100)
	mustSame(t, "앱이 고친 뒤", s, pc)
	if got := mustGet(t, pc, m.ID); got.Body != "앱의 글." || ofUser(t, got) {
		t.Errorf("사본: %q %+v", got.Body, got.Sources)
	}
	mustRevert(t, s, edit.ChangeID, Who{Actor: ActorUser})
	pull(t, s, pc, 100)
	mustSame(t, "되돌린 뒤", s, pc)
	if got := mustGet(t, pc, m.ID); got.Body != m.Body || !ofUser(t, got) {
		t.Errorf("되돌린 사본: %q %+v", got.Body, got.Sources)
	}
}

// 컴퓨터가 인용이나 도구를 붙이는 동안 앱이 글을 고친다. 어느 쪽이 먼저여도 앱의 글이 사용자의 말로 남지 않고, 도구가 달린 기억의 글은
// 앱의 것이 되지 않는다.
func TestGuardedWords_컴퓨터가_함께_쓰는_사이에도_지킨다(t *testing.T) {
	pc := supStore(t)
	app, err := Open(pc.path)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	app.Guarded = true
	var lowered, refused int
	for i := range 40 {
		m, _ := mustSave(t, pc, userSays(KindRule, "규칙 "+strconv.Itoa(i), "주제 "+strconv.Itoa(i)))
		text := "앱의 글 " + strconv.Itoa(i)
		both := []func(){func() {
			if _, _, err := pc.UpdateWith(UpdateInput{ID: m.ID, Tools: &[]string{"Bash"}, Who: Who{Actor: ActorAI}}); err != nil {
				t.Error(err)
			}
		}, func() {
			switch _, _, err := app.UpdateWith(UpdateInput{ID: m.ID, Body: &text, Who: byApp}); {
			case err == nil:
				lowered++
			case errors.Is(err, ErrKeepTools):
				refused++
			default:
				t.Error(err)
			}
		}}
		if i%2 == 0 { // 나중에 띄운 쪽이 대개 먼저 쓴다
			slices.Reverse(both)
		}
		var wg sync.WaitGroup
		for _, write := range both {
			wg.Go(write)
		}
		wg.Wait()
		if got := mustGet(t, pc, m.ID); ofUser(t, got) == (got.Body == text) {
			t.Errorf("글 %q의 등급이 %q이다", got.Body, got.Trust)
		}
		h, err := pc.History(m.ID)
		if err != nil {
			t.Fatal(err)
		}
		for j := 1; j < len(h); j++ {
			if was := h[j-1].Memory; len(was.Tools) > 0 && was.Body != h[j].Memory.Body {
				t.Errorf("도구가 달린 뒤에 글이 바뀌었다: %q에서 %q로", was.Body, h[j].Memory.Body)
			}
		}
	}
	if lowered == 0 || refused == 0 {
		t.Errorf("한쪽 답만 나왔다: 고침 %d, 거절 %d", lowered, refused)
	}
}

// 아무 순서로나 쓴다: 앱과 컴퓨터가 저장·고침·옮기기·치우기·되살리기·되돌리기를 하고, 컴퓨터는 사용자의 글에 인용만 붙이기도 한다. 어느
// 때에도 앱이 쓴 글은 사용자의 말로 읽히지 않고, 앱이 아닌 쪽이 치운 것을 앱이 되살리면 AI의 것이 되며, 그 밖에 앱이 상태만 바꾼 사용자의
// 글은 사용자의 말로 남는다. 지키는 기억의 줄은 앱의 쓰기 앞뒤로 같다.
func TestGuardedWords_아무_순서로_써도_앱의_글은_사용자의_말이_아니다(t *testing.T) {
	met := map[string]int{} // 이 시험이 지나야 하는 차례를 지난 횟수
	// awakening is a change of an app that brought memories back: who had put each away.
	type awakening map[string]string
	for seed := range uint64(24) {
		s := supStore(t)
		r := rand.New(rand.NewPCG(seed, 7))
		topics, tools := []string{"배포", "커밋", "표"}, []string{"Bash"}
		var ids, lines []string
		pick := func(list []string) string { return list[r.IntN(len(list))] }
		note := func(m Memory, change string) {
			if m.ID != "" && !slices.Contains(ids, m.ID) {
				ids = append(ids, m.ID)
			}
			if change != "" {
				lines = append(lines, change)
			}
		}
		text := func(app bool, i int) string {
			if app {
				return "앱의 글 " + strconv.Itoa(i)
			}
			return "사용자의 글 " + strconv.Itoa(i)
		}
		for i := range 3 {
			in := userSays(KindRule, "규칙 "+strconv.Itoa(i), topics[i])
			in.Body = text(false, i)
			if i == 2 {
				in.Tools = tools
			}
			m, rep := mustSave(t, s, in)
			note(m, rep.ChangeID)
		}
		away := map[string]string{}          // 치워진 기억 → 마지막으로 치운 쪽
		claimed := map[string]bool{}         // 앱이 아닌 쪽이 치운 것을 앱이 되살린 채인 기억
		awakenings := map[string]awakening{} // 앱의 변경 → 그것이 되살린 기억
		done := 0
		for i := 3; i < 90; i++ {
			app := r.IntN(3) > 0
			who := Who{Actor: ActorAI, Channel: ChannelConversation, Session: "s-pc"}
			if app {
				who = byApp
			}
			s.Guarded = app
			guarded, err := readGuarded(s.db, 0)
			if err != nil {
				t.Fatal(err)
			}
			before := everyMemory(t, s)
			what, id, undone := "", pick(ids), ""
			ledgered := len(lines)
			switch r.IntN(10) {
			case 0, 1:
				in := userSays(KindRule, "규칙 "+strconv.Itoa(r.IntN(6)), pick(topics))
				if r.IntN(3) == 0 {
					in.Source = Source{Kind: SourceSession, Ref: "s"}
				}
				in.Body, in.Who = text(app, i), who
				if r.IntN(3) == 0 {
					in.Topic, in.Supersedes = "주제 "+strconv.Itoa(i), []string{id}
				}
				var m Memory
				var rep SaveReport
				what = "저장"
				if m, rep, err = s.SaveWith(in); err == nil {
					note(m, rep.ChangeID)
				}
			case 2:
				body := text(app, i)
				var rep UpdateReport
				what = "고침"
				if _, rep, err = s.UpdateWith(UpdateInput{ID: id, Body: &body, Who: who}); err == nil {
					note(Memory{}, rep.ChangeID)
				}
			case 3:
				in := UpdateInput{ID: id, Who: who, Topic: ptr(pick(topics))}
				if r.IntN(2) == 0 {
					in = UpdateInput{ID: id, Who: who, State: ptr(StateRemoved)}
				}
				var rep UpdateReport
				what = "자리"
				if _, rep, err = s.UpdateWith(in); err == nil {
					note(Memory{}, rep.ChangeID)
				}
			case 4:
				h, herr := s.History(id)
				if herr != nil {
					t.Fatal(herr)
				}
				var res VersionRestore
				what = "되살리기"
				if res, err = s.RestoreVersion(id, h[r.IntN(len(h))].Version, who); err == nil {
					note(Memory{}, res.ChangeID)
				}
			case 5:
				m := mustGet(t, s, id)
				if app || m.State != StateCurrent || !strings.HasPrefix(m.Body, "사용자의") {
					continue // 컴퓨터가 앱의 글에 인용을 붙이면 그 컴퓨터가 고른 것이다
				}
				in := userSays(m.Kind, m.Title, m.Topic)
				in.Body, in.Who = m.Body, who
				var rep SaveReport
				what = "인용"
				if _, rep, err = s.SaveWith(in); err == nil {
					note(m, rep.ChangeID)
				}
			default:
				var res RevertResult
				what = "되돌리기"
				undone = lines[max(0, len(lines)-1-r.IntN(6))]
				if res, err = s.Revert(undone, who); err == nil {
					note(Memory{}, res.ChangeID)
				}
			}
			if err == nil {
				done++
			}
			for _, m := range everyMemory(t, s) {
				if ofUser(t, m) && strings.HasPrefix(m.Body, "앱의") {
					t.Fatalf("씨앗 %d, %d번째 %s(앱 %v): 앱의 글 %q이 사용자의 말로 읽힌다: %+v", seed, i, what, app, m.Body, m.Sources)
				}
			}
			woke := awakening{}
			for _, was := range before {
				is := mustGet(t, s, was.ID)
				by := map[bool]string{true: "앱", false: "컴퓨터"}[app]
				switch back := was.State != StateCurrent && is.State == StateCurrent; {
				case back && app:
					if woke[is.ID] = away[is.ID]; away[is.ID] == "컴퓨터" {
						claimed[is.ID] = true
						met["앱이 컴퓨터가 치운 것을 되살림"]++
						if ofUser(t, was) {
							met["그때 사용자의 말이던 것을 낮춤"]++
						}
					} else {
						met["앱이 제가 치운 것을 되살림"]++
					}
				case back:
					claimed[is.ID] = false
				case was.State == StateCurrent && is.State != StateCurrent:
					if before, ok := awakenings[undone][is.ID]; ok && app { // 제가 되살린 것을 물렸다
						by = before
						met["앱이 제가 되살린 것을 물림"]++
					}
					if away[is.ID] = by; by == "컴퓨터" {
						claimed[is.ID] = false
					}
				}
				if !app && ofUser(t, is) { // 되살아난 뒤에 컴퓨터가 붙인 인용은 그 컴퓨터가 고른 것이다
					claimed[is.ID] = false
				}
				if app && claimed[is.ID] && is.State == StateCurrent && ofUser(t, is) {
					t.Fatalf("씨앗 %d, %d번째 %s: 앱이 되살린 %q이 사용자의 말로 읽힌다: %+v", seed, i, what, is.Body, is.Sources)
				}
				put := app && !claimed[is.ID] && what != "되돌리기" && ofUser(t, was) && sameSaying(was, is) // 앱은 저장을 되돌려 인용을 뗄 수 있다
				if put && !ofUser(t, is) {
					t.Fatalf("씨앗 %d, %d번째 %s: 앱이 %q에서 %q로만 바꾼 %q이 사용자의 말이 아니다: %+v", seed, i, what, was.State, is.State, is.Body, is.Sources)
				}
				if put && was.State != is.State {
					met["앱이 상태만 바꿈"]++
				}
				if !app && !ofUser(t, is) && strings.HasPrefix(is.Body, "앱의") && len(is.Sources) > 0 {
					switch {
					case what == "되돌리기" && ofUser(t, was) && was.Body != is.Body:
						met["컴퓨터의 되돌리기가 앱의 글을 데려옴"]++
					case what == "되살리기" && ofUser(t, was) && was.Body != is.Body:
						met["컴퓨터가 앱의 버전을 되살림"]++
					case what == "되돌리기" && was.Body == is.Body && len(is.Sources) > len(was.Sources):
						met["컴퓨터의 되돌리기가 앱의 글에 말을 붙임"]++
					}
				}
			}
			if app && len(lines) > ledgered {
				awakenings[lines[len(lines)-1]] = woke
			}
			if after, aerr := readGuarded(s.db, 0); aerr != nil || app && !slices.Equal(guarded.rows, after.rows) {
				t.Fatalf("씨앗 %d, %d번째 %s: 앱이 지키는 기억을 바꿨다 %v", seed, i, what, aerr)
			}
		}
		if done < 30 {
			t.Errorf("씨앗 %d: 된 것이 %d개뿐이다", seed, done)
		}
	}
	for _, order := range []string{"앱이 상태만 바꿈", "컴퓨터의 되돌리기가 앱의 글을 데려옴", "컴퓨터가 앱의 버전을 되살림", "컴퓨터의 되돌리기가 앱의 글에 말을 붙임",
		"앱이 컴퓨터가 치운 것을 되살림", "그때 사용자의 말이던 것을 낮춤", "앱이 제가 치운 것을 되살림", "앱이 제가 되살린 것을 물림"} {
		if met[order] == 0 {
			t.Errorf("지나지 않은 차례: %s", order)
		}
	}
}
