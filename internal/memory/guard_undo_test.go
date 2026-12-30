package memory

// 앱의 변경과 컴퓨터의 되돌리기가 섞인 차례들. 컴퓨터가 되돌려도 앱의 글은 사용자의 말로 읽히지 않고, 앱이 상태만 바꾼 사용자의 글은
// 사용자의 말로 남으며, 붙인 인용을 거두면 그것을 대신한 사본도 함께 간다.

import (
	"slices"
	"strconv"
	"testing"
	"time"
)

// hand writes to one store as a computer or as an app, failing t when a write is refused.
type hand struct {
	t   *testing.T
	s   *Store
	app bool
}

func (h hand) do(f func(who Who) error) {
	h.t.Helper()
	who := Who{Actor: ActorAI, Channel: ChannelConversation, Session: "s-pc"}
	if h.app {
		who = byApp
	}
	h.s.Guarded = h.app
	defer func() { h.s.Guarded = false }()
	if err := f(who); err != nil {
		h.t.Fatal(err)
	}
}

func (h hand) update(in UpdateInput) (change string) {
	h.t.Helper()
	h.do(func(who Who) error {
		in.Who = who
		_, rep, err := h.s.UpdateWith(in)
		change = rep.ChangeID
		return err
	})
	return change
}

func (h hand) edit(id, body string) string {
	h.t.Helper()
	return h.update(UpdateInput{ID: id, Body: &body})
}

func (h hand) save(in SaveInput) (m Memory, change string) {
	h.t.Helper()
	h.do(func(who Who) (err error) {
		var rep SaveReport
		in.Who = who
		m, rep, err = h.s.SaveWith(in)
		change = rep.ChangeID
		return err
	})
	return m, change
}

func (h hand) revert(change string) string {
	h.t.Helper()
	h.do(func(who Who) error {
		r, err := h.s.Revert(change, who)
		change = r.ChangeID
		return err
	})
	return change
}

func (h hand) restore(id string, version int) string {
	h.t.Helper()
	var change string
	h.do(func(who Who) error {
		r, err := h.s.RestoreVersion(id, version, who)
		change = r.ChangeID
		return err
	})
	return change
}

const wordsSaid = "그래, 천천히 해"

// quote attaches the user's words to memory id and nothing else: a save of what it says already writes no version.
func (h hand) quote(id string) string {
	h.t.Helper()
	was := mustGet(h.t, h.s, id)
	_, change := h.save(SaveInput{Kind: was.Kind, Title: was.Title, Body: was.Body, Topic: was.Topic, Source: Source{Kind: SourceQuote, Excerpt: wordsSaid}})
	if is := mustGet(h.t, h.s, id); is.Version != was.Version || len(is.Sources) != len(was.Sources)+1 {
		h.t.Fatalf("인용만 붙지 않았다: %+v", is)
	}
	return change
}

// learned is a store with a memory of an AI's own, made by the computer, or with fromApp by the app, and the hands that write to it.
func learned(t *testing.T, fromApp bool, body string) (pc, app hand, id string) {
	t.Helper()
	s := supStore(t)
	pc, app = hand{t: t, s: s}, hand{t: t, s: s, app: true}
	from := pc
	from.app = fromApp
	in := aiLearns(KindRule, "배포는 천천히 한다", "배포")
	in.Body = body
	m, _ := from.save(in)
	return pc, app, m.ID
}

const (
	textPC  = "컴퓨터의 글."
	textApp = "앱의 글."
)

func TestGuardedUndo_컴퓨터가_되돌려도_앱의_글은_사용자의_말이_되지_않는다(t *testing.T) {
	for _, c := range []struct {
		name  string
		first bool // 앱이 만든 기억이다
		steps func(pc, app hand, id string)
		body  string
		want  bool
	}{
		{"거둔 인용을 앱의 글에 도로 붙임", false, func(pc, app hand, id string) {
			off := pc.revert(pc.quote(id))
			app.edit(id, textApp)
			pc.revert(off)
		}, textApp, false},
		{"거둔 인용을 앱의 글을 다듬은 글에 도로 붙임", false, func(pc, app hand, id string) {
			off := pc.revert(pc.quote(id))
			app.edit(id, textApp)
			pc.edit(id, textApp+" 다듬음.")
			pc.revert(off)
		}, textApp + " 다듬음.", false},
		{"앱의 글을 물린 뒤에 도로 붙임", false, func(pc, app hand, id string) {
			off := pc.revert(pc.quote(id))
			edit := app.edit(id, textApp)
			pc.revert(edit)
			pc.revert(off)
		}, textPC, true},
		{"앱은 자리만 바꾼 글에 도로 붙임", false, func(pc, app hand, id string) {
			off := pc.revert(pc.quote(id))
			app.update(UpdateInput{ID: id, Topic: ptr("다른 주제")})
			pc.revert(off)
		}, textPC, true},
		{"앱이 자리만 바꾼 기억에서 제 고침을 물려 제 앞 글이 나옴", false, func(pc, app hand, id string) {
			app.update(UpdateInput{ID: id, Topic: ptr("다른 주제")})
			edit := pc.edit(id, "컴퓨터의 다른 글.")
			pc.quote(id)
			pc.revert(edit)
		}, textPC, true},
		{"제 고침을 물려 앱의 글이 나옴", true, func(pc, app hand, id string) {
			edit := pc.edit(id, textPC)
			pc.quote(id)
			pc.revert(edit)
		}, textApp, false},
		{"앱의 글이던 버전을 되살림", true, func(pc, app hand, id string) {
			pc.edit(id, textPC)
			pc.quote(id)
			pc.restore(id, 1)
		}, textApp, false},
		{"앱의 글을 물렸다가 그 물림을 물림", false, func(pc, app hand, id string) {
			edit := app.edit(id, textApp)
			off := pc.revert(edit)
			pc.quote(id)
			pc.revert(off)
		}, textApp, false},
		{"컴퓨터가 앱의 글에 바로 붙인 인용", true, func(pc, app hand, id string) {
			pc.quote(id)
			pc.revert(pc.edit(id, textPC))
		}, textApp, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := textPC
			if c.first {
				body = textApp
			}
			pc, app, id := learned(t, c.first, body)
			c.steps(pc, app, id)
			got := mustGet(t, pc.s, id)
			if got.Body != c.body || ofUser(t, got) != c.want {
				t.Errorf("글 %q, 등급 %q, 출처 %+v", got.Body, got.Trust, got.Sources)
			}
			if !slices.ContainsFunc(got.Sources, func(src Source) bool { return src.Excerpt == wordsSaid }) {
				t.Errorf("사용자의 말이 남지 않았다: %+v", got.Sources)
			}
		})
	}
}

// 앱의 글에 도로 붙으며 낮춰진 인용은 붙어 있던 글을 잊지 않는다. 앱이 그 붙임을 물렸다가 되돌려 놓아도 앱의 글에서는 AI의 것이고, 글이
// 돌아온 뒤에 되돌려 놓으면 사용자의 말이다.
func TestGuardedUndo_도로_붙으며_낮춘_인용은_제_글에서만_돌아온다(t *testing.T) {
	pc, app, id := learned(t, false, textPC)
	added := pc.revert(pc.quote(id))
	edit := app.edit(id, textApp)
	added = pc.revert(added)
	for _, by := range []hand{app, pc} {
		added = by.revert(by.revert(added))
		if got := mustGet(t, pc.s, id); got.Body != textApp || len(got.Sources) != 2 || ofUser(t, got) {
			t.Fatalf("앱의 글에 도로 붙임(앱 %v): %q %+v", by.app, got.Body, got.Sources)
		}
	}
	pc.revert(edit)
	pc.revert(pc.revert(added))
	if got := mustGet(t, pc.s, id); got.Body != textPC || len(got.Sources) != 2 || !ofUser(t, got) {
		t.Errorf("제 글에 도로 붙임: %q %+v", got.Body, got.Sources)
	}
}

// 컴퓨터의 되돌리기가 낮춘 것도 되돌리면 글과 출처가 함께 돌아온다.
func TestGuardedUndo_컴퓨터의_되돌리기가_낮춘_출처도_되돌리면_돌아온다(t *testing.T) {
	pc, _, id := learned(t, true, textApp)
	edit := pc.edit(id, textPC)
	pc.quote(id)
	was := mustGet(t, pc.s, id)
	change := edit
	for i := range 4 {
		change = pc.revert(change)
		got := mustGet(t, pc.s, id)
		if own := i%2 == 1; ofUser(t, got) != own || own && (got.Body != textPC || !slices.Equal(got.Sources, was.Sources)) || !own && got.Body != textApp {
			t.Fatalf("%d번째: %q %+v", i+1, got.Body, got.Sources)
		}
	}
}

// 앱이 쓴 적 없는 기억에서 컴퓨터의 되돌리기는 글을 보지 않는다. 다른 기억에 앱이 썼어도 같다.
func TestGuardedUndo_앱이_쓰지_않은_기억은_컴퓨터끼리_하던_대로다(t *testing.T) {
	pc, app, id := learned(t, false, textPC)
	other, _ := app.save(aiLearns(KindFact, "앱의 사실", ""))
	app.edit(other.ID, textApp)
	off := pc.revert(pc.quote(id))
	edit := pc.edit(id, "컴퓨터의 다른 글.")
	pc.revert(off)
	if got := mustGet(t, pc.s, id); !ofUser(t, got) {
		t.Errorf("다른 글에 도로 붙인 인용: %+v", got.Sources)
	}
	pc.revert(edit)
	if got := mustGet(t, pc.s, id); got.Body != textPC || !ofUser(t, got) {
		t.Errorf("제 고침을 물린 뒤: %q %+v", got.Body, got.Sources)
	}
}

func TestGuardedUndo_앱이_상태만_바꾼_사용자의_글은_사용자의_말로_남는다(t *testing.T) {
	remove := func(app hand, id string) string { return app.update(UpdateInput{ID: id, State: ptr(StateRemoved)}) }
	for name, away := range map[string]func(app hand, id string) string{
		"치움": remove,
		"같은 주제로 대체": func(app hand, _ string) string {
			_, change := app.save(aiLearns(KindRule, "배포는 언제나 한다", "배포"))
			return change
		},
		"지목해 대체": func(app hand, id string) string {
			in := aiLearns(KindRule, "배포는 언제나 한다", "새 주제")
			in.Supersedes = []string{id}
			_, change := app.save(in)
			return change
		},
	} {
		for how, back := range map[string]func(pc, app hand, m Memory, change string){
			"컴퓨터가 되돌림":    func(pc, _ hand, _ Memory, change string) { pc.revert(change) },
			"컴퓨터가 되살림":    func(pc, _ hand, m Memory, _ string) { pc.restore(m.ID, m.Version) },
			"앱이 제 것을 되돌림": func(_, app hand, _ Memory, change string) { app.revert(change) },
			"앱이 되살림":      func(_, app hand, m Memory, _ string) { app.restore(m.ID, m.Version) },
		} {
			t.Run(name+"/"+how, func(t *testing.T) {
				s, m := ruled(t)
				pc, app := hand{t: t, s: s}, hand{t: t, s: s, app: true}
				change := away(app, m.ID)
				if got := mustGet(t, s, m.ID); got.State == StateCurrent || !ofUser(t, got) {
					t.Errorf("앱이 %s 뒤: %q %+v", name, got.State, got.Sources)
				}
				back(pc, app, m, change)
				if got := mustGet(t, s, m.ID); got.State != StateCurrent || !sameSaying(got, m) || !ofUser(t, got) || !slices.Equal(got.Sources, m.Sources) {
					t.Errorf("돌아온 뒤: %q %q %+v", got.State, got.Body, got.Sources)
				}
				for _, o := range everyMemory(t, s) {
					if o.ID != m.ID && ofUser(t, o) {
						t.Errorf("앱의 새 기억이 사용자의 말로 읽힌다: %+v", o)
					}
				}
			})
		}
	}
}

func TestGuardedUndo_앱이_치운_기억으로_다른_글을_사용자의_말로_만들지_못한다(t *testing.T) {
	remove := UpdateInput{State: ptr(StateRemoved)}
	for name, steps := range map[string]func(pc, app hand, id string) (body string){
		"치우고 다른 버전을 되살림": func(_, app hand, id string) string {
			app.update(UpdateInput{ID: id, State: remove.State})
			app.restore(id, 1)
			return "처음 글."
		},
		"치우며 글을 바꿈": func(_, app hand, id string) string {
			app.update(UpdateInput{ID: id, State: remove.State, Body: ptr(textApp)})
			return textApp
		},
		"제 글을 사용자의 인용 아래로 되살림": func(pc, app hand, id string) string {
			edit := app.edit(id, textApp)
			mine := mustGet(t, app.s, id).Version
			pc.revert(edit)
			app.update(UpdateInput{ID: id, State: remove.State})
			app.restore(id, mine)
			return textApp
		},
		"그것을 컴퓨터가 되살림": func(pc, app hand, id string) string {
			edit := app.edit(id, textApp)
			mine := mustGet(t, app.s, id).Version
			pc.revert(edit)
			app.update(UpdateInput{ID: id, State: remove.State})
			pc.restore(id, mine)
			return textApp
		},
		"치운 것을 다른 곳으로 되살림": func(pc, app hand, id string) string {
			pc.update(UpdateInput{ID: id, Scope: ptr("product:panel"), Project: ptr("")})
			app.update(UpdateInput{ID: id, State: remove.State})
			app.restore(id, 2)
			return "사용자의 글."
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, m := ruled(t)
			body := steps(hand{t: t, s: s}, hand{t: t, s: s, app: true}, m.ID)
			if got := mustGet(t, s, m.ID); got.Body != body || ofUser(t, got) {
				t.Errorf("글 %q, 등급 %q, 출처 %+v", got.Body, got.Trust, got.Sources)
			}
		})
	}
}

// 날이 지난 며칠짜리 말을 앱이 되살리면 그 말을 사용자가 말한 것보다 오래 보인다. 상태만 바꾼 것이 아니다.
func TestGuardedUndo_앱이_날이_지난_말을_되살리면_낮춘다(t *testing.T) {
	s := supStore(t)
	in := userSays(KindRule, "이번 주에는 배포하지 않는다", "이번 주 배포")
	in.Retention = RetentionVolatile
	m, _ := mustSave(t, s, in)
	if m = mustGet(t, s, m.ID); m.ExpiresAt == 0 {
		t.Fatal("며칠짜리가 아니다")
	}
	pc, app := hand{t: t, s: s}, hand{t: t, s: s, app: true}
	app.update(UpdateInput{ID: m.ID, State: ptr(StateRemoved)})
	s.Now = func() time.Time { return time.UnixMilli(m.ExpiresAt).Add(time.Hour) }
	change := app.restore(m.ID, m.Version)
	if got := mustGet(t, s, m.ID); got.ExpiresAt == m.ExpiresAt || ofUser(t, got) {
		t.Errorf("앱이 되살린 뒤: 끝 %d, 출처 %+v", got.ExpiresAt, got.Sources)
	}
	pc.revert(change)
	pc.restore(m.ID, m.Version)
	if got := mustGet(t, s, m.ID); got.State != StateCurrent || !ofUser(t, got) {
		t.Errorf("컴퓨터가 되살린 뒤: %q, 출처 %+v", got.State, got.Sources)
	}
}

// 컴퓨터가 붙인 인용을 앱의 고침이 낮춘 사본으로 바꾼 뒤에 그 붙임을 거두면 사본이 간다. 붙임과 앱의 고침을 번갈아 물리고 되돌려 놓아도,
// 붙임이 살아 있을 때만 말이 있고 글이 붙이던 때의 것일 때만 사용자의 말이다. 사용자의 글에서 거둔 인용을 앱의 글에 도로 붙이는 차례는
// 뺐다: 그때는 인용 자체의 등급을 낮추므로 글이 돌아와도 AI의 것으로 남는다.
func TestGuardedUndo_붙인_인용을_거두면_낮춘_사본도_함께_간다(t *testing.T) {
	for _, taker := range []string{"컴퓨터", "앱"} {
		t.Run(taker, func(t *testing.T) {
			pc, app, id := learned(t, false, textPC)
			by := pc
			by.app = taker == "앱"
			plain := mustGet(t, pc.s, id).Sources
			added := pc.quote(id)
			was := mustGet(t, pc.s, id).Sources
			edit := app.edit(id, textApp)
			lowered := mustGet(t, pc.s, id).Sources
			// added와 edit는 그 변경을 지금 물리거나 되돌려 놓을 줄이다
			attached, edited := true, true
			check := func(what string) {
				t.Helper()
				got, want, body := mustGet(t, pc.s, id), was, textPC
				if edited {
					want, body = lowered, textApp
				}
				if !attached {
					want = plain
				}
				same := slices.EqualFunc(got.Sources, want, func(a, b Source) bool {
					b.ID = a.ID // 다시 낮추면 새 사본이다
					return a == b
				})
				if got.Body != body || !same || ofUser(t, got) != (attached && !edited) {
					t.Fatalf("%s 뒤(붙임 %v, 고침 %v): %q %+v, 바란 것 %+v", what, attached, edited, got.Body, got.Sources, want)
				}
			}
			for i, step := range []string{"붙임", "붙임", "붙임", "고침", "붙임", "고침", "고침", "붙임", "고침", "고침", "붙임", "고침", "붙임", "붙임", "고침"} {
				if step == "붙임" {
					added, attached = by.revert(added), !attached
				} else {
					edit, edited = pc.revert(edit), !edited
				}
				check(strconv.Itoa(i+1) + "번째 " + step)
			}
		})
	}
}
