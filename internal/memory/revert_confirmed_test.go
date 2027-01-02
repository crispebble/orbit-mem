package memory

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 한 세션이 남긴 글을 다른 세션이 같은 글로 다시 저장하면 버전은 그대로고 근거만 늘어난다. 그 기억은 둘이 함께 말한 것이라, 앞 세션을
// 되돌린다고 치우지 않는다.

// saidBy는 세션마다 다른 근거를 댄 같은 글의 저장이다.
func saidBy(session string, in SaveInput) func(*Store) error {
	in.Source = Source{Kind: SourceWork, Ref: "작업 " + session}
	return saveIn(session, in)
}

func TestRevert_다른_세션이_근거를_더한_기억은_그대로_두고_까닭을_말한다(t *testing.T) {
	port := fact("배포 포트", "7070", "포트")
	for name, c := range map[string]struct {
		setUp func(*testing.T, *Store)
		line  func(*Store) error
		body  string
		to    int
	}{
		"만든 기억": {func(*testing.T, *Store) {}, saidBy("s-a", port), "7070", 0},
		"고친 기억": {func(t *testing.T, s *Store) { seedMemory(t, s, aID, port) }, saidBy("s-a", fact("배포 포트", "9090", "포트")), "9090", 1},
	} {
		for _, whole := range []bool{false, true} {
			t.Run(name+map[bool]string{false: " 변경 하나", true: " 세션"}[whole], func(t *testing.T) {
				s, clock := newTestStore(t)
				c.setUp(t, s)
				clock.t = clock.t.Add(time.Hour)
				line := changeBy(t, s, c.line)
				id := currentValuesOne(t, s)
				clock.t = clock.t.Add(time.Hour)
				confirmed := changeBy(t, s, saidBy("s-b", fact("배포 포트", c.body, "포트")))
				before, srcs := standingOf(t, s), sourceCount(t, s, id)

				undo := reverting(line)
				if whole {
					undo = revertingSession("s-a")
				}
				clock.t = clock.t.Add(time.Hour)
				err := undo(s)
				var conflict *RevertConflict
				if !errors.As(err, &conflict) {
					t.Fatalf("되돌리기가 %v, 거절이어야 한다", err)
				}
				if conflict.Change != line || conflict.Memory != id || conflict.Target != c.to || !conflict.Confirmed || !slices.Equal(conflict.Later, []string{confirmed}) {
					t.Errorf("까닭 %+v", conflict)
				}
				if msg := err.Error(); !strings.Contains(msg, id) || !strings.Contains(msg, confirmed) || !strings.Contains(msg, "another session") || strings.Contains(msg, "changed again") {
					t.Errorf("말한 까닭 %q", msg)
				}
				if got := standingOf(t, s); got != before || sourceCount(t, s, id) != srcs {
					t.Errorf("거절한 되돌리기가 기억을 바꿨다: %s, 앞 %s", got, before)
				}

				// 근거를 더한 저장을 먼저 되돌리면 그 기억은 다시 앞 세션만의 것이다
				doing(t, s, reverting(confirmed))
				if err := undo(s); err != nil {
					t.Errorf("근거를 거둔 뒤의 되돌리기: %v", err)
				}
				if m := getNow(t, s, id); m.Body == c.body && m.State == StateCurrent {
					t.Errorf("되돌리지 않았다: %+v", m)
				}
			})
		}
	}
}

func currentValuesOne(t *testing.T, s *Store) string {
	t.Helper()
	for id := range currentValues(t, s) {
		return id
	}
	t.Fatal("현재값이 없다")
	return ""
}

// 같은 세션의 다시 저장은 저 혼자 한 말이다. 서브에이전트의 저장도 그 세션의 것이고, 누가 했는지 모르는 둘은 서로 다르다고 하지 못한다.
func TestRevert_같은_세션이_다시_저장한_기억은_되돌린다(t *testing.T) {
	port := fact("배포 포트", "7070", "포트")
	for name, c := range map[string][2]string{"같은 세션": {"s-a", "s-a"}, "서브에이전트": {"s-a", "s-a/agent-1"}, "모르는 세션": {"", ""}} {
		for _, web := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "", true: " 웹 글"}[web], func(t *testing.T) {
				s, clock := newTestStore(t)
				first := saidBy(c[0], port)
				if web { // 다시 저장이 자리를 얻어 버전이 오른다
					first = saveIn(c[0], webFact(port.Title, port.Body, port.Topic))
				}
				line := changeBy(t, s, first)
				clock.t = clock.t.Add(time.Hour)
				again := port
				again.Source = Source{Kind: SourceWork, Ref: "또 한 일"}
				doing(t, s, saveIn(c[1], again))
				clock.t = clock.t.Add(time.Hour)
				doing(t, s, reverting(line))
				if now := currentValues(t, s); len(now) != 0 {
					t.Errorf("현재값 %v", now)
				}
			})
		}
	}
}

// 뒤의 확인이나 고침이 모두 제 세션의 것이면 거절하면서 없는 다른 세션을 말하지 않는다.
func TestRevert_제_확인으로_거절하면_다른_세션을_말하지_않는다(t *testing.T) {
	port := fact("배포 포트", "7070", "포트")
	quote := Source{Kind: SourceQuote, Excerpt: "포트는 7070이 맞다"}
	for name, c := range map[string]struct {
		later  []string // 그 글을 다시 고친 세션
		others bool
	}{
		"제 세션": {[]string{"s-a"}, false}, "제 서브에이전트": {[]string{"s-a/agent-1"}, false},
		"다른 세션": {[]string{"s-b"}, true}, "둘 다": {[]string{"s-a", "s-b"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			s, clock := newTestStore(t)
			line := changeBy(t, s, saidBy("s-a", port))
			id := currentValuesOne(t, s)
			var later []string
			for i, session := range c.later {
				clock.t = clock.t.Add(time.Hour)
				said := quote
				said.Excerpt += strings.Repeat(".", i)
				edit := UpdateInput{ID: id, Body: textOf("7070"), Sources: []Source{said}, Who: Who{Session: session, Actor: ActorAI}}
				later = append(later, changeBy(t, s, updateAs(edit)))
			}
			err := reverting(line)(s)
			var conflict *RevertConflict
			if !errors.As(err, &conflict) || !conflict.Confirmed {
				t.Fatalf("되돌리기가 %v, 확인된 글이라는 거절이어야 한다", err)
			}
			msg := err.Error()
			if got := strings.Contains(msg, "another session"); got != c.others || conflict.SameSession == c.others {
				t.Errorf("다른 세션을 말했는지 %v, 바라는 것 %v: %q", got, c.others, msg)
			}
			for _, l := range later {
				if !strings.Contains(msg, l) {
					t.Errorf("뒤의 변경 %s를 말하지 않았다: %q", l, msg)
				}
			}
			for _, l := range slices.Backward(later) { // 말한 대로 하면 되돌려진다
				doing(t, s, reverting(l))
			}
			doing(t, s, reverting(line))
		})
	}
}

// 세션 전체를 되돌릴 때 그 세션의 다시 저장은 함께 되돌리는 줄이다.
func TestRevertSession_제_다시_저장은_저를_막지_않는다(t *testing.T) {
	s, clock := newTestStore(t)
	port := fact("배포 포트", "7070", "포트")
	doing(t, s, saidBy("s-a", port))
	clock.t = clock.t.Add(time.Hour)
	port.Source = Source{Kind: SourceQuote, Excerpt: "포트는 7070이야"}
	doing(t, s, saveIn("s-a", port))
	doing(t, s, revertingSession("s-a"))
	if now := currentValues(t, s); len(now) != 0 {
		t.Errorf("현재값 %v", now)
	}
}

// 같은 세션이 웹 글을 다시 저장하며 자리의 옛 기억을 대체했으면 그 줄이 먼저다: 앞 줄만 되돌리면 옛 기억도 새 기억도 없는 주제가 된다.
func TestRevert_같은_세션의_다시_저장이_남을_대체했으면_그_줄부터다(t *testing.T) {
	s, clock := newTestStore(t)
	seedMemory(t, s, oldID, fact("옛 포트", "8080", "포트"))
	clock.t = clock.t.Add(time.Hour)
	line := changeBy(t, s, saveIn("s-a", webFact("배포 포트", "7070", "포트")))
	clock.t = clock.t.Add(time.Hour)
	doing(t, s, saidBy("s-a", fact("배포 포트", "7070", "포트")))
	before := standingOf(t, s)
	if err := reverting(line)(s); !errors.Is(err, ErrMemoryChanged) {
		t.Errorf("되돌리기가 %v, 거절이어야 한다", err)
	}
	if got := standingOf(t, s); got != before {
		t.Errorf("거절한 되돌리기가 바꿨다: %s, 앞 %s", got, before)
	}
	doing(t, s, revertingSession("s-a"))
	if got, want := standingOf(t, s), `[m-000000000001 옛 포트 "8080" 핵심=false agent]`; got != want {
		t.Errorf("세션을 되돌린 뒤 %s, 바라는 것 %s", got, want)
	}
}

// 끊긴 컴퓨터의 되돌리기도 같다. 남의 확인을 되돌리기 전에 했든 뒤에 했든 기억이 남고, 쓴 쪽에 알린다.
func TestLate_다른_세션이_근거를_더한_기억은_늦은_되돌리기에도_남는다(t *testing.T) {
	port := fact("배포 포트", "7070", "포트")
	for _, whole := range []bool{false, true} {
		for name, at := range map[string]time.Duration{"되돌리기 앞": h10 + 30*time.Minute, "되돌리기 뒤": h12} {
			for _, own := range []bool{false, true} {
				t.Run(name+map[bool]string{false: " 변경 하나", true: " 세션"}[whole]+map[bool]string{false: " 남", true: " 저"}[own], func(t *testing.T) {
					s, c := newTestStore(t)
					w, start := goOffline(t, s, c, 1), c.t
					save := w.pcs[0].writes(h10, bID, nil, saidBy("s-a", port))
					undo := reverting(save.late.Op)
					if whole {
						undo = revertingSession("s-a")
					}
					back := w.pcs[0].writes(h11, "", []string{bID}, undo)
					w.mustSend(save)
					c.t = start.Add(at)
					session := "s-b"
					if own {
						session = "s-a"
					}
					confirm := port
					confirm.Source = Source{Kind: SourceWork, Ref: "확인한 일"}
					doing(t, s, saveIn(session, confirm))
					w.mustSend(back)
					soundStore(t, s)
					if stays := len(currentValues(t, s)) == 1; stays == (own && at < h11) {
						t.Errorf("남았는지 %v", stays)
					} else if stays && sourceCount(t, s, bID) == 0 {
						t.Error("남은 기억의 근거가 없다")
					}
				})
			}
		}
	}
}

// 웹 글에 자리를 준 다시 저장도 같다. 되돌리면 그것이 대체한 옛 기억이 돌아와, 남이 확인한 기억을 밀어낸다.
func TestRevert_남이_확인한_기억을_옛_기억이_밀어내지_않는다(t *testing.T) {
	port := fact("배포 포트", "7070", "포트")
	s, clock := newTestStore(t)
	seedMemory(t, s, aID, webFact(port.Title, port.Body, port.Topic))
	clock.t = clock.t.Add(time.Hour)
	seedMemory(t, s, oldID, fact("옛 포트", "8080", "포트"))
	clock.t = clock.t.Add(time.Hour)
	w := goOffline(t, s, clock, 1)
	save := w.pcs[0].writes(h10, bID, []string{aID}, saidBy("s-a", port))
	back := w.pcs[0].writes(h11, "", []string{aID, oldID}, reverting(save.late.Op))
	w.mustSend(save)
	doing(t, s, saidBy("s-b", port))
	want := `[m-00000000000a 배포 포트 "7070" 핵심=false agent]`
	var conflict *RevertConflict
	if err := reverting(save.late.Op)(s); !errors.As(err, &conflict) || !conflict.Confirmed {
		t.Errorf("되돌리기가 %v, 거절이어야 한다", err)
	}
	if got := standingOf(t, s); got != want {
		t.Errorf("거절한 뒤 %s, 바라는 것 %s", got, want)
	}
	w.mustSend(back)
	soundStore(t, s)
	if got := standingOf(t, s); got != want {
		t.Errorf("늦은 되돌리기 뒤 %s, 바라는 것 %s", got, want)
	}
}

// 기억을 바꾸지 않은 줄(확인)은 남이 그 뒤에 근거를 더했어도 되돌린다: 남의 말이 사라지지 않는다.
func TestRevert_확인만_한_줄은_남의_근거가_막지_않는다(t *testing.T) {
	s, clock := newTestStore(t)
	port := fact("배포 포트", "7070", "포트")
	seedMemory(t, s, aID, port)
	clock.t = clock.t.Add(time.Hour)
	line := changeBy(t, s, reviewing(aID, 0))
	clock.t = clock.t.Add(time.Hour)
	doing(t, s, saidBy("s-b", port))
	before, srcs := standingOf(t, s), sourceCount(t, s, aID)
	doing(t, s, reverting(line))
	if got := standingOf(t, s); got != before || sourceCount(t, s, aID) != srcs {
		t.Errorf("되돌린 뒤 %s, 앞 %s", got, before)
	}
}

// 끊긴 컴퓨터가 세션을 되돌리는 사이 서버에서 남이 확인했으면, 그 글과 마지막 확인이 함께 남는다. 세션이 제 글을 다시 저장한 것이 남의
// 확인 앞이든 뒤든, 그새 다른 칸이 바뀌었든 같다.
func TestLate_남의_확인은_늦은_세션_되돌리기에도_재검토일과_함께_남는다(t *testing.T) {
	port := fact("배포 포트", "9090", "")
	for _, first := range []bool{false, true} {
		for _, pin := range []bool{false, true} {
			t.Run(fmt.Sprintf("남이 먼저=%v 그새 핵심=%v", first, pin), func(t *testing.T) {
				s, c := newTestStore(t)
				seedMemory(t, s, aID, fact("배포 포트", "7070", ""))
				w := goOffline(t, s, c, 1)
				edit := w.pcs[0].writes(h10, "", []string{aID}, editIn("s-1", UpdateInput{ID: aID, Body: textOf("9090")}))
				own := w.pcs[0].writes(h10+time.Minute, bID, []string{aID}, saidBy("s-1", port))
				undo := w.pcs[0].writes(h12, "", []string{aID}, revertingSession("s-1"))
				bodyIs(aID, "7070")(t, w.pcs[0].s)
				c.t = c.t.Add(h11)
				w.mustSend(edit)
				if first {
					doing(t, s, saidBy("s-2", port))
					w.mustSend(own)
				} else {
					w.mustSend(own)
					doing(t, s, saidBy("s-2", port))
				}
				if pin {
					doing(t, s, pinning(aID, true))
				}
				at := getNow(t, s, aID).ReviewAt
				c.t = c.t.Add(24 * time.Hour)
				w.mustSend(undo)
				bodyIs(aID, "9090")(t, s)
				if got := getNow(t, s, aID).ReviewAt; got != at {
					t.Errorf("재검토일 %v, 바라는 것 %v", time.UnixMilli(got), time.UnixMilli(at))
				}
			})
		}
	}
}

// 세션의 글 하나를 남이 확인했으면 세션 되돌리기는 아무것도 바꾸지 않고 풀리는 길 둘을 말한다. 말한 그대로 하면 풀린다.
func TestRevertSession_남의_확인으로_거절하면_말한_두_길이_풀린다(t *testing.T) {
	for _, way := range []string{"확인을 먼저 되돌린다", "나머지를 하나씩 되돌린다"} {
		t.Run(way, func(t *testing.T) {
			s, clock := newTestStore(t)
			seedMemory(t, s, aID, fact("시간 제한", "10초", ""))
			start := standingOf(t, s)
			next := func(run func(*Store) error) string {
				clock.t = clock.t.Add(time.Minute)
				return changeBy(t, s, run)
			}
			port, retry := fact("배포 포트", "7070", "포트"), fact("재시도", "세 번", "")
			next(saidBy("s-a", port))
			made := next(saidBy("s-a", retry))
			edited := next(editIn("s-a", UpdateInput{ID: aID, Body: textOf("20초")}))
			again := next(editIn("s-a", UpdateInput{ID: aID, Body: textOf("30초")}))
			confirmed := next(saidBy("s-b", port))
			before := standingOf(t, s)

			clock.t = clock.t.Add(time.Minute)
			err := revertingSession("s-a")(s)
			var conflict *RevertConflict
			if !errors.As(err, &conflict) || !errors.Is(err, ErrMemoryChanged) || !conflict.Confirmed {
				t.Fatalf("되돌리기가 %v, 거절이어야 한다", err)
			}
			if got := standingOf(t, s); got != before {
				t.Errorf("거절한 되돌리기가 바꿨다: %s, 앞 %s", got, before)
			}
			if rest := []string{again, edited, made}; !slices.Equal(conflict.Rest, rest) {
				t.Errorf("나머지 %q, 바라는 것 %q", conflict.Rest, rest)
			}
			was := i18n.Current()
			defer i18n.Set(was)
			for lang, words := range map[i18n.Lang][2]string{i18n.KO: {"아무것도 되돌리지 않았습니다", "다시 바뀌었습니다"}, i18n.EN: {"nothing was reverted", "changed again"}} {
				i18n.Set(lang)
				msg := err.Error()
				if !strings.Contains(msg, words[0]) || strings.Contains(msg, words[1]) || !strings.Contains(msg, "memory_revert change") {
					t.Errorf("%v: 거절 글 %q", lang, msg)
				}
				for _, id := range append(conflict.Rest, confirmed) {
					if !strings.Contains(msg, id) {
						t.Errorf("%v: %s가 거절 글에 없다: %q", lang, id, msg)
					}
				}
			}

			if way == "확인을 먼저 되돌린다" {
				for _, id := range conflict.Later {
					doing(t, s, reverting(id))
				}
				doing(t, s, revertingSession("s-a"))
				if got := standingOf(t, s); got != start {
					t.Errorf("되돌린 뒤 %s, 바라는 것 %s", got, start)
				}
				return
			}
			for _, id := range conflict.Rest {
				doing(t, s, reverting(id))
			}
			bodyIs(aID, "10초")(t, s)
			if now := currentValues(t, s); len(now) != 2 {
				t.Errorf("현재값 %v", now)
			}
			bodyIs(conflict.Memory, "7070")(t, s)
			// 남이 확인한 글만 남았다: 이제 남은 길은 하나다
			if err := revertingSession("s-a")(s); !errors.As(err, &conflict) || len(conflict.Rest) != 0 {
				t.Errorf("나머지를 되돌린 뒤의 세션 되돌리기 %v, 나머지 %q", err, conflict.Rest)
			}
		})
	}
}

// bareBy는 가리키는 것이 없는 근거(종류뿐)를 댄 저장이다. 그런 근거는 기억에 붙지 않는다.
func bareBy(session string, in SaveInput) func(*Store) error {
	in.Source = Source{Kind: SourceWork}
	return saveIn(session, in)
}

// 근거가 가리키는 것이 없어 출처가 붙지 않아도, 다른 세션이 같은 글을 다시 저장한 것은 그 세션도 한 말이다. 그 저장도 되돌릴 수 있다.
func TestRevert_가리키는_것이_없는_근거로_다시_저장한_기억도_남의_말이다(t *testing.T) {
	port := fact("배포 포트", "7070", "포트")
	for name, k := range map[string]struct {
		first, second string
		stays         bool
	}{
		"다른 세션":  {"s-a", "s-b", true},
		"모르는 세션": {"s-a", "", true},
		"같은 세션":  {"s-a", "s-a", false},
		"서브에이전트": {"s-a", "s-a/agent-1", false},
		"둘 다 모름": {"", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			s, clock := newTestStore(t)
			line := changeBy(t, s, bareBy(k.first, port))
			id := currentValuesOne(t, s)
			clock.t = clock.t.Add(time.Hour)
			again := changeBy(t, s, bareBy(k.second, port))
			if got := getNow(t, s, id).Version; got != 1 || again == line {
				t.Fatalf("버전 %d, 다시 저장의 변경 %q", got, again)
			}
			clock.t = clock.t.Add(time.Hour)
			err := reverting(line)(s)
			var conflict *RevertConflict
			if refused := errors.As(err, &conflict) && conflict.Confirmed && slices.Equal(conflict.Later, []string{again}); refused != k.stays {
				t.Fatalf("되돌리기가 %v, 거절해야 하는지 %v", err, k.stays)
			} else if !k.stays {
				must(t, err)
			}
			if got := len(currentValues(t, s)) == 1; got != k.stays {
				t.Fatalf("남았는지 %v", got)
			}
			if !k.stays {
				return
			}
			// 그 저장을 되돌리면 앞 세션만의 말이고, 그 되돌리기를 되돌리면 다시 둘의 말이다
			back := changeBy(t, s, reverting(again))
			more := changeBy(t, s, reverting(back))
			if err := reverting(line)(s); !errors.As(err, &conflict) {
				t.Errorf("되돌리기를 되돌린 뒤 %v, 거절이어야 한다", err)
			}
			doing(t, s, reverting(more))
			doing(t, s, reverting(line))
			if now := currentValues(t, s); len(now) != 0 {
				t.Errorf("현재값 %v", now)
			}
		})
	}
}

// 늦은 쓰기도 같다: 남의 확인이 본 그대로 적용됐든, 그새 태그가 바뀌어 견주어 적용됐든, 제 기억으로 저장했든 기억이 남는다.
func TestLate_가리키는_것이_없는_근거의_다시_저장도_늦은_되돌리기에_남는다(t *testing.T) {
	port := fact("배포 포트", "7070", "포트")
	for _, how := range []string{"본 그대로", "태그가 바뀜", "모르고"} {
		for _, own := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s 저=%v", how, own), func(t *testing.T) {
				s, c := newTestStore(t)
				w := goOffline(t, s, c, 2)
				save := w.pcs[0].writes(h10, bID, nil, bareBy("s-a", port))
				back := w.pcs[0].writes(h12, "", []string{bID}, reverting(save.late.Op))
				w.mustSend(save)
				named, session := []string{bID}, "s-b"
				if how == "모르고" {
					named = nil
				} else {
					w.pcs[1].receive()
				}
				if own {
					session = "s-a"
				}
				again := w.pcs[1].writes(h11, cID, named, bareBy(session, port))
				c.t = c.t.Add(24 * time.Hour)
				if how == "태그가 바뀜" {
					doing(t, s, tagEdit(bID, "남의 태그"))
				}
				w.mustSend(again)
				w.mustSend(back)
				if stays := len(currentValues(t, s)) == 1; stays == own {
					t.Errorf("남았는지 %v: %v", stays, currentValues(t, s))
				}
			})
		}
	}
}

// 다시 저장한 글은 그때 다시 말한 것이라, 그보다 먼저 치운 것이 늦게 와도 남는다.
func TestLate_가리키는_것이_없는_근거의_다시_저장도_먼저_한_치우기를_이긴다(t *testing.T) {
	port := fact("배포 포트", "7070", "포트")
	for _, undone := range []bool{false, true} {
		s, c := newTestStore(t)
		seedMemory(t, s, aID, port)
		w, start := goOffline(t, s, c, 1), c.t
		gone := w.pcs[0].writes(h10, "", []string{aID}, removal(aID))
		c.t = start.Add(h11)
		again := changeBy(t, s, bareBy("s-b", port))
		if undone { // 거둔 말은 세지 않는다
			doing(t, s, reverting(again))
		}
		w.mustSend(gone)
		if stays := len(currentValues(t, s)) == 1; stays == undone {
			t.Errorf("되돌림=%v: 남았는지 %v", undone, stays)
		}
	}
}

// restWorks는 세션 a의 되돌리기를 남의 확인으로 거절한 글이 댄 줄이, 댄 차례대로 모두 되돌려지는지 본다. 거절이 아니면 false다.
func restWorks(t *testing.T, s *Store, clock *clock) (refused bool, rest []string) {
	t.Helper()
	before := dumpOf(t, s, lateTables...)
	var conflict, offline *RevertConflict
	if err := revertingSession("s-a")(s); !errors.As(err, &conflict) || !conflict.Confirmed {
		return false, nil
	}
	s.Late = &Late{Op: setUpOp, First: true} // 끊긴 컴퓨터가 제 사본에 쓸 때도 같은 줄을 안내한다
	err := revertingSession("s-a")(s)
	s.Late = nil
	if !errors.As(err, &offline) || !slices.Equal(offline.Rest, conflict.Rest) {
		t.Errorf("끊긴 컴퓨터의 거절 %v, 바라는 줄 %q", err, conflict.Rest)
	}
	sameDump(t, before, dumpOf(t, s, lateTables...))
	for i, id := range conflict.Rest {
		clock.t = clock.t.Add(time.Minute)
		if err := reverting(id)(s); err != nil {
			t.Fatalf("안내한 %d번째 줄 %s을 되돌리지 못했다: %v", i+1, id, err)
		}
	}
	return true, conflict.Rest
}

// 남는 줄이 뒤에 바꾼 기억은, 그 줄이 남아 있는 한 앞의 줄을 되돌릴 수 없다: 그런 줄을 안내하지 않는다.
func TestRevertSession_거절이_안내하는_줄은_차례대로_모두_되돌려진다(t *testing.T) {
	s, clock := newTestStore(t)
	port := fact("포트 번호", "7070", "포트")
	next := func(run func(*Store) error) string {
		clock.t = clock.t.Add(time.Minute)
		return changeBy(t, s, run)
	}
	seedMemory(t, s, aID, fact("배포 포트", "8080", "포트"))
	tagged := next(editIn("s-a", UpdateInput{ID: aID, Tags: &[]string{"배포"}}))
	apart := next(saidBy("s-a", fact("재시도", "세 번", "")))
	next(saidBy("s-a", port))
	var made string
	for id := range currentValues(t, s) {
		if getNow(t, s, id).Body == "7070" {
			made = id
		}
	}
	stateIs(aID, StateSuperseded, made)(t, s)
	next(editIn("s-a", UpdateInput{ID: made, Body: textOf("7071")}))
	port.Body = "7071"
	next(saidBy("s-b", port))

	clock.t = clock.t.Add(time.Minute)
	refused, rest := restWorks(t, s, clock)
	if !refused || !slices.Equal(rest, []string{apart}) {
		t.Errorf("거절 %v, 안내한 줄 %q, 바라는 것 %q(태그 줄은 %s)", refused, rest, []string{apart}, tagged)
	}
	bodyIs(made, "7071")(t, s)
}

// 두 세션이 몇 안 되는 기억과 자리를 아무렇게나 저장하고 고치고 되돌려도, 거절이 안내하는 줄은 모두 되돌려진다.
func TestRevertSession_무엇을_섞어도_안내한_줄은_되돌려진다(t *testing.T) {
	testtier.Heavy(t, "SQLite") // 아래의 셈은 씨앗이 돌아야 뜻이 있다
	refused, named := 0, 0
	for seed := range int64(150) {
		t.Run(fmt.Sprintf("씨앗 %d", seed+1), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed + 1))
			s, clock := newTestStore(t)
			seedMemory(t, s, aID, fact("기억 0", "글 0", "자리 0"))
			seedMemory(t, s, bID, fact("기억 1", "글 1", "자리 1"))
			for range 10 {
				clock.t = clock.t.Add(time.Minute)
				who := []string{"s-a", "s-a", "s-b"}[rng.Intn(3)]
				mems, err := s.List()
				must(t, err)
				m := mems[rng.Intn(len(mems))]
				// 거절된 걸음은 없는 셈이다
				switch rng.Intn(9) {
				case 0, 1:
					_ = saidBy(who, fact(fmt.Sprintf("기억 %d", rng.Intn(3)), fmt.Sprintf("글 %d", rng.Intn(4)), fmt.Sprintf("자리 %d", rng.Intn(2))))(s)
				case 2, 3: // 지금 글을 그대로 다시 말한다
					_ = saidBy(who, fact(m.Title, m.Body, m.Topic))(s)
				case 4:
					_ = editIn(who, UpdateInput{ID: m.ID, Body: textOf(fmt.Sprintf("글 %d", rng.Intn(4)))})(s)
				case 5:
					_ = editIn(who, UpdateInput{ID: m.ID, Tags: &[]string{fmt.Sprintf("태그%d", rng.Intn(3))}})(s)
				case 6:
					_ = editIn(who, UpdateInput{ID: m.ID, Topic: textOf(fmt.Sprintf("자리 %d", rng.Intn(3)))})(s)
				case 7:
					gone := StateRemoved
					_ = editIn(who, UpdateInput{ID: m.ID, State: &gone, Action: "remove"})(s)
				case 8:
					lines, err := s.Ledger(LedgerFilter{})
					must(t, err)
					if len(lines) > 0 {
						_, _ = s.Revert(lines[rng.Intn(len(lines))].ID, Who{Actor: ActorAI, Session: who})
					}
				}
			}
			clock.t = clock.t.Add(time.Minute)
			if no, rest := restWorks(t, s, clock); no {
				refused, named = refused+1, named+len(rest)
			}
			soundStore(t, s)
		})
	}
	if refused < 10 || named < 10 {
		t.Errorf("거절 %d번에 안내한 줄 %d개뿐이다", refused, named)
	}
}

// 거절이 안내할 줄은 되돌려 보고 고른다. 파일을 바꾼 줄은 되돌려 보지 않는다: 파일은 DB와 함께 돌아오지 않는다.
func TestRevertSession_거절은_파일을_바꾼_줄을_되돌려_보지_않는다(t *testing.T) {
	s, clock := newTestStore(t)
	s.LocalFiles = true
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	must(t, os.WriteFile(path, []byte("새\n"), 0o600))
	must(t, insertLedgerTx(s.DB(), LedgerEntry{ID: "l-file", At: s.nowMs(), ProposalKind: ProposalApplyFile, TargetKind: TargetInstruction,
		Targets: []string{path}, Session: "s-a", Before: LedgerBefore{File: &FileBefore{Path: path, Content: "옛\n", AfterHash: hashBytes([]byte("새\n"))}}}))
	for _, session := range []string{"s-a", "s-b"} {
		clock.t = clock.t.Add(time.Minute)
		must(t, saidBy(session, fact("배포 포트", "7070", "포트"))(s))
	}
	var conflict *RevertConflict
	if err := revertingSession("s-a")(s); !errors.As(err, &conflict) || len(conflict.Rest) != 0 {
		t.Errorf("되돌리기 %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "새\n" {
		t.Errorf("파일이 바뀌었다: %q %v", got, err)
	}
}
