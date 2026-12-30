package inject

// 옮긴 세션과 옮기지 않은 세션에 같은 일을 같은 순서로 시키면 같은 말을 듣는다. 손으로 고른 경우 밖을 잡는다.
//
// 예외는 하나다. 연결하기 전에 시작한 세션은 이어 열 때 사본의 묶음을 처음 받는다. 그때의 사본 핵심(시작 뒤에 핵심에 올라 옮겨진
// 것도)이 묶음에 더해지고, 더해진 것이 그 뒤에 치워지거나 바뀌면 그 말도 듣는다.

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// world is one computer with session s1. In the moved world push takes its memories to the replica at some step.
type world struct {
	t      *testing.T
	own    *memory.Store
	c      *Cloud // 연결하지 않은 세계는 nil
	ids    map[string]string
	pushed bool
	// extra는 이어 열 때 처음 만든 사본 묶음이 더한 기억이다(위의 예외).
	extra map[string]bool
}

func newWorld(t *testing.T, moving, connectedAtStart bool) *world {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	w := &world{t: t, own: store(t), ids: map[string]string{}, extra: map[string]bool{}}
	var c Cloud
	if moving {
		c = cloudOf(t, w.own)
	}
	w.ids["핵심 하나"] = pinned(t, w.own, memory.SaveInput{Title: "핵심 하나", Topic: "핵심 하나"}).ID
	w.ids["핵심 둘"] = pinned(t, w.own, memory.SaveInput{Title: "핵심 둘", Topic: "핵심 둘"}).ID
	w.ids["이번 주 핵심"] = pinned(t, w.own, memory.SaveInput{Title: "이번 주 핵심", Retention: memory.RetentionVolatile, TTLDays: 1}).ID
	w.ids["회상한 교훈"] = save(t, w.own, memory.KindLesson, "codex exec를 백그라운드로 돌릴 때 stdin을 닫는다", "", memory.ScopeGlobal, true).ID
	w.ids["못 본 규칙"] = save(t, w.own, memory.KindRule, "못 본 규칙", "", memory.ScopeGlobal, true).ID
	if moving && connectedAtStart {
		w.c = &c
	}
	later(w.own, time.Minute)
	resume(t, w.own, w.c)
	p := PromptInjectionFor(w.own, config.Default(), folder(here), recallPrompt, "claude", "s1", Options{Cloud: w.c})
	RecordShown(w.own, "claude", "s1", p)
	if w.c != nil {
		RecordCloud(*w.c, "claude", "s1", p)
	}
	if moving {
		w.c = &c
	}
	return w
}

// at is the store that has the memory named name now.
func (w *world) at(name string) *memory.Store {
	if w.c != nil && !w.own.Exists(w.ids[name]) && w.c.Store.Exists(w.ids[name]) {
		return w.c.Store
	}
	return w.own
}

// saving is where a new save goes: the server once the memories were pushed.
func (w *world) saving() *memory.Store {
	if w.pushed {
		return w.c.Store
	}
	return w.own
}

func (w *world) push() {
	if w.c == nil {
		return
	}
	list, err := w.own.Export(memory.StateCurrent, memory.StateSuperseded)
	if err != nil {
		w.t.Fatal(err)
	}
	var ids []string
	for _, m := range list {
		ids = append(ids, m.ID)
	}
	if len(ids) > 0 {
		move(w.t, w.own, *w.c, ids...)
	}
	w.pushed = true
}

// by is the writer of another session's change, with words the user said.
func by(session, words string) memory.Who {
	return memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: session, UserQuote: words}
}

func (w *world) save(name, session string, supersedes ...string) {
	s := w.saving()
	var old []string
	for _, n := range supersedes {
		old = append(old, w.ids[n])
	}
	m, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: name, Topic: name, Session: session, Supersedes: old, Who: by(session, name),
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: name}})
	if err != nil {
		w.t.Logf("저장 %s: %v", name, err)
		return
	}
	w.ids[name] = m.ID
}

// do is one event by its name. An event the store refuses changes neither world.
func (w *world) do(event string, step int) {
	current := func(name string) (*memory.Store, memory.Memory, bool) {
		s := w.at(name)
		m, err := s.Get(w.ids[name])
		return s, m, err == nil && m.State == memory.StateCurrent
	}
	verb, name, _ := strings.Cut(event, ":")
	switch verb {
	case "push":
		w.push()
	case "expire":
		later(w.own, 48*time.Hour)
	case "resume":
		w.resume()
	case "new":
		w.save(fmt.Sprintf("새 규칙 %d", step), "s-other")
	case "mine":
		w.save(fmt.Sprintf("내가 저장한 규칙 %d", step), "s1")
	case "edit":
		if s, m, ok := current(name); ok {
			body := fmt.Sprintf("고친 본문 %d", step)
			if _, err := s.Update(memory.UpdateInput{ID: m.ID, Body: &body, Who: by("s-other", body)}); err != nil {
				w.t.Logf("%s: %v", event, err)
			}
		}
	case "supersede":
		if _, _, ok := current(name); ok {
			w.save(fmt.Sprintf("%s의 새 값 %d", name, step), "s-other", name)
		}
	case "hide":
		if s, m, ok := current(name); ok {
			if _, err := s.SetState(m.ID, memory.StateRemoved, "치움"); err != nil {
				w.t.Logf("%s: %v", event, err)
			}
		}
	case "forget":
		if s := w.at(name); s.Exists(w.ids[name]) {
			forget(w.t, s, memory.Memory{ID: w.ids[name]})
		}
	case "pin":
		if s, m, ok := current(name); ok && !m.Pinned {
			if _, err := s.Pin(m.ID, by("s-other", name+" 핵심에 올려")); err != nil {
				w.t.Logf("%s: %v", event, err)
			}
		}
	}
}

var changeID = regexp.MustCompile(`\(변경 [^)]*\)`)

// resume opens the session again. It keeps what a replica bundle made only now adds.
func (w *world) resume() []string {
	first := false
	if w.c != nil {
		_, _, ok := w.c.Store.SessionBundle("claude", "s1")
		first = !ok
	}
	_, saved, _ := w.own.SessionBundle("claude", "s1")
	ids := resume(w.t, w.own, w.c).MemoryIDs
	var out []string
	for _, id := range ids {
		if first && !slices.Contains(saved, id) {
			w.extra[w.named(id)] = true
		}
		out = append(out, w.named(id))
	}
	slices.Sort(out)
	return out
}

// but drops what speaks of a memory the exception added.
func (w *world) but(lines []string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(l string) bool {
		for name := range w.extra {
			if strings.Contains(l, strings.Trim(name, "<>")) { // 핵심 줄은 id 없이 제목만 말한다
				return true
			}
		}
		return false
	})
}

// named puts the names of the memories in place of their ids, so two worlds compare.
func (w *world) named(line string) string {
	for name, id := range w.ids {
		line = strings.ReplaceAll(line, id, "<"+name+">")
	}
	return changeID.ReplaceAllString(line, "(변경)")
}

// heard asks until the session hears nothing more, and gives every line it heard, sorted.
func (w *world) heard() []string {
	var out []string
	for range 10 {
		later(w.own, time.Second)
		text := askBoth(w.t, w.own, w.c).Text
		if text == "" {
			slices.Sort(out)
			return out
		}
		for _, l := range strings.Split(text, "\n")[1:] {
			out = append(out, w.named(l))
		}
	}
	w.t.Fatalf("같은 말을 되풀이합니다: %v", out)
	return nil
}

func TestPromptNews_옮긴_세션은_옮기지_않은_세션과_같은_말을_듣는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	var events []string
	for _, verb := range []string{"edit", "supersede", "hide", "forget", "pin"} {
		for _, name := range []string{"핵심 하나", "핵심 둘", "회상한 교훈", "못 본 규칙"} {
			events = append(events, verb+":"+name)
		}
	}
	events = append(events, "expire", "resume", "new", "mine", "resume", "resume", "new", "expire")
	const runs, steps = 200, 6
	for run := range runs {
		r := rand.New(rand.NewPCG(1, uint64(run)))
		var script []string
		for range steps {
			script = append(script, events[r.IntN(len(events))])
		}
		script = slices.Insert(script, r.IntN(len(script)+1), "push")
		// 듣지 않고 이어지는 일도 있다.
		listen := make([]bool, len(script))
		for i := range listen {
			listen[i] = i == len(listen)-1 || r.IntN(2) == 0
		}
		connected := run%2 == 0
		t.Run(fmt.Sprintf("%d/연결%v/%s", run, connected, strings.Join(script, ",")), func(t *testing.T) {
			stay, moved := newWorld(t, false, false), newWorld(t, true, connected)
			for i, event := range script {
				later(stay.own, time.Hour)
				later(moved.own, time.Hour)
				stay.do(event, i)
				moved.do(event, i)
				if !listen[i] {
					continue
				}
				if a, b := moved.but(stay.heard()), moved.but(moved.heard()); !slices.Equal(a, b) {
					t.Fatalf("%d단계 %s 뒤의 말이 다릅니다\n옮기지 않음: %q\n옮김: %q", i, event, a, b)
				}
			}
			if a, b := stay.resume(), moved.resume(); !slices.Equal(a, moved.but(b)) && !slices.Equal(moved.but(a), moved.but(b)) {
				t.Fatalf("이어 연 묶음이 다릅니다\n옮기지 않음: %q\n옮김: %q", a, b)
			}
		})
	}
}
