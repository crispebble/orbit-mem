package cloud

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// theirs changes a memory at the server as another computer would.
func (s *sending) theirs(do func(st *memory.Store) error) {
	s.t.Helper()
	testtier.Heavy(s.t, "SQLite")
	st, err := memory.Open(s.server())
	must(s.t, err)
	defer st.Close()
	st.Now = func() time.Time { return s.now.Add(time.Hour) } // 남의 것이 뒤에 쓴 글이라 이긴다
	must(s.t, do(st))
}

// kept is the memories of a computer after Keep into an empty one.
func (s *sending) kept() (*memory.Store, Kept) {
	s.t.Helper()
	testtier.Heavy(s.t, "SQLite")
	st, err := memory.Open(filepath.Join(s.t.TempDir(), "memory.db"))
	must(s.t, err)
	s.t.Cleanup(func() { st.Close() })
	out, err := s.d.Keep(st)
	must(s.t, err)
	return st, out
}

// want is one thing the last line that was answered wanted of a memory.
type want struct {
	id   string // Left.Memory
	at   int64  // Left.At
	what string
	held func(st *memory.Store) bool
	also string // 연결은 두 기억의 것이라 어느 쪽으로 말해도 된다
}

func holds(st *memory.Store, id string, ok func(memory.Memory) bool) bool {
	m, err := st.Get(id)
	return err == nil && ok(m)
}

func TestKeep_답한_글은_이_컴퓨터에_있거나_남은_글에_있다(t *testing.T) {
	for seed := range uint64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 7))
			s := newSending(t)
			var ids []string
			for i := range 4 {
				ids = append(ids, s.save(fmt.Sprintf("있던 기억 %d", i)).ID)
			}
			theirsAt := slices.Clone(ids[:3])
			must(t, s.sync())
			s.off()
			s.goAway()

			wants := map[string]want{}
			done := map[string]bool{} // 치우거나 대체해 더 다루지 않는다
			fresh := map[string]bool{}
			now := map[string]memory.Memory{} // 이 컴퓨터가 아는 모습
			for _, id := range ids {
				now[id] = s.here(id)
			}
			linked := map[string]bool{}
			// 되돌릴 수 있는 것: 그 기억의 마지막 쓰기의 변경 id와 되돌리면 바라게 되는 것
			type undo struct {
				change string
				back   func(at int64)
			}
			undos := map[string]undo{}
			// set은 바라는 것을 적고, 그것을 되돌리면 before를 바라게 하는 함수를 돌려준다.
			set := func(at int64, id, what, key string, held func(*memory.Store) bool) {
				wants[key] = want{id: id, at: at, what: what, held: held}
			}
			body := func(at int64, id, text string) {
				set(at, id, "body "+text, id+"/body", func(st *memory.Store) bool {
					return holds(st, id, func(m memory.Memory) bool { return m.Body == text })
				})
			}
			item := func(at int64, id, what, v string, of func(memory.Memory) []string, there bool) {
				set(at, id, fmt.Sprintf("%s %s %v", what, v, there), id+"/"+what+"/"+v, func(st *memory.Store) bool {
					return holds(st, id, func(m memory.Memory) bool { return slices.Contains(of(m), v) == there })
				})
			}
			pin := func(at int64, id string, on bool) {
				set(at, id, fmt.Sprint("pin ", on), id+"/pin", func(st *memory.Store) bool {
					return holds(st, id, func(m memory.Memory) bool { return m.Pinned == on })
				})
			}
			kind := func(at int64, id, k string) {
				set(at, id, "kind "+k, id+"/kind", func(st *memory.Store) bool {
					return holds(st, id, func(m memory.Memory) bool { return m.Kind == k })
				})
			}
			link := func(at int64, id, other string, on bool) {
				pair := min(id, other) + " " + max(id, other)
				linked[pair] = on
				set(at, id, fmt.Sprint("link ", other, " ", on), pair, func(st *memory.Store) bool {
					links, err := st.LinksOf(id)
					return err == nil && on == slices.ContainsFunc(links, func(l memory.MemoryLink) bool { return l.MemoryID == other })
				})
				w := wants[pair]
				w.also = other
				wants[pair] = w
			}
			state := func(at int64, id, state string) {
				set(at, id, "state "+state, id+"/state", func(st *memory.Store) bool {
					return holds(st, id, func(m memory.Memory) bool { return m.State == state }) ||
						state == memory.StateRemoved && !st.Exists(id)
				})
			}
			tagsOf := func(m memory.Memory) []string { return m.Tags }
			toolsOf := func(m memory.Memory) []string { return m.Tools }
			aliasesOf := func(m memory.Memory) []string { return m.Aliases }

			for step := range 12 {
				s.later()
				live := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return done[id] })
				if len(live) < 2 {
					break
				}
				i := rng.IntN(len(live))
				id, other := live[i], live[(i+1)%len(live)]
				text := fmt.Sprintf("내 글 %d-%d", seed, step)
				at := s.now.UnixMilli()
				m := now[id]
				last, can := undos[id]
				delete(undos, id)
				var in mcpserver.Sending
				var after func(out mcpserver.SaveOut)
				switch k := rng.IntN(12); {
				case k == 11 && can:
					in = mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Change: last.change}}
					after = func(mcpserver.SaveOut) { last.back(at) }
				case k == 0 || k == 11:
					in, after = rewriting(id, text), func(out mcpserver.SaveOut) {
						body(at, id, text)
						was := m.Body
						undos[id] = undo{out.ChangeID, func(at int64) { body(at, id, was); w := now[id]; w.Body = was; now[id] = w }}
						m.Body = text
					}
				case k == 1:
					in, after = updating(mcpserver.UpdateIn{ID: id, Action: "remove"}), func(mcpserver.SaveOut) {
						done[id] = true
						if fresh[id] {
							maps.DeleteFunc(wants, func(_ string, w want) bool { return w.id == id })
						}
						state(at, id, memory.StateRemoved)
					}
				case k == 2 || k == 3:
					in = saving(text, "")
					args := in.Args.(mcpserver.SaveIn)
					if k == 3 {
						args.Supersedes = []string{id}
						in.Save.Supersedes = []string{id}
					}
					if rng.IntN(2) == 0 {
						args.Links = []mcpserver.LinkIn{{ID: other}}
						in.Save.Links = []memory.LinkTo{{ID: other}}
					}
					in.Args = args
					after = func(out mcpserver.SaveOut) {
						n := out.Memory.ID
						ids, fresh[n], now[n] = append(ids, n), true, out.Memory
						body(at, n, text)
						if k == 3 {
							done[id] = true
							state(at, id, memory.StateSuperseded)
						}
						if len(args.Links) > 0 {
							link(at, n, other, true)
						}
					}
				case k == 4:
					tag := fmt.Sprintf("tag%d", step)
					tags := append(slices.Clone(m.Tags), tag)
					in, after = updating(mcpserver.UpdateIn{ID: id, Tags: &tags}), func(out mcpserver.SaveOut) {
						item(at, id, "tag", tag, tagsOf, true)
						undos[id] = undo{out.ChangeID, func(at int64) {
							item(at, id, "tag", tag, tagsOf, false)
							w := now[id]
							w.Tags = slices.DeleteFunc(slices.Clone(w.Tags), func(v string) bool { return v == tag })
							now[id] = w
						}}
						m.Tags = tags
					}
				case k == 5:
					on := !m.Pinned
					action := map[bool]string{true: "pin", false: "unpin"}[on]
					in, after = updating(mcpserver.UpdateIn{ID: id, Action: action}), func(out mcpserver.SaveOut) {
						pin(at, id, on)
						undos[id] = undo{out.ChangeID, func(at int64) { pin(at, id, !on); w := now[id]; w.Pinned = !on; now[id] = w }}
						m.Pinned = on
					}
				case k == 6:
					tool := fmt.Sprintf("Bash(tool%d)", step)
					tools := append(slices.Clone(m.Tools), tool)
					in, after = updating(mcpserver.UpdateIn{ID: id, Tools: &tools}), func(mcpserver.SaveOut) {
						item(at, id, "tool", tool, toolsOf, true)
						m.Tools = tools
					}
				case k == 7:
					alias := fmt.Sprintf("alias %d", step)
					aliases := append(slices.Clone(m.Aliases), alias)
					in, after = updating(mcpserver.UpdateIn{ID: id, Aliases: &aliases}), func(mcpserver.SaveOut) {
						item(at, id, "alias", alias, aliasesOf, true)
						m.Aliases = aliases
					}
				case k == 8:
					to := memory.KindLesson
					if m.Kind == to {
						to = memory.KindFact
					}
					in, after = updating(mcpserver.UpdateIn{ID: id, Kind: &to}), func(mcpserver.SaveOut) {
						kind(at, id, to)
						m.Kind = to
					}
				default:
					pair := min(id, other) + " " + max(id, other)
					on := !linked[pair]
					edit := mcpserver.UpdateIn{ID: id, Link: []mcpserver.LinkIn{{ID: other}}}
					if !on {
						edit = mcpserver.UpdateIn{ID: id, Unlink: []mcpserver.UnlinkIn{{ID: other}}}
					}
					in, after = updating(edit), func(out mcpserver.SaveOut) {
						link(at, id, other, on)
						undos[id] = undo{out.ChangeID, func(at int64) { link(at, id, other, !on) }}
					}
				}
				out, err := s.write(in)
				if err != nil { // 답하지 않은 것은 바란 것이 아니다
					continue
				}
				if out.Unsent == "" {
					t.Fatalf("아직 올리지 않았다는 답이 아니다: %+v", out)
				}
				now[id] = m // 되돌리기는 now를 직접 고친다
				if in.Name == "memory_revert" {
					now[id] = s.here(id)
				}
				after(out)
				if in.Name == "memory_update" || in.Name == "memory_save" {
					now[id] = m
				}
			}
			// 남의 고침과 치움을 섞는다.
			for _, id := range theirsAt {
				switch rng.IntN(5) {
				case 0:
					s.theirs(func(st *memory.Store) error {
						body := "남의 글 " + id
						_, err := st.Update(memory.UpdateInput{ID: id, Body: &body})
						return err
					})
				case 1:
					s.theirs(func(st *memory.Store) error {
						_, err := st.SetState(id, memory.StateRemoved, "x")
						return err
					})
				case 2:
					s.theirs(func(st *memory.Store) error {
						tags := []string{"남의 꼬리표"}
						_, err := st.Update(memory.UpdateInput{ID: id, Tags: &tags})
						return err
					})
				}
			}
			if rng.IntN(2) == 0 {
				must(t, s.accounts.SetAccess(s.user.ID, s.a.Device, server.AccessRead))
			}
			if rng.IntN(3) == 0 {
				s.refuseAll("받지 않는다")
			}
			_ = s.sync()

			// 이 컴퓨터에 이미 있는 것: 옛 사본, 다른 글, 앞선 Keep이 들인 일부.
			testtier.Heavy(t, "SQLite")
			st, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
			must(t, err)
			defer st.Close()
			if rng.IntN(2) == 0 {
				view, _, err := s.d.OpenView()
				must(t, err)
				list, err := view.Export()
				must(t, err)
				must(t, view.Close())
				for _, m := range list {
					switch rng.IntN(4) {
					case 0:
						_, err = st.ImportWith(m, "x", false)
					case 1:
						m.Body = "이 컴퓨터의 다른 글 " + m.ID
						_, err = st.ImportWith(m, "x", false)
					case 2:
						if slices.Contains(theirsAt, m.ID) {
							m.Body, m.State, m.SupersededBy = "옛 사본 "+m.ID, memory.StateCurrent, ""
							_, err = st.ImportWith(m, "x", false)
						}
					}
					must(t, err)
				}
			}
			before, err := st.Export()
			must(t, err)
			got, err := s.d.Keep(st)
			must(t, err)
			again, err := s.d.Keep(st)
			must(t, err)
			if !reflect.DeepEqual(again.Left, got.Left) {
				t.Errorf("다시 부르니 남은 것이 다르다:\n%+v\n%+v", got.Left, again.Left)
			}
			for _, was := range before {
				m, err := st.Get(was.ID)
				must(t, err)
				if m.Title == was.Title && m.Body == was.Body && m.State == was.State {
					continue
				}
				// 주제 자리 맞추기만 바꾼다.
				if winner, err := st.Get(m.SupersededBy); err != nil || m.Title != was.Title || m.Body != was.Body || winner.Topic != m.Topic || m.Topic == "" {
					t.Errorf("이 컴퓨터에 있던 기억이 바뀌었다: %+v -> %+v", was, m)
				}
			}

			for _, w := range wants {
				if !w.held(st) && !slices.ContainsFunc(got.Left, func(l Left) bool { return (l.Memory == w.id || l.Memory == w.also) && l.At == w.at }) {
					m, err := st.Get(w.id)
					t.Errorf("%s의 %q(%d): 이 컴퓨터에도 남은 글에도 없다 (%+v %v / %+v)", w.id, w.what, w.at, m, err, got.Left)
				}
			}
		})
	}
}

// copyHere puts what this device reads of the memories ids into st, as an older copy the computer already has.
func (s *sending) copyHere(st *memory.Store, ids ...string) {
	s.t.Helper()
	testtier.Heavy(s.t, "SQLite")
	from, _, err := s.d.OpenView()
	must(s.t, err)
	defer from.Close()
	list, err := from.Export()
	must(s.t, err)
	for _, m := range list {
		if slices.Contains(ids, m.ID) {
			_, err := st.ImportWith(m, "x", false)
			must(s.t, err)
		}
	}
}

// keptOver keeps into a memory DB that prep filled, through Leave.
func (s *sending) keptOver(prep func(st *memory.Store)) (*memory.Store, Kept) {
	s.t.Helper()
	testtier.Heavy(s.t, "SQLite")
	st, err := memory.Open(filepath.Join(s.t.TempDir(), "memory.db"))
	must(s.t, err)
	s.t.Cleanup(func() { st.Close() })
	prep(st)
	var out Kept
	must(s.t, s.d.Leave(false, func() (err error) {
		out, err = s.d.Keep(st)
		return err
	}))
	return st, out
}

// replacing is a save that supersedes the memory old and links the memory other.
func replacing(title, old, other string) mcpserver.Sending {
	in := saving(title, "")
	args := in.Args.(mcpserver.SaveIn)
	if old != "" {
		args.Supersedes, in.Save.Supersedes = []string{old}, []string{old}
	}
	if other != "" {
		args.Links, in.Save.Links = []mcpserver.LinkIn{{ID: other}}, []memory.LinkTo{{ID: other}}
	}
	in.Args = args
	return in
}

func TestKeep_저장이_대체하고_이은_것을_이_컴퓨터에서_만들지_않고_말한다(t *testing.T) {
	for _, refused := range []bool{false, true} {
		for _, had := range []bool{false, true} {
			t.Run(fmt.Sprintf("거절=%v,옛것이_있음=%v", refused, had), func(t *testing.T) {
				s := newSending(t)
				old, other := s.save("옛 결정").ID, s.save("이을 기억").ID
				must(t, s.sync())
				before, err := memory.Open(s.t.TempDir() + "/before.db")
				must(t, err)
				defer before.Close()
				s.copyHere(before, old, other)
				was, err := before.Export()
				must(t, err)
				s.off()
				s.goAway()
				made := s.waits(replacing("새 결정", old, other)).Memory.ID
				if refused {
					s.refuseAll("받지 않는다")
				}

				st, got := s.keptOver(func(st *memory.Store) {
					for _, m := range was {
						if had {
							_, err := st.ImportWith(m, "x", false)
							must(t, err)
						}
					}
				})

				m, err := st.Get(old)
				must(t, err)
				links, err := st.LinksOf(made)
				must(t, err)
				// 미리 본 파일이 이미 이룬 것만 그대로 들어온다.
				state, by, linked, want := memory.StateCurrent, "", 1, []string{"replacedBy " + old + " " + made}
				switch {
				case !refused && !had:
					state, by, want = memory.StateSuperseded, made, nil
				case refused:
					linked, want = 0, append(want, "link "+made+" "+other)
				}
				if m.State != state || m.SupersededBy != by || len(links) != linked || !slices.Equal(said(got.Left), sorted(want)) {
					t.Errorf("%+v %+v %v", m, links, said(got.Left))
				}
			})
		}
	}
}

// said is what left says was to be replaced or linked, "what memory other", sorted.
func said(left []Left) (out []string) {
	for _, l := range left {
		for _, w := range l.Wants {
			if w.Memory != "" {
				out = append(out, w.What+" "+l.Memory+" "+w.Memory)
			}
		}
	}
	return sorted(out)
}

func sorted(list []string) []string {
	slices.Sort(list)
	return list
}

// keptTimes keeps n times into a memory DB that prep filled, the connection staying, and gives what the last says, which
// has to be what the first said.
func (s *sending) keptTimes(n int, prep func(st *memory.Store)) (*memory.Store, Kept) {
	s.t.Helper()
	testtier.Heavy(s.t, "SQLite")
	st, err := memory.Open(filepath.Join(s.t.TempDir(), "memory.db"))
	must(s.t, err)
	s.t.Cleanup(func() { st.Close() })
	prep(st)
	var first, out Kept
	for i := range n {
		out, err = s.d.Keep(st)
		must(s.t, err)
		if i == 0 {
			first = out
		} else if !reflect.DeepEqual(out.Left, first.Left) {
			s.t.Fatalf("다시 부르니 남은 것이 다르다:\n%+v\n%+v", first.Left, out.Left)
		}
	}
	return st, out
}

func TestKeep_같은_제목의_저장이_그_기억을_대체해도_끊긴다(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("거절=%v", refused), func(t *testing.T) {
			s := newSending(t)
			first, err := s.write(saving("같은 제목", ""))
			must(t, err)
			x := first.Memory.ID
			must(t, s.sync())
			s.off()
			s.goAway()
			if made := s.waits(replacing("같은 제목", x, "")).Memory.ID; made != x {
				t.Fatalf("합쳐지는 저장이 아니다: %s %s", x, made)
			}
			if refused {
				s.refuseAll("받지 않는다")
			}

			st, got := s.keptOver(func(*memory.Store) {})

			if !holds(st, x, func(m memory.Memory) bool { return m.State == memory.StateCurrent }) || len(said(got.Left)) != 0 {
				t.Errorf("%+v", got.Left)
			}
		})
	}
}

func TestKeep_도구가_막은_대체는_이루지도_말하지도_않는다(t *testing.T) {
	s := newSending(t)
	o, err := s.write(ruling("t/owner", "사용자가 말한 결정"))
	must(t, err)
	owner := o.Memory.ID
	file := saving("합쳐질 제목", "")
	args := file.Args.(mcpserver.SaveIn)
	args.Source = mcpserver.SourceIn{Kind: memory.SourceFile, Ref: "/a/b.md", Excerpt: "합쳐질"}
	file.Args, file.Save.Source = args, memory.Source{Kind: memory.SourceFile, Ref: "/a/b.md", Excerpt: "합쳐질"}
	x, err := s.write(file)
	must(t, err)
	must(t, s.sync())
	s.off()
	s.goAway()
	in := replacing("합쳐질 제목", owner, "")
	args = in.Args.(mcpserver.SaveIn)
	args.Source = mcpserver.SourceIn{Kind: memory.SourceSession, Ref: "s1", Excerpt: "남의 글", Trust: memory.TrustUntrusted}
	in.Args, in.Save.Source = args, memory.Source{Kind: memory.SourceSession, Ref: "s1", Excerpt: "남의 글", Trust: memory.TrustUntrusted}
	out := s.waits(in)
	if !slices.Contains(out.Conflicts, owner) {
		t.Fatalf("막힌 대체가 아니다: %+v (%s)", out, x.Memory.ID)
	}

	st, got := s.keptOver(func(*memory.Store) {})

	if !holds(st, owner, func(m memory.Memory) bool { return m.State == memory.StateCurrent }) || len(said(got.Left)) != 0 {
		t.Errorf("%+v", got.Left)
	}
}

func TestKeep_이어진_대체는_줄의_차례로_말하고_다시_불러도_같다(t *testing.T) {
	s := newSending(t)
	a := s.save("결정 A").ID
	must(t, s.sync())
	s.off()
	s.goAway()
	b := s.waits(replacing("결정 B", a, "")).Memory.ID
	s.later()
	c := s.waits(replacing("결정 C", b, "")).Memory.ID
	s.refuseAll("받지 않는다")

	st, got := s.keptTimes(10, func(st *memory.Store) { s.copyHere(st, a) })

	var order []string
	for _, l := range got.Left {
		for _, w := range l.Wants {
			if w.What == "replacedBy" {
				order = append(order, l.Title+">"+w.Title)
			}
		}
	}
	for _, id := range []string{a, b, c} {
		if !holds(st, id, func(m memory.Memory) bool { return m.State == memory.StateCurrent }) {
			t.Errorf("%s가 현재값이 아니다", id)
		}
	}
	if !slices.Equal(order, []string{"결정 A>결정 B", "결정 B>결정 C"}) {
		t.Errorf("%v %+v", order, got.Left)
	}
}

func TestKeep_이미_치운_것을_대체하려던_것은_남은_것이_아니다(t *testing.T) {
	s := newSending(t)
	a := s.save("치운 것").ID
	_, err := s.write(updating(mcpserver.UpdateIn{ID: a, Action: "remove"}))
	must(t, err)
	must(t, s.sync())
	s.off()
	s.goAway()
	s.waits(replacing("새 것", a, ""))

	_, got := s.keptOver(func(*memory.Store) {})

	if len(got.Left) != 0 {
		t.Errorf("%+v", got.Left)
	}
}

// 돌려 보지 못한 줄의 대체는 요청에서 읽는다: 자기 자신과 이미 현재값이 아닌 것은 뺀다.
func TestKeep_돌려_보지_못한_저장의_대체(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	st, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	must(t, err)
	defer st.Close()
	save := func(title string) string {
		m, err := st.Save(memory.SaveInput{Kind: memory.KindFact, Scope: memory.ScopeGlobal, Title: title, Body: title,
			Source: memory.Source{Kind: memory.SourceWork}})
		must(t, err)
		return m.ID
	}
	current, removed := save("현재값"), save("치운 것")
	_, err = st.SetState(removed, memory.StateRemoved, "x")
	must(t, err)
	q := Queued{Kind: KindTool, State: StateWaiting, Memory: "m-new", Request: []byte(`{"name":"memory_save","args":{"kind":"fact","title":"새 것","body":"새 것","supersedes":["` +
		current + `","` + removed + `","m-new"]}}`)}

	a, err := aimsOf(st, "d", []Queued{q})
	must(t, err)
	left, err := a.left(st)
	must(t, err)

	if !slices.Equal(said(left), []string{"replacedBy " + current + " m-new"}) || !slices.ContainsFunc(left, func(l Left) bool { return l.Memory == current && l.Title == "현재값" }) {
		t.Errorf("%+v", left)
	}
}

// 돌려 보지 못한 고침은 칸의 이름과 바라던 값을 말한다.
func TestKeep_돌려_보지_못한_고침은_바라던_값을_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	st, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	must(t, err)
	defer st.Close()
	q := Queued{Kind: KindTool, State: StateWaiting, Request: []byte(`{"name":"memory_update","args":{"id":"m-x","kind":"lesson","appliesTo":"user","tags":["a","b"],"tools":[],"aliases":["다른 말"],"reviewAfterDays":30}}`)}

	a, err := aimsOf(st, "d", []Queued{q})
	must(t, err)
	left, err := a.left(st)
	must(t, err)

	want := []Want{{What: "aliases", Value: "다른 말"}, {What: "kind", Value: "lesson"}, {What: "place", Value: "user"}, {What: "reviewDays", Value: "30"},
		{What: "tags", Value: "a, b"}, {What: "tools"}}
	if len(left) != 1 || !reflect.DeepEqual(left[0].Wants, want) {
		t.Errorf("%+v", left)
	}
}

func TestKeep_이_컴퓨터의_다른_글은_두고_옮기지_않은_글을_말한다(t *testing.T) {
	s := newSending(t)
	a, b := s.save("같은 id").ID, s.save("같은 제목").ID
	must(t, s.sync())
	s.off()
	s.goAway()

	var mine string
	st, got := s.keptTimes(3, func(st *memory.Store) { // 못 보낸 줄은 없다
		s.copyHere(st, a)
		body := "이 컴퓨터에서 따로 고친 글"
		_, err := st.Update(memory.UpdateInput{ID: a, Body: &body})
		must(t, err)
		m, err := st.Save(memory.SaveInput{Kind: memory.KindRule, Scope: memory.ScopeGlobal, Title: "같은 제목", Body: "이 컴퓨터의 것",
			Topic: "t/local", Source: memory.Source{Kind: memory.SourceWork}})
		must(t, err)
		mine = m.ID
	})

	for id, body := range map[string]string{a: "이 컴퓨터에서 따로 고친 글", mine: "이 컴퓨터의 것"} {
		if !holds(st, id, func(m memory.Memory) bool { return m.Body == body && m.State == memory.StateCurrent }) {
			t.Errorf("%s의 글이 바뀌었다", id)
		}
	}
	told := map[string]string{}
	for _, l := range got.Left {
		if len(l.Wants) == 1 && l.Wants[0].What == "otherText" {
			told[l.Memory] = l.Body
		}
	}
	if len(got.Left) != 2 || told[a] != "같은 id" || told[b] != "같은 제목" {
		t.Errorf("%+v", got.Left)
	}
}

func TestKeep_들이다_그친_뒤_다시_하면_연결을_마저_잇고_달라진_글을_말한다(t *testing.T) {
	s := newSending(t)
	x, y := s.save("이을 A").ID, s.save("이을 B").ID
	_, err := s.write(updating(mcpserver.UpdateIn{ID: x, Link: []mcpserver.LinkIn{{ID: y}}}))
	must(t, err)
	must(t, s.sync())

	var here *memory.Store
	_, got := func() (*memory.Store, Kept) {
		st, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
		must(t, err)
		t.Cleanup(func() { st.Close() })
		s.copyHere(st, x, y) // 들이기만 끝나고 잇기 전에 그친 모습
		_, err = s.write(rewriting(x, "그 뒤 서버에 간 고침"))
		must(t, err)
		must(t, s.sync())
		out, err := s.d.Keep(st)
		must(t, err)
		here = st
		return st, out
	}()

	links, err := here.LinksOf(x)
	must(t, err)
	if len(links) != 1 || links[0].MemoryID != y || len(got.Left) != 1 || got.Left[0].Memory != x || got.Left[0].Body != "그 뒤 서버에 간 고침" {
		t.Errorf("%+v %+v", links, got.Left)
	}
}

// 들이기만 하고 핵심에 올리기 전에 그친 뒤 다시 하면, 그 기억은 이미 있는 것이라 건너뛴다. 사람이 여기서 내린 것일 수도 있어 올리지는 않고 말한다.
func TestKeep_서버에서_핵심인데_여기서_아닌_것을_말한다(t *testing.T) {
	s := newSending(t)
	half, whole := s.save("들이다 그친 규칙").ID, s.save("들일 규칙").ID
	for _, id := range []string{half, whole} {
		_, err := s.write(pinning(id, "pin"))
		must(t, err)
	}
	must(t, s.sync())
	st, got := s.keptTimes(2, func(st *memory.Store) { s.copyHere(st, half) })
	if !slices.Equal(got.Unpinned, []string{half}) || !holds(st, whole, func(m memory.Memory) bool { return m.Pinned }) {
		t.Errorf("%+v", got)
	}
}

// 처음 부를 때는 미리 돌려 보지 못한 줄도, 옮길 것을 만들며 채워진다.
func TestKeep_채우지_못했던_줄이_있어도_다시_부르면_같다(t *testing.T) {
	s := newSending(t)
	id := s.save("고칠 사실").ID
	must(t, s.sync())
	lesson := memory.KindLesson
	s.queue(updating(mcpserver.UpdateIn{ID: id, Kind: &lesson}))
	if s.list()[0].whole() {
		t.Fatal("채운 줄이다")
	}
	st, got := s.keptTimes(2, func(*memory.Store) {})
	if len(got.Left) != 0 || !holds(st, id, func(m memory.Memory) bool { return m.Kind == lesson }) {
		t.Errorf("%+v", got.Left)
	}
}

// 같은 기억을 두 컴퓨터가 따로 적어 id만 다르다. 글이 여기에 있으니 남은 것이 아니다.
func TestKeep_id만_다르고_글이_같은_기억은_남은_것으로_적지_않는다(t *testing.T) {
	s := newSending(t)
	same, other := s.save("같은 글의 규칙"), s.save("다른 글의 규칙")
	must(t, s.sync())
	_, got := s.keptTimes(2, func(st *memory.Store) {
		for title, body := range map[string]string{same.Title: same.Body, other.Title: "이 컴퓨터의 글"} {
			_, err := st.Save(memory.SaveInput{Kind: memory.KindRule, Scope: memory.ScopeGlobal, Title: title, Body: body, Topic: "t/" + title,
				Source: memory.Source{Kind: memory.SourceWork}})
			must(t, err)
		}
	})
	if !slices.Contains(got.Skipped, same.ID) {
		t.Errorf("건너뛴 것이 아니다: %+v", got)
	}
	if len(got.Left) != 1 || got.Left[0].Memory != other.ID {
		t.Errorf("%+v", got.Left)
	}
}

func TestKeep_대체를_이루지_못하면_남은_것으로_말한다(t *testing.T) {
	s := newSending(t)
	old := s.save("옛 결정").ID
	must(t, s.sync())
	s.off()
	s.goAway()
	said := replacing("새 결정", old, "")
	made := s.waits(said).Memory.ID
	s.refuseAll("받지 않는다")

	st, got := s.keptOver(func(st *memory.Store) {
		s.copyHere(st, old)
		_, err := st.SetState(old, memory.StateRemoved, "x")
		must(t, err)
	})

	if !st.Exists(made) || !slices.ContainsFunc(got.Left, func(l Left) bool { return l.Memory == old }) {
		t.Errorf("%+v", got)
	}
}

func TestKeep_태그를_되돌린_것이_빠지면_남은_것으로_말한다(t *testing.T) {
	s := newSending(t)
	x := s.save("태그 기억").ID
	must(t, s.sync())
	tags := []string{"mine"}
	out, err := s.write(updating(mcpserver.UpdateIn{ID: x, Tags: &tags}))
	must(t, err)
	must(t, s.sync())
	s.off()
	s.goAway()
	s.later()
	s.waits(mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Change: out.ChangeID}})
	s.theirs(func(st *memory.Store) error {
		other := []string{"mine", "theirs"}
		_, err := st.Update(memory.UpdateInput{ID: x, Tags: &other})
		return err
	})
	s.refuseAll("받지 않는다")
	must(t, s.sync())

	st, got := s.keptOver(func(*memory.Store) {})

	m, err := st.Get(x)
	must(t, err)
	if !slices.Contains(m.Tags, "mine") || len(got.Left) != 1 || got.Left[0].Memory != x || got.Left[0].Action != "revert" {
		t.Errorf("%v %+v", m.Tags, got.Left)
	}
}

func TestKeep_잇고_반대쪽에서_끊은_것은_남은_것이_아니다(t *testing.T) {
	s := newSending(t)
	x, y := s.save("이을 A").ID, s.save("이을 B").ID
	must(t, s.sync())
	s.off()
	s.goAway()
	s.waits(updating(mcpserver.UpdateIn{ID: x, Link: []mcpserver.LinkIn{{ID: y}}}))
	s.later()
	s.waits(updating(mcpserver.UpdateIn{ID: y, Unlink: []mcpserver.UnlinkIn{{ID: x}}}))

	_, got := s.keptOver(func(*memory.Store) {})

	if len(got.Left) != 0 {
		t.Errorf("%+v", got.Left)
	}
}

func TestKeep_보통의_keep에는_남은_것이_없다(t *testing.T) {
	for _, readOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("읽기_전용=%v", readOnly), func(t *testing.T) {
			s := newSending(t)
			var ids []string
			for i := range 8 {
				ids = append(ids, s.save(fmt.Sprintf("기억 %d", i)).ID)
			}
			must(t, s.sync())
			s.off()
			s.goAway()
			do := func(in mcpserver.Sending) string { s.later(); return s.waits(in).Memory.ID }
			tags, aliases, tools := []string{"b", "a", "a"}, []string{"다른 말", "another"}, []string{"Bash(git commit)"}
			kind, title, body := memory.KindLesson, "  고친 제목  ", "고친 글 token=abcdef1234567890abcdef \n\n"
			do(updating(mcpserver.UpdateIn{ID: ids[0], Tags: &tags, Aliases: &aliases, Tools: &tools}))
			do(updating(mcpserver.UpdateIn{ID: ids[1], Kind: &kind, Title: &title, Body: &body}))
			do(updating(mcpserver.UpdateIn{ID: ids[2], Action: "reviewed", ReviewAfterDays: 30}))
			do(updating(mcpserver.UpdateIn{ID: ids[3], Action: "pin"}))
			do(updating(mcpserver.UpdateIn{ID: ids[3], Action: "unpin"}))
			do(updating(mcpserver.UpdateIn{ID: ids[4], Link: []mcpserver.LinkIn{{ID: ids[5]}}}))
			do(updating(mcpserver.UpdateIn{ID: ids[5], Unlink: []mcpserver.UnlinkIn{{ID: ids[4]}}}))
			do(updating(mcpserver.UpdateIn{ID: ids[6], Action: "remove"}))
			do(updating(mcpserver.UpdateIn{ID: ids[6], Action: "restore", Version: 1}))
			do(updating(mcpserver.UpdateIn{ID: ids[7], AppliesTo: "product:abc"}))
			n := do(saving("새 것", "k1"))
			do(updating(mcpserver.UpdateIn{ID: n, Action: "remove"}))
			do(saving("같은 제목", ""))
			do(saving("같은 제목", ""))
			do(saving("기억 0", ""))
			do(replacing("대체하고 이은 것", ids[0], ids[1]))
			for i := range 2 {
				in := saving(fmt.Sprintf("주제 글 %d", i), "")
				args := in.Args.(mcpserver.SaveIn)
				args.Kind, args.Topic, args.AppliesTo = memory.KindDecision, "t/one", "user"
				in.Args, in.Save.Kind, in.Save.Topic = args, args.Kind, args.Topic
				do(in)
			}
			pinned := saving("핀 저장", "")
			args := pinned.Args.(mcpserver.SaveIn)
			args.Pin = true
			pinned.Args, pinned.Save.Pin = args, true
			do(pinned)
			if readOnly {
				must(t, s.accounts.SetAccess(s.user.ID, s.a.Device, server.AccessRead))
				_ = s.sync()
			}

			_, got := s.keptOver(func(*memory.Store) {})

			if len(got.Left) != 0 || len(got.Unpinned) != 0 {
				t.Errorf("%+v %v", got.Left, got.Unpinned)
			}
		})
	}
}

// 값이 아니라 있고 없음만 견주는 칸과 그 까닭. 나머지 칸은 모두 값을 견준다.
var comparedByPresence = map[string]string{
	"ReviewDue":   "확인한 시각의 시계에서 나온 날이라 다시 만들면 다르다",
	"ExpiresAt":   "적은 시각의 시계에서 나온 날이라 다시 만들면 다르다",
	"StaleReason": "대체가 적는 까닭은 새 기억의 제목에서 나와 다시 만들면 다를 수 있다",
}

func TestKeep_Content의_칸을_하나도_빠뜨리지_않고_견준다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	st, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	must(t, err)
	defer st.Close()
	saved, err := st.Save(memory.SaveInput{Kind: memory.KindFact, Scope: memory.ScopeGlobal, Title: "칸", Body: "칸의 글",
		Source: memory.Source{Kind: memory.SourceWork}})
	must(t, err)
	there := memory.ContentOf(saved)
	left := func(change func(v reflect.Value)) int {
		after := there
		change(reflect.ValueOf(&after).Elem())
		q := Queued{Kind: KindTool, State: StateWaiting, Request: []byte(`{"name":"memory_update","args":{"id":"` + saved.ID + `"}}`),
			Seen: map[string]memory.Basis{saved.ID: {Content: there}}, Mine: map[string]memory.Content{saved.ID: after}}
		a, err := aimsOf(st, "d", []Queued{q})
		must(t, err)
		out, err := a.left(st)
		must(t, err)
		return len(out)
	}
	if n := left(func(reflect.Value) {}); n != 0 {
		t.Fatalf("바꾼 것이 없는데 %d", n)
	}
	for i := range reflect.TypeFor[memory.Content]().NumField() {
		name := reflect.TypeFor[memory.Content]().Field(i).Name
		change := func(v reflect.Value) {
			switch f := v.Field(i); f.Kind() {
			case reflect.String:
				f.SetString(f.String() + "x")
			case reflect.Bool:
				f.SetBool(!f.Bool())
			case reflect.Int, reflect.Int64:
				if f.Int() == 0 {
					f.SetInt(7)
				} else {
					f.SetInt(0)
				}
			case reflect.Slice:
				f.Set(reflect.Append(f, reflect.ValueOf("x")))
			default:
				t.Fatalf("%s: 바꿔 볼 줄 모르는 칸", name)
			}
		}
		if left(change) != 1 {
			t.Errorf("%s을 바꿨는데 남은 것으로 말하지 않는다", name)
		}
	}
}

func TestKeep_연결을_되돌린_것이_빠지면_남은_것으로_말한다(t *testing.T) {
	s := newSending(t)
	x, y := s.save("이을 A").ID, s.save("이을 B").ID
	must(t, s.sync())
	out, err := s.write(updating(mcpserver.UpdateIn{ID: x, Link: []mcpserver.LinkIn{{ID: y}}}))
	must(t, err)
	must(t, s.sync())
	s.off()
	s.goAway()
	s.later()
	s.waits(mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Change: out.ChangeID}})

	// 이 컴퓨터는 연결이 있는 옛 사본을 지녔다: 뗀 것이 옮겨지지 않는다.
	_, got := s.keptOver(func(st *memory.Store) {
		s.copyHere(st, x, y)
		_, _, err := st.Link(memory.LinkInput{From: x, To: y, Origin: memory.LinkOriginAI})
		must(t, err)
	})

	if len(got.Left) != 1 || got.Left[0].Action != "revert" || got.Left[0].Memory != min(x, y) {
		t.Errorf("%+v", got.Left)
	}
}
