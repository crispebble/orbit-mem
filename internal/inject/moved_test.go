package inject

// 기억을 다른 공간으로 옮기는 것은 지우는 것이 아니다. 세션이 받은 기억이 cloud push로 이 컴퓨터의 DB에서 빠지고 클라우드
// 사본에 있으면, 그 사본의 것으로 정정·무효 줄을 판정한다.

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const smallTalk = "오늘 점심 뭐 먹지"

// cloudOf is the replica of a connected device, beside own as the host sets the two.
func cloudOf(t *testing.T, own *memory.Store) Cloud {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	c := store(t)
	c.Now = func() time.Time { return own.Now() }
	own.Beside, c.Beside = c, own
	return Cloud{Store: c, Folder: folder(here)}
}

// move puts what own has of ids into c and takes it out of own, as cloud push does.
func move(t *testing.T, own *memory.Store, c Cloud, ids ...string) {
	t.Helper()
	list, err := own.Export(memory.StateCurrent, memory.StateSuperseded)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range list {
		if !slices.Contains(ids, m.ID) {
			continue
		}
		m.Links = nil
		if res, err := c.Store.ImportWith(m, "push", false); err != nil || res.Status != memory.ImportDone {
			t.Fatal(res, err)
		}
		if m.Pinned && m.State == memory.StateCurrent {
			if _, _, err := c.Store.SetPin(m.ID, true, memory.Who{Actor: memory.ActorUser}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if out, _, err := own.MoveOut(ids, 1<<62); err != nil || len(out) != len(ids) {
		t.Fatal(out, err)
	}
}

// askBoth is a request of session s1 as the hook runs it: what it gives is recorded in both spaces.
func askBoth(t *testing.T, own *memory.Store, c *Cloud) Injection {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	p := PromptInjectionFor(own, config.Default(), folder(here), smallTalk, "claude", "s1", Options{Cloud: c})
	RecordShown(own, "claude", "s1", p)
	if c != nil {
		RecordCloud(*c, "claude", "s1", p)
	}
	return p
}

// start is the session start of s1 with both spaces.
func start(t *testing.T, own *memory.Store, c Cloud) Injection {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	cfg := config.Default()
	inj := SessionBundle(own, cfg, folder(here), "claude", "s1")
	return Join(inj, CloudBundle(own, c, cfg, folder(here), "claude", "s1", inj))
}

// given is a session that has one memory in its bundle and one the request recall put in, both of this computer.
func given(t *testing.T, own *memory.Store, c Cloud) (core, recalled memory.Memory) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	core = pinned(t, own, memory.SaveInput{Title: "답은 존댓말로 한다"})
	recalled = save(t, own, memory.KindLesson, "codex exec를 백그라운드로 돌릴 때 stdin을 닫는다", "", memory.ScopeGlobal, true)
	if b := start(t, own, c); !slices.Contains(b.MemoryIDs, core.ID) || slices.Contains(b.MemoryIDs, recalled.ID) {
		t.Fatalf("준비가 어긋났습니다: 묶음 %v\n%s", b.MemoryIDs, b.Text)
	}
	p := PromptInjectionFor(own, config.Default(), folder(here), recallPrompt, "claude", "s1", Options{Cloud: &c})
	if !slices.Contains(p.MemoryIDs, recalled.ID) {
		t.Fatalf("준비가 어긋났습니다: 요청 회상이 없습니다\n%s", p.Text)
	}
	RecordShown(own, "claude", "s1", p)
	RecordCloud(c, "claude", "s1", p)
	return core, recalled
}

func TestPromptNews_클라우드로_옮긴_기억은_아무것도_알리지_않는다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	core, recalled := given(t, own, c)
	later(own, time.Hour)
	move(t, own, c, core.ID, recalled.ID)
	for i := range 3 {
		if p := askBoth(t, own, &c); p.Text != "" {
			t.Fatalf("옮긴 뒤 %d번째 요청:\n%s", i+1, p.Text)
		}
	}
	saved, _, _ := own.SessionBundle("claude", "s1")
	if b := resume(t, own, &c); b.Text != saved {
		t.Fatalf("이어 연 세션의 묶음이 달라졌습니다:\n%s\n---\n%s", b.Text, saved)
	}
	if p := askBoth(t, own, &c); p.Text != "" {
		t.Fatalf("이어 연 뒤:\n%s", p.Text)
	}
}

func TestPromptNews_옮긴_뒤에_바뀐_기억은_옮기지_않은_때처럼_한_번_알린다(t *testing.T) {
	cases := []struct {
		name  string
		apply func(t *testing.T, s *memory.Store, m memory.Memory) string // 바꾸고 알림 줄에 있어야 할 것을 준다
		head  string
	}{
		{"대체", func(t *testing.T, s *memory.Store, m memory.Memory) string {
			n, err := s.Save(memory.SaveInput{Kind: m.Kind, Title: "codex exec의 stdin은 /dev/null로 둔다", Supersedes: []string{m.ID},
				Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "codex exec의 stdin은 /dev/null로 둔다"}})
			if err != nil {
				t.Fatal(err)
			}
			return n.ID
		}, "- 정정:"},
		{"치움", func(t *testing.T, s *memory.Store, m memory.Memory) string {
			if _, err := s.SetState(m.ID, memory.StateRemoved, "치움"); err != nil {
				t.Fatal(err)
			}
			return m.ID
		}, voidPrefix + voidHidden},
		{"완전 삭제", func(t *testing.T, s *memory.Store, m memory.Memory) string {
			forget(t, s, m)
			return m.ID
		}, voidPrefix + voidGone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			own := store(t)
			c := cloudOf(t, own)
			core, recalled := given(t, own, c)
			later(own, time.Hour)
			move(t, own, c, core.ID, recalled.ID)
			askBoth(t, own, &c)
			later(own, time.Hour)
			want := tc.apply(t, c.Store, recalled)
			p := askBoth(t, own, &c)
			var lines []string
			for _, l := range strings.Split(p.Text, "\n") {
				if strings.Contains(l, recalled.ID) || strings.Contains(l, want) {
					lines = append(lines, l)
				}
			}
			if len(lines) != 1 || !strings.HasPrefix(lines[0], tc.head) || !strings.Contains(lines[0], want) {
				t.Fatalf("줄 %q:\n%s", lines, p.Text)
			}
			for range 2 {
				if q := askBoth(t, own, &c); strings.Contains(q.Text, recalled.ID) || strings.Contains(q.Text, want) {
					t.Fatalf("두 번 알렸습니다:\n%s", q.Text)
				}
			}
		})
	}
}

func TestPromptNews_옮긴_뒤에_만료되면_만료로_알린다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	m := pinned(t, own, memory.SaveInput{Title: "이번 주는 배포를 멈춘다", Retention: memory.RetentionVolatile, TTLDays: 1})
	start(t, own, c)
	later(own, time.Hour)
	move(t, own, c, m.ID)
	askBoth(t, own, &c)
	later(own, 48*time.Hour)
	if v := voidOf(askBoth(t, own, &c).Text); len(v) != 1 || !strings.Contains(v[0], m.ID) || !strings.Contains(v[0], voidExpired) {
		t.Fatalf("무효 줄 %q", v)
	}
}

func TestPromptNews_옮기기_전에_대체된_기억은_전처럼_정정한다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	old := pinned(t, own, memory.SaveInput{Title: "보고는 영어로 쓴다", Topic: "보고 언어"})
	start(t, own, c)
	later(own, time.Hour)
	cur := pinned(t, own, memory.SaveInput{Title: "보고는 한글로 쓴다", Topic: "보고 언어"})
	move(t, own, c, old.ID, cur.ID)
	p := askBoth(t, own, &c)
	if !strings.Contains(p.Text, "- 정정:") || !strings.Contains(p.Text, cur.ID) || len(voidOf(p.Text)) != 0 {
		t.Fatalf("%s", p.Text)
	}
	if q := askBoth(t, own, &c); strings.Contains(q.Text, old.ID) || strings.Contains(q.Text, cur.ID) {
		t.Fatalf("두 번 알렸습니다:\n%s", q.Text)
	}
}

// 사본을 열지 못하거나 연결을 끊어 사본이 없으면 이 컴퓨터는 옮긴 기억이 지워졌는지 모른다.
func TestPromptNews_사본이_없으면_옮긴_기억을_지웠다고_하지_않고_다시_본다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	core, recalled := given(t, own, c)
	later(own, time.Hour)
	move(t, own, c, core.ID, recalled.ID)
	own.Beside = nil
	for range 2 {
		if p := askBoth(t, own, nil); p.Text != "" {
			t.Fatalf("사본 없이:\n%s", p.Text)
		}
	}
	// 다시 열리면 그때의 상태로 판정한다
	own.Beside = c.Store
	later(own, time.Hour)
	forget(t, c.Store, recalled)
	if v := voidOf(askBoth(t, own, &c).Text); len(v) != 1 || !strings.Contains(v[0], recalled.ID) || !strings.Contains(v[0], voidGone) {
		t.Fatalf("무효 줄 %q", v)
	}
}

// disconnect --keep: 클라우드에서 받은 기억이 이 컴퓨터로 오고 사본은 없어진다.
func TestPromptNews_클라우드에서_받은_기억이_이_컴퓨터로_와도_무효라고_하지_않는다(t *testing.T) {
	for _, keep := range []bool{true, false} {
		own := store(t)
		c := cloudOf(t, own)
		m := pinned(t, c.Store, memory.SaveInput{Title: "답은 존댓말로 한다"})
		if b := start(t, own, c); !slices.Contains(b.MemoryIDs, m.ID) {
			t.Fatalf("묶음 %v", b.MemoryIDs)
		}
		later(own, time.Hour)
		if keep {
			list, err := c.Store.Export()
			if err != nil || len(list) != 1 {
				t.Fatal(list, err)
			}
			if _, err := own.ImportWith(list[0], "keep", false); err != nil {
				t.Fatal(err)
			}
		}
		own.Beside = nil
		if p := askBoth(t, own, nil); len(voidOf(p.Text)) != 0 || strings.Contains(p.Text, "- 정정:") {
			t.Fatalf("keep %v:\n%s", keep, p.Text)
		}
	}
}

// 옮기기는 사본에 새 버전을 만들지만 기억이 새로 생긴 것은 아니다.
func TestPromptNews_세션_전에_있던_기억을_옮겨도_새_기억이라고_하지_않는다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	unseen := save(t, own, memory.KindRule, "우산 꽂이는 현관 왼쪽에 둔다", "", memory.ScopeGlobal, true)
	later(own, time.Hour)
	start(t, own, c)
	later(own, time.Hour)
	move(t, own, c, unseen.ID)
	if p := askBoth(t, own, &c); p.Text != "" {
		t.Fatalf("옮긴 기억:\n%s", p.Text)
	}
	later(own, time.Hour)
	fresh := save(t, c.Store, memory.KindRule, "회의록은 그날 올린다", "", memory.ScopeGlobal, true)
	if p := askBoth(t, own, &c); !strings.Contains(p.Text, "- 새 기억:") || !strings.Contains(p.Text, fresh.ID) || strings.Contains(p.Text, unseen.ID) {
		t.Fatalf("다른 컴퓨터가 새로 저장한 기억:\n%s", p.Text)
	}
}

// 두 곳에 같은 기억이 있으면(남기고 끊은 뒤 다시 연결) 이 컴퓨터의 것을 치웠다는 줄의 표시가 사본 쪽에 남는다.
func TestPromptNews_두_곳에_있는_기억을_치우면_무효_줄을_한_번만_낸다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	m := pinned(t, own, memory.SaveInput{Title: "답은 존댓말로 한다"})
	list, err := own.Export()
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	if _, err := c.Store.ImportWith(list[0], "push", false); err != nil {
		t.Fatal(err)
	}
	start(t, own, c)
	later(own, time.Hour)
	if _, err := own.SetState(m.ID, memory.StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	if v := voidOf(askBoth(t, own, &c).Text); len(v) != 1 {
		t.Fatalf("무효 줄 %q", v)
	}
	if p := askBoth(t, own, &c); len(voidOf(p.Text)) != 0 {
		t.Fatalf("두 번 알렸습니다:\n%s", p.Text)
	}
}

// resume is the session start of s1 again, as the host runs it.
// A nil c is a computer with no connection.
func resume(t *testing.T, own *memory.Store, c *Cloud) Injection {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	return SessionBundles(own, c, false, config.Default(), folder(here), "claude", "s1", nil)
}

// resumeAway is resume of a connected computer whose replica cannot be opened.
func resumeAway(t *testing.T, own *memory.Store) Injection {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	return SessionBundles(own, nil, true, config.Default(), folder(here), "claude", "s1", nil)
}

// twoCore is a session that started with two core memories of this computer, both moved since.
func twoCore(t *testing.T) (own *memory.Store, c Cloud, a, b memory.Memory, saved string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	own = store(t)
	c = cloudOf(t, own)
	a = pinned(t, own, memory.SaveInput{Title: "답은 존댓말로 한다"})
	b = pinned(t, own, memory.SaveInput{Title: "보고는 한글로 쓴다"})
	saved = resume(t, own, &c).Text
	later(own, time.Hour)
	move(t, own, c, a.ID, b.ID)
	return own, c, a, b, saved
}

func TestSessionBundles_옮긴_핵심_하나가_바뀌면_두_공간을_함께_다시_만든다(t *testing.T) {
	own, c, a, b, _ := twoCore(t)
	later(own, time.Hour)
	if _, err := c.Store.SetState(b.ID, memory.StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		got := resume(t, own, &c)
		if !slices.Contains(got.MemoryIDs, a.ID) || slices.Contains(got.MemoryIDs, b.ID) || strings.Count(got.Text, a.ID) != 1 {
			t.Fatalf("이어 열기 %d: %v\n%s", i+1, got.MemoryIDs, got.Text)
		}
	}
}

func TestSessionBundles_이_컴퓨터의_핵심이_바뀌어도_옮긴_핵심이_남는다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	a := pinned(t, own, memory.SaveInput{Title: "답은 존댓말로 한다"})
	b := pinned(t, own, memory.SaveInput{Title: "보고는 한글로 쓴다"})
	resume(t, own, &c)
	later(own, time.Hour)
	move(t, own, c, a.ID)
	if _, err := own.SetState(b.ID, memory.StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	if got := resume(t, own, &c); !slices.Contains(got.MemoryIDs, a.ID) || slices.Contains(got.MemoryIDs, b.ID) {
		t.Fatalf("%v\n%s", got.MemoryIDs, got.Text)
	}
}

func TestSessionBundles_사본을_열지_못하면_저장된_묶음을_그대로_준다(t *testing.T) {
	own, c, a, _, saved := twoCore(t)
	for i := range 2 {
		got := resumeAway(t, own)
		if got.Text != saved || !slices.Contains(got.MemoryIDs, a.ID) {
			t.Fatalf("사본 없이 %d: %q\n원래: %q", i+1, got.Text, saved)
		}
	}
	if got := resume(t, own, &c); got.Text != saved {
		t.Fatalf("다시 열린 뒤:\n%s", got.Text)
	}
}

func TestPromptNews_이_세션이_저장한_기억을_옮겨도_새_기억이_아니다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	start(t, own, c)
	later(own, time.Hour)
	out, err := own.Save(memory.SaveInput{Kind: memory.KindRule, Title: "회의록은 그날 올린다", Topic: "회의록", Session: "s1",
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "회의록은 그날 올린다"}})
	if err != nil {
		t.Fatal(err)
	}
	if touched, _ := own.TouchedBySession("claude", "s1"); !touched[out.ID] {
		t.Fatal("준비가 어긋났습니다: 이 세션의 저장이 아닙니다")
	}
	move(t, own, c, out.ID)
	if p := askBoth(t, own, &c); p.Text != "" {
		t.Fatalf("%s", p.Text)
	}
}

func TestPromptNews_전부터_있던_기억은_고치거나_고정해_옮겨도_새_기억이_아니다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	edited := save(t, own, memory.KindRule, "우산 꽂이는 현관 왼쪽에 둔다", "", memory.ScopeGlobal, true)
	start(t, own, c)
	core := pinned(t, c.Store, memory.SaveInput{Title: "답은 존댓말로 한다"}) // 다른 컴퓨터의 것: 묶음 뒤에 생겼다
	later(own, time.Hour)
	ask := func() string { return askBoth(t, own, &c).Text }
	ask()
	body := "현관 왼쪽이다"
	if _, err := own.Update(memory.UpdateInput{ID: edited.ID, Body: &body}); err != nil {
		t.Fatal(err)
	}
	move(t, own, c, edited.ID)
	if got := ask(); strings.Contains(got, edited.ID) || strings.Contains(got, core.ID) {
		t.Fatalf("%s", got)
	}
}

// 서버는 들여온 뒤에 핵심에 올려 고친 시각이 올린 때가 된다. 묶음에 없는 고정 기억도 새 기억이 아니다.
func TestPromptNews_세션_전의_기억을_고정해_옮겨도_새_기억이_아니다(t *testing.T) {
	for _, moved := range []bool{false, true} {
		own := store(t)
		c := cloudOf(t, own)
		old := save(t, own, memory.KindRule, "결제는 두 번 확인한다", "", memory.ScopeGlobal, true)
		start(t, own, c)
		later(own, time.Hour)
		if _, err := own.Pin(old.ID, memory.Who{Session: "s-other"}); err != nil {
			t.Fatal(err)
		}
		if moved {
			move(t, own, c, old.ID)
		}
		if got := askBoth(t, own, &c).Text; strings.Contains(got, "새 기억") {
			t.Fatalf("옮김 %v:\n%s", moved, got)
		}
	}
}

func TestPromptNews_다른_세션이_고친_핵심이_곧바로_옮겨져도_바뀜을_알린다(t *testing.T) {
	for _, moved := range []bool{false, true} {
		own := store(t)
		c := cloudOf(t, own)
		a := pinned(t, own, memory.SaveInput{Title: "답은 존댓말로 한다"})
		start(t, own, c)
		later(own, time.Hour)
		body := "어떤 때에도"
		if _, err := own.Update(memory.UpdateInput{ID: a.ID, Body: &body, Who: memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "s-other", UserQuote: "어떤 때에도"}}); err != nil {
			t.Fatal(err)
		}
		if moved {
			move(t, own, c, a.ID)
		}
		if got := askBoth(t, own, &c).Text; strings.Count(got, "상시 핵심 바뀜") != 1 {
			t.Fatalf("옮김 %v:\n%s", moved, got)
		}
		if got := askBoth(t, own, &c).Text; got != "" {
			t.Fatalf("옮김 %v 두 번:\n%s", moved, got)
		}
	}
}

func TestPromptNews_옛_버전만_옮겨도_이_컴퓨터의_후계로_정정한다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	old := pinned(t, own, memory.SaveInput{Title: "보고는 영어로 쓴다", Topic: "보고 언어"})
	start(t, own, c)
	later(own, time.Hour)
	cur := pinned(t, own, memory.SaveInput{Title: "보고는 한글로 쓴다", Topic: "보고 언어"})
	move(t, own, c, old.ID)
	got := askBoth(t, own, &c).Text
	if !strings.Contains(got, "- 정정:") || !strings.Contains(got, cur.ID) || len(voidOf(got)) != 0 {
		t.Fatalf("%s", got)
	}
}

// 연결하기 전에 시작한 세션은 이어 열 때 사본의 묶음을 처음 받는다. 그 앞의 핵심 바뀜은 그래도 알린다.
func TestPromptNews_시작_뒤에_연결해_이어_열어도_그_전의_핵심_바뀜을_알린다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	a := pinned(t, own, memory.SaveInput{Title: "답은 존댓말로 한다"})
	resume(t, own, nil)
	later(own, time.Hour)
	move(t, own, c, a.ID)
	later(own, time.Hour)
	body := "어떤 때에도" // 서버에서 고쳤다
	if _, err := c.Store.Update(memory.UpdateInput{ID: a.ID, Body: &body, Who: by("s-other", body)}); err != nil {
		t.Fatal(err)
	}
	later(own, time.Hour)
	resume(t, own, &c)
	if got := askBoth(t, own, &c).Text; strings.Count(got, "상시 핵심 바뀜") != 1 {
		t.Fatalf("%s", got)
	}
}

func TestPromptNews_시작_뒤에_저장한_고정_기억은_옮겨도_새_기억이다(t *testing.T) {
	for _, moved := range []bool{false, true} {
		own := store(t)
		c := cloudOf(t, own)
		resume(t, own, nil)
		later(own, time.Hour)
		m := save(t, own, memory.KindRule, "결제는 두 번 확인한다", "", memory.ScopeGlobal, true)
		if _, err := own.Pin(m.ID, memory.Who{}); err != nil {
			t.Fatal(err)
		}
		if moved {
			move(t, own, c, m.ID)
		}
		if got := askBoth(t, own, &c).Text; !strings.Contains(got, "- 새 기억:") || !strings.Contains(got, m.ID) {
			t.Fatalf("옮김 %v:\n%s", moved, got)
		}
	}
}

// 연결이 없으면 지운 기록 없이 없어진 기억(백업 복구, disconnect --drop)은 전처럼 묶음에서 빠진다.
func TestSessionBundles_연결이_없으면_없어진_기억은_전처럼_뺀다(t *testing.T) {
	own := store(t)
	a := pinned(t, own, memory.SaveInput{Title: "답은 존댓말로 한다"})
	b := pinned(t, own, memory.SaveInput{Title: "보고는 한글로 쓴다"})
	SessionBundle(own, config.Default(), folder(here), "claude", "s1")
	if _, _, err := own.MoveOut([]string{b.ID}, 1<<62); err != nil {
		t.Fatal(err)
	}
	if got := SessionBundle(own, config.Default(), folder(here), "claude", "s1"); !slices.Equal(got.MemoryIDs, []string{a.ID}) {
		t.Fatalf("%v\n%s", got.MemoryIDs, got.Text)
	}
}

// failWrites makes every write of a session bundle in s fail until the returned call.
func failWrites(t *testing.T, s *memory.Store) func() {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	for _, op := range []string{"INSERT", "UPDATE"} {
		if _, err := s.DB().Exec(`CREATE TRIGGER fail_` + op + ` BEFORE ` + op + ` ON session_bundles BEGIN SELECT RAISE(ABORT, 'locked'); END`); err != nil {
			t.Fatal(err)
		}
	}
	return func() {
		if _, err := s.DB().Exec(`DROP TRIGGER fail_INSERT; DROP TRIGGER fail_UPDATE`); err != nil {
			t.Fatal(err)
		}
	}
}

// once fails when id is not in got exactly once.
func once(t *testing.T, label, id string, got Injection) {
	t.Helper()
	if strings.Count(got.Text, id) != 1 {
		t.Fatalf("%s: %s가 %d번\n%s", label, id, strings.Count(got.Text, id), got.Text)
	}
}

func TestSessionBundles_한쪽_묶음_쓰기가_실패해도_옮긴_핵심이_남는다(t *testing.T) {
	for _, broken := range []string{"사본", "로컬"} {
		t.Run(broken, func(t *testing.T) {
			own, c, a, b, _ := twoCore(t)
			later(own, time.Hour)
			if _, err := c.Store.SetState(b.ID, memory.StateRemoved, "치움"); err != nil {
				t.Fatal(err)
			}
			s := own
			if broken == "사본" {
				s = c.Store
			}
			restore := failWrites(t, s)
			once(t, "실패하는 동안", a.ID, resume(t, own, &c))
			restore()
			for i := range 2 {
				got := resume(t, own, &c)
				once(t, fmt.Sprintf("풀린 뒤 %d", i+1), a.ID, got)
				if strings.Contains(got.Text, b.ID) {
					t.Fatalf("%s", got.Text)
				}
			}
		})
	}
}

// 사본 묶음만 써지고 끊기면 두 묶음이 같은 핵심을 든다. 다음 이어 열기에서 하나가 된다.
func TestSessionBundles_사본만_써진_채_끊기면_다음에_한_번만_싣는다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	a := pinned(t, own, memory.SaveInput{Title: "답은 존댓말로 한다"})
	b := pinned(t, c.Store, memory.SaveInput{Title: "보고는 한글로 쓴다"})
	resume(t, own, &c)
	later(own, time.Hour)
	move(t, own, c, a.ID)
	if _, err := c.Store.SetState(b.ID, memory.StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	restore := failWrites(t, own)
	resume(t, own, &c)
	restore()
	if _, ids, _ := c.Store.SessionBundle("claude", "s1"); !slices.Contains(ids, a.ID) {
		t.Fatalf("준비가 어긋났습니다: 사본 묶음에 옮긴 핵심이 없습니다 %v", ids)
	}
	for i := range 2 {
		once(t, fmt.Sprintf("이어 열기 %d", i+1), a.ID, resume(t, own, &c))
	}
}

// 한 공간의 기억만 바뀌면 다른 공간의 아직 알리지 않은 핵심 바뀜은 남는다.
func TestSessionBundles_한_공간만_바뀌어_다시_만들어도_다른_공간의_핵심_바뀜을_알린다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	down := pinned(t, own, memory.SaveInput{Title: "답은 존댓말로 한다"})
	gone := pinned(t, c.Store, memory.SaveInput{Title: "보고는 한글로 쓴다"})
	resume(t, own, &c)
	later(own, time.Hour)
	if _, err := own.Unpin(down.ID, by("s-other", "핵심에서 내려")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Store.SetState(gone.ID, memory.StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	// 내린 기억은 새 묶음에 핵심으로 실리지 않는다. 사본의 기억만 바뀌었으므로 로컬의 원장 자리는 그대로다.
	resume(t, own, &c)
	if got := askBoth(t, own, &c).Text; !strings.Contains(got, "상시 핵심 바뀜") {
		t.Fatalf("%s", got)
	}
}

// 사본의 기억만 바뀌어 다시 만든 묶음에 로컬의 고친 핵심이 새 값으로 실리면, 그 바뀜은 다시 알리지 않는다.
func TestSessionBundles_새_묶음이_싣는_다른_공간의_핵심_바뀜은_다시_알리지_않는다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	edited := pinned(t, own, memory.SaveInput{Title: "답은 존댓말로 한다"})
	gone := pinned(t, c.Store, memory.SaveInput{Title: "보고는 한글로 쓴다"})
	resume(t, own, &c)
	later(own, time.Hour)
	body := "어떤 때에도"
	if _, err := own.Update(memory.UpdateInput{ID: edited.ID, Body: &body, Who: by("s-other", body)}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Store.SetState(gone.ID, memory.StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	if got := resume(t, own, &c); !strings.Contains(got.Text, body) {
		t.Fatalf("준비가 어긋났습니다: 새 값이 묶음에 없습니다\n%s", got.Text)
	}
	if got := askBoth(t, own, &c).Text; strings.Contains(got, "상시 핵심 바뀜") {
		t.Fatalf("%s", got)
	}
}

// 이 컴퓨터의 묶음이 자리를 다 쓰면 바뀐 사본 묶음은 비운다: 남겨 두면 이어 열 때마다 다시 만든다.
func TestCloudBundle_자리가_없으면_바뀐_사본_묶음을_비운다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	pinned(t, c.Store, memory.SaveInput{Title: "보고는 한글로 쓴다"})
	resume(t, own, &c)
	full := Injection{Chars: MaxSessionStartRunes}
	cloudBundle(own, c, config.Default(), folder(here), "claude", "s1", full, bundleForm{judged: true, lapsed: true, joint: true})
	if _, ids, ok := c.Store.SessionBundle("claude", "s1"); !ok || len(ids) != 0 {
		t.Fatalf("%v %v", ok, ids)
	}
}

// lapseReplica is a session that started with a core memory of the replica, which is then put away: the resume
// rebuilds both bundles although nothing of this computer lapsed.
func lapseReplica(t *testing.T, own *memory.Store, c Cloud) (lapse func()) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	gone := pinned(t, c.Store, memory.SaveInput{Title: "보고는 한글로 쓴다"})
	return func() {
		if _, err := c.Store.SetState(gone.ID, memory.StateRemoved, "치움"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSessionBundles_새_묶음이_새_값을_실은_대체는_다시_알리지_않는다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	old := save(t, own, memory.KindRule, "배포는 오전에 한다", "", memory.ScopeGlobal, true)
	lapse := lapseReplica(t, own, c)
	resume(t, own, &c)
	later(own, time.Hour)
	if _, err := own.Pin(old.ID, by("s-other", "핵심에 올려")); err != nil {
		t.Fatal(err)
	}
	cur, err := own.Save(memory.SaveInput{Kind: memory.KindRule, Title: "배포는 오후에 한다", Topic: "배포 시각", Supersedes: []string{old.ID},
		Session: "s-other", Who: by("s-other", "배포는 오후에 한다"), Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "배포는 오후에 한다"}})
	if err != nil {
		t.Fatal(err)
	}
	lapse()
	if got := resume(t, own, &c); !slices.Contains(got.MemoryIDs, cur.ID) {
		t.Fatalf("준비가 어긋났습니다: 새 값이 묶음에 없습니다\n%s", got.Text)
	}
	if got := askBoth(t, own, &c).Text; strings.Contains(got, "대체됨") {
		t.Fatalf("%s", got)
	}
}

// 둘을 대체한 한 변경 뒤에 하나를 옛 버전으로 살리면, 그 변경에는 새 묶음이 새 값을 실은 줄과 아닌 줄이 함께 있다.
func TestSessionBundles_실리지_않은_줄이_있는_변경은_알린다(t *testing.T) {
	own := store(t)
	c := cloudOf(t, own)
	back := save(t, own, memory.KindRule, "배포는 오전에 한다", "", memory.ScopeGlobal, true)
	gone := save(t, own, memory.KindRule, "검수는 전날에 한다", "", memory.ScopeGlobal, true)
	lapse := lapseReplica(t, own, c)
	resume(t, own, &c)
	later(own, time.Hour)
	// 시작 뒤에 핵심에 올라 이 컴퓨터의 묶음에는 없다: 이 컴퓨터의 원장 자리는 옮겨지지 않는다
	for _, m := range []memory.Memory{back, gone} {
		if _, err := own.Pin(m.ID, memory.Who{Actor: memory.ActorUser}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := own.Save(memory.SaveInput{Kind: memory.KindRule, Title: "배포와 검수는 오후에 한다", Topic: "배포 시각", Supersedes: []string{back.ID, gone.ID},
		Session: "s-other", Who: by("s-other", "배포와 검수는 오후에 한다"), Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "배포와 검수는 오후에 한다"}}); err != nil {
		t.Fatal(err)
	}
	// 살린 것은 대체가 풀려 새 묶음이 옛 값을 싣는다
	if _, err := own.RestoreVersion(back.ID, 2, memory.Who{Actor: memory.ActorUser}); err != nil {
		t.Fatal(err)
	}
	lapse()
	if got := resume(t, own, &c); !slices.Contains(got.MemoryIDs, back.ID) || slices.Contains(got.MemoryIDs, gone.ID) {
		t.Fatalf("준비가 어긋났습니다\n%s", got.Text)
	}
	if got := askBoth(t, own, &c).Text; !strings.Contains(got, "대체됨 — "+back.Title) {
		t.Fatalf("%s", got)
	}
}

// 바뀌거나 지워진 기억이 사본에 있으면, 새 묶음이 반영한 사본의 다른 바뀜(핵심에서 내림)은 다시 알리지 않는다.
func TestSessionBundles_바뀐_기억이_있는_공간의_바뀜은_다시_알리지_않는다(t *testing.T) {
	for _, tc := range []struct {
		name      string
		connected bool // 시작할 때 연결했다. 아니면 이어 열 때 사본 묶음을 처음 만든다
		deleted   bool
	}{{"치움", true, false}, {"완전 삭제", true, true}, {"처음 만드는 사본 묶음", false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			own := store(t)
			c := cloudOf(t, own)
			a := pinned(t, own, memory.SaveInput{Title: "답은 존댓말로 한다"})
			down := pinned(t, own, memory.SaveInput{Title: "보고는 한글로 쓴다"})
			at := &c
			if !tc.connected {
				at = nil
			}
			resume(t, own, at)
			later(own, time.Hour)
			move(t, own, c, a.ID, down.ID)
			if _, err := c.Store.Unpin(down.ID, by("s-other", "핵심에서 내려")); err != nil {
				t.Fatal(err)
			}
			if tc.deleted {
				forget(t, c.Store, a)
			} else if _, err := c.Store.SetState(a.ID, memory.StateRemoved, "치움"); err != nil {
				t.Fatal(err)
			}
			resume(t, own, &c)
			if got := askBoth(t, own, &c).Text; strings.Contains(got, "상시 핵심 바뀜") {
				t.Fatalf("%s", got)
			}
		})
	}
}
