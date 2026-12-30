package memory

// 앱의 변경과 컴퓨터의 되돌리기가 섞인 차례들. 컴퓨터가 되돌려도 앱의 글은 사용자의 말로 읽히지 않고, 앱이 치우거나 대체했다가 제 손으로
// 되살린 사용자의 글은 사용자의 말로 남으며, 앱이 아닌 쪽이 치운 것을 앱이 되살리면 AI의 것이 된다. 붙인 인용을 거두면 그것을 대신한
// 사본도 함께 간다.

import (
	"errors"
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

func (h hand) remove(id string) string {
	h.t.Helper()
	return h.update(UpdateInput{ID: id, State: ptr(StateRemoved)})
}

// revived fails t unless memory m is current again as it was, with the grade of the user's own words when owner says so and
// its words kept either way.
func revived(t *testing.T, s *Store, m Memory, owner bool) {
	t.Helper()
	got := mustGet(t, s, m.ID)
	if got.State != StateCurrent || !sameSaying(got, m) || ofUser(t, got) != owner {
		t.Errorf("되살아난 것: %q %q, 등급 %q, 출처 %+v", got.State, got.Body, got.Trust, got.Sources)
	}
	if !slices.ContainsFunc(got.Sources, func(src Source) bool { return src.Excerpt == m.Sources[0].Excerpt }) {
		t.Errorf("사용자의 말이 남지 않았다: %+v", got.Sources)
	}
}

func TestGuardedUndo_앱이_아닌_쪽이_치운_것을_앱이_되살리면_낮춘다(t *testing.T) {
	newer := func(topic string, more func(in *SaveInput)) func(pc hand) (string, string) {
		return func(pc hand) (string, string) {
			in := userSays(KindRule, "배포는 금요일에만 한다", topic)
			more(&in)
			n, change := pc.save(in)
			return change, n.ID
		}
	}
	for name, c := range map[string]struct {
		away func(id string) func(pc hand) (change, newer string)
	}{
		"컴퓨터가 치움": {away: func(id string) func(pc hand) (string, string) {
			return func(pc hand) (string, string) { return pc.remove(id), "" }
		}},
		"사람이 치움": {away: func(id string) func(pc hand) (string, string) {
			return func(pc hand) (string, string) {
				_, rep, err := pc.s.UpdateWith(UpdateInput{ID: id, State: ptr(StateRemoved), Who: Who{Actor: ActorUser, Channel: ChannelCLI, Session: "s-pc"}})
				if err != nil {
					pc.t.Fatal(err)
				}
				return rep.ChangeID, ""
			}
		}},
		"같은 주제로 대체": {away: func(string) func(pc hand) (string, string) { return newer("배포", func(*SaveInput) {}) }},
		"지목해 대체": {away: func(id string) func(pc hand) (string, string) {
			return newer("새 주제", func(in *SaveInput) { in.Supersedes = []string{id} })
		}},
	} {
		for how, back := range map[string]func(app hand, m Memory, change string) string{
			"버전을 되살림":   func(app hand, m Memory, _ string) string { return app.restore(m.ID, m.Version) },
			"그 변경을 되돌림": func(app hand, _ Memory, change string) string { return app.revert(change) },
			"상태를 고침": func(app hand, m Memory, _ string) string {
				return app.update(UpdateInput{ID: m.ID, State: ptr(StateCurrent)})
			},
			"세션을 되돌림": func(app hand, _ Memory, _ string) (change string) {
				app.do(func(who Who) error {
					r, err := app.s.RevertSession("s-pc", who)
					change = r.ChangeID
					return err
				})
				return change
			},
		} {
			t.Run(name+"/"+how, func(t *testing.T) {
				s, m := ruled(t)
				pc, app := hand{t: t, s: s}, hand{t: t, s: s, app: true}
				away, newID := c.away(m.ID)(pc)
				was := mustGet(t, s, m.ID)
				if was.State == StateCurrent || !ofUser(t, was) {
					t.Fatalf("치운 뒤: %q %+v", was.State, was.Sources)
				}
				change := back(app, m, away)
				revived(t, s, m, false)
				// 컴퓨터가 앱의 변경을 되돌리면 상태와 글과 출처가 함께 돌아오고, 대체했던 새 기억이 다시 현재값이다
				undone := pc.revert(change)
				if got := mustGet(t, s, m.ID); got.State != was.State || !sameSaying(got, was) || !ofUser(t, got) || !slices.Equal(got.Sources, was.Sources) {
					t.Errorf("앱의 변경을 되돌린 뒤: %q %q %+v", got.State, got.Body, got.Sources)
				}
				if newID != "" {
					if got := mustGet(t, s, newID); got.State != StateCurrent || !ofUser(t, got) {
						t.Errorf("대체했던 기억: %q %+v", got.State, got.Sources)
					}
				}
				// 앱이 그 되돌림을 되돌려도, 제가 되살린 것을 물렸다가 다시 되살려도 같다
				again := app.revert(undone)
				revived(t, s, m, false)
				app.revert(again)
				if got := mustGet(t, s, m.ID); got.State != was.State || !slices.Equal(got.Sources, was.Sources) {
					t.Errorf("앱이 제가 되살린 것을 물린 뒤: %q %+v", got.State, got.Sources)
				}
				app.restore(m.ID, m.Version)
				revived(t, s, m, false)
			})
		}
	}
}

// 하루 정리가 치운 것도 앱이 치운 것이 아니다.
func TestGuardedUndo_하루_정리가_치운_것을_앱이_되살리면_낮춘다(t *testing.T) {
	s := supStore(t)
	in := userSays(KindRule, "이번 주에는 배포하지 않는다", "이번 주 배포")
	in.Retention = RetentionVolatile
	m, _ := mustSave(t, s, in)
	m = mustGet(t, s, m.ID)
	s.Now = func() time.Time { return time.UnixMilli(m.ExpiresAt).Add(time.Hour) }
	if res, err := s.ReviewDue(); err != nil || res.Expired != 1 {
		t.Fatal(res, err)
	}
	// 끝나는 날이 그대로여도 치운 쪽을 본다: 되살린 것이 말한 날까지만 보이게 해도 같다
	s.Now = func() time.Time { return time.UnixMilli(m.ExpiresAt).Add(-time.Hour) }
	hand{t: t, s: s, app: true}.restore(m.ID, m.Version)
	revived(t, s, m, false)
}

// 앱과 컴퓨터가 번갈아 치우고 되살리면 마지막으로 치운 쪽을 따른다. 앱이 제가 되살린 것을 물린 것은 치운 것이 아니라 앞의 상태를 도로 놓은
// 것이다.
func TestGuardedUndo_번갈아_치우고_되살리면_마지막으로_치운_쪽을_따른다(t *testing.T) {
	back := func(h hand, m Memory) string { return h.restore(m.ID, m.Version) }
	for name, c := range map[string]struct {
		steps func(pc, app hand, m Memory)
		want  bool
	}{
		"컴퓨터, 앱": {func(pc, app hand, m Memory) {
			pc.remove(m.ID)
			back(pc, m)
			app.remove(m.ID)
			back(app, m)
		}, true},
		"앱, 컴퓨터": {func(pc, app hand, m Memory) {
			app.remove(m.ID)
			back(pc, m)
			pc.remove(m.ID)
			back(app, m)
		}, false},
		"앱, 앱": {func(_, app hand, m Memory) {
			app.remove(m.ID)
			back(app, m)
			app.remove(m.ID)
			back(app, m)
		}, true},
		"컴퓨터가 치운 것을 되살리고 제가 치움": {func(pc, app hand, m Memory) {
			pc.remove(m.ID)
			back(app, m)
			app.remove(m.ID)
			back(app, m)
		}, false},
		"제가 되살린 것을 물리고 되살림": {func(pc, app hand, m Memory) {
			pc.remove(m.ID)
			app.revert(back(app, m))
			back(app, m)
		}, false},
		"제가 되돌린 것을 거듭 물리고 되살림": {func(pc, app hand, m Memory) {
			app.revert(app.revert(app.revert(app.revert(pc.remove(m.ID)))))
			back(app, m)
		}, false},
		"제가 치운 것을 거듭 물리고 되살림": {func(_, app hand, m Memory) {
			app.revert(app.revert(app.remove(m.ID)))
			back(app, m)
		}, true},
		"컴퓨터가 되살린 것을 앱이 물리고 되살림": {func(pc, app hand, m Memory) {
			pc.remove(m.ID)
			app.revert(back(pc, m))
			back(app, m)
		}, true},
		"컴퓨터가 앱의 치움을 도로 놓음": {func(pc, app hand, m Memory) {
			pc.revert(pc.revert(app.remove(m.ID)))
			back(app, m)
		}, false},
		"앱이 되살린 것을 컴퓨터가 물리고 앱이 되살림": {func(pc, app hand, m Memory) {
			pc.remove(m.ID)
			pc.revert(back(app, m))
			back(app, m)
		}, false},
		"앱이 되살린 것을 컴퓨터가 물리고 되살림": {func(pc, app hand, m Memory) {
			pc.remove(m.ID)
			pc.revert(back(app, m))
			back(pc, m)
		}, true},
		"제 새 기억으로 다시 대체하고 물림": {func(pc, app hand, m Memory) { // 이미 치워진 것을 대체해도 치운 쪽은 그대로다
			pc.remove(m.ID)
			in := aiLearns(KindRule, "배포는 언제나 한다", "새 주제")
			in.Supersedes = []string{m.ID}
			app.save(in)
			back(app, m)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, m := ruled(t)
			c.steps(hand{t: t, s: s}, hand{t: t, s: s, app: true}, m)
			revived(t, s, m, c.want)
		})
	}
}

// 앱이 되살린 기억에 사용자의 인용이 뒤늦게 돌아와도 같다: 앱이 뗐다 붙인 것으로 등급이 오르지 않는다. 되살린 뒤에 컴퓨터가 붙인 인용은
// 그 컴퓨터가 고른 것이다.
func TestGuardedUndo_앱이_되살린_기억에_돌아온_인용도_낮춘다(t *testing.T) {
	back := func(h hand, id string) { h.t.Helper(); h.restore(id, 1) }
	for name, c := range map[string]struct {
		steps func(pc, app hand, id string)
		want  bool
	}{
		"떼고, 되살리고, 붙임": {func(pc, app hand, id string) {
			off := app.revert(pc.quote(id))
			pc.remove(id)
			back(app, id)
			app.revert(off)
		}, false},
		"되살리고, 떼고, 붙임": {func(pc, app hand, id string) {
			added := pc.quote(id)
			pc.remove(id)
			back(app, id)
			app.revert(app.revert(added))
		}, false},
		"되살리고, 컴퓨터가 떼고 붙임": {func(pc, app hand, id string) {
			added := pc.quote(id)
			pc.remove(id)
			back(app, id)
			pc.revert(pc.revert(added))
		}, false},
		"떼고, 되살리고, 치우고, 붙이고, 되살림": {func(pc, app hand, id string) {
			off := app.revert(pc.quote(id))
			pc.remove(id)
			back(app, id)
			app.remove(id)
			app.revert(off)
			back(app, id)
		}, false},
		"치운 것에서 떼고, 되살리고, 붙임": {func(pc, app hand, id string) {
			added := pc.quote(id)
			pc.remove(id)
			off := app.revert(added)
			back(app, id)
			app.revert(off)
		}, false},
		"되살린 뒤에 컴퓨터가 붙인 것을 떼고 붙임": {func(pc, app hand, id string) {
			pc.remove(id)
			back(app, id)
			app.revert(app.revert(pc.quote(id)))
		}, true},
		"되살린 뒤에 컴퓨터가 붙인 것을 앱이 치웠다 되살림": {func(pc, app hand, id string) {
			pc.remove(id)
			back(app, id)
			pc.quote(id)
			app.remove(id)
			back(app, id)
		}, true},
		"떼고, 컴퓨터가 치우고, 붙이고, 컴퓨터가 되살림": {func(pc, app hand, id string) {
			off := app.revert(pc.quote(id))
			pc.remove(id)
			app.revert(off)
			back(pc, id)
		}, true},
		"떼고, 되살린 것을 원장이 말하지 않고, 붙임": {func(pc, app hand, id string) {
			off := app.revert(pc.quote(id))
			pc.remove(id)
			if _, err := app.s.DB().Exec(`DELETE FROM ledger WHERE id=?`, app.restore(id, 1)); err != nil {
				app.t.Fatal(err)
			}
			app.revert(off)
		}, false},
		"떼고, 컴퓨터가 치웠다 되살리고, 붙임": {func(pc, app hand, id string) {
			off := app.revert(pc.quote(id))
			pc.remove(id)
			back(pc, id)
			app.revert(off)
		}, true},
		"앱이 되살린 것을 컴퓨터가 치웠다 되살린 뒤에 붙임": {func(pc, app hand, id string) {
			off := app.revert(pc.quote(id))
			pc.remove(id)
			back(app, id)
			pc.remove(id)
			back(pc, id)
			app.revert(off)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			pc, app, id := learned(t, false, textPC)
			c.steps(pc, app, id)
			got := mustGet(t, pc.s, id)
			if got.State != StateCurrent || got.Body != textPC || ofUser(t, got) != c.want {
				t.Errorf("%q %q, 등급 %q, 출처 %+v", got.State, got.Body, got.Trust, got.Sources)
			}
			if !slices.ContainsFunc(got.Sources, func(src Source) bool { return src.Excerpt == wordsSaid }) {
				t.Errorf("사용자의 말이 남지 않았다: %+v", got.Sources)
			}
		})
	}
}

// 누가 치웠는지 원장이 말하지 않으면 앱이 치운 것으로 보지 않는다.
func TestGuardedUndo_누가_치웠는지_모르면_낮춘다(t *testing.T) {
	for name, forget := range map[string]string{
		"앱의 표시가 없는 줄": `UPDATE ledger SET before=json_remove(before,'$.app') WHERE id=?`,
		"비워진 줄":       `UPDATE ledger SET before='{}' WHERE id=?`,
		"없는 줄":        `DELETE FROM ledger WHERE id=?`,
	} {
		t.Run(name, func(t *testing.T) {
			s, m := ruled(t)
			app := hand{t: t, s: s, app: true}
			// 앞의 것도 앱이 치웠다: 지워진 줄 대신 그 줄을 보면 안 된다
			app.remove(m.ID)
			app.restore(m.ID, m.Version)
			away := app.remove(m.ID)
			if _, err := s.DB().Exec(forget, away); err != nil {
				t.Fatal(err)
			}
			app.restore(m.ID, m.Version)
			revived(t, s, m, false)
		})
	}
	for name, forget := range map[string]string{
		"버전이 지워짐":   `DELETE FROM memory_versions WHERE memory_id=? AND version=?`,
		"버전이 깨짐":    `UPDATE memory_versions SET snapshot='{' WHERE memory_id=? AND version=?`,
		"상태가 없는 버전": `UPDATE memory_versions SET snapshot=json_remove(snapshot,'$.state') WHERE memory_id=? AND version=?`,
	} {
		t.Run(name, func(t *testing.T) {
			s, m := ruled(t)
			pc, app := hand{t: t, s: s}, hand{t: t, s: s, app: true}
			pc.remove(m.ID)
			app.revert(app.restore(m.ID, m.Version))
			if _, err := s.DB().Exec(forget, m.ID, m.Version+1); err != nil {
				t.Fatal(err)
			}
			app.restore(m.ID, m.Version)
			revived(t, s, m, false)
		})
	}
}

// 지키는 기억은 낮추기에 앞서 거절한다: 되살리면 지키는 기억이 되는 것과, 지키는 새 기억을 밀어내는 것.
func TestGuardedUndo_지키는_기억이_걸리면_되살리지_못한다(t *testing.T) {
	for name, c := range map[string]struct {
		old, newer func(in *SaveInput)
		want       error
	}{
		"도구가 달린 기억":       {func(in *SaveInput) { in.Tools = []string{"Bash"} }, func(*SaveInput) {}, ErrKeepTools},
		"핵심이던 기억":         {func(in *SaveInput) { in.Pin = true }, nil, ErrKeepCore},
		"새 기억에 도구가 달림":    {func(*SaveInput) {}, func(in *SaveInput) { in.Tools = []string{"Bash"} }, ErrKeepTools},
		"새 기억이 핵심에 올라 있음": {func(*SaveInput) {}, func(in *SaveInput) { in.Pin = true }, ErrKeepCore},
	} {
		t.Run(name, func(t *testing.T) {
			s := supStore(t)
			pc := hand{t: t, s: s}
			in := userSays(KindRule, ruleSaid, "배포")
			c.old(&in)
			m, _ := pc.save(in)
			m = mustGet(t, s, m.ID)
			if c.newer == nil {
				pc.remove(m.ID)
			} else {
				in := userSays(KindRule, "배포는 금요일에만 한다", "배포")
				c.newer(&in)
				pc.save(in)
			}
			before := everyMemory(t, s)
			asApp(s, func() {
				if _, err := s.RestoreVersion(m.ID, m.Version, byApp); !errors.Is(err, c.want) {
					t.Errorf("되살림: %v, 바란 것 %v", err, c.want)
				}
			})
			for _, was := range before {
				if is := mustGet(t, s, was.ID); is.Version != was.Version || is.State != was.State || !slices.Equal(is.Sources, was.Sources) {
					t.Errorf("거절했는데 바뀌었다: %+v", is)
				}
			}
		})
	}
}
