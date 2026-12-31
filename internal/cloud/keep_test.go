package cloud

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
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

// wrote is what this computer was last answered as saved of one memory.
type wrote struct {
	id, body string
	fresh    bool // 이 컴퓨터가 새로 저장한 것
	removed  bool // 마지막이 치움
	tags     []string
	pinned   bool
}

func TestKeep_답한_글은_이_컴퓨터에_있거나_남은_글에_있다(t *testing.T) {
	for seed := range uint64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 7))
			s := newSending(t)
			var ids []string
			for i := range 3 {
				ids = append(ids, s.save(fmt.Sprintf("있던 기억 %d", i)).ID)
			}
			must(t, s.sync())
			s.off()
			s.goAway()

			mine := map[string]*wrote{}
			of := func(id string) *wrote {
				if mine[id] == nil {
					mine[id] = &wrote{id: id}
				}
				return mine[id]
			}
			// 되돌릴 수 있는 것: 그 기억의 마지막 쓰기가 본문 고침이면 그 변경 id와 앞의 모습
			type undo struct {
				change string
				before wrote
			}
			undos := map[string]undo{}
			for step := range 9 {
				s.later()
				id := ids[rng.IntN(len(ids))]
				text := fmt.Sprintf("내 글 %d-%d", seed, step)
				if w := mine[id]; w != nil && w.removed {
					continue
				}
				var in mcpserver.Sending
				var done func(out mcpserver.SaveOut)
				before := wrote{id: id}
				if mine[id] != nil {
					before = *mine[id]
				}
				last, can := undos[id]
				delete(undos, id)
				switch kind := rng.IntN(7); {
				case kind == 6 && can:
					in = mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Change: last.change}}
					done = func(mcpserver.SaveOut) { *of(id) = last.before }
				case kind == 0 || kind == 5:
					in, done = rewriting(id, text), func(out mcpserver.SaveOut) {
						of(id).body = text
						undos[id] = undo{out.ChangeID, before}
					}
				case kind == 1:
					in, done = updating(mcpserver.UpdateIn{ID: id, Action: "remove"}), func(mcpserver.SaveOut) { of(id).removed = true }
				case kind == 2:
					in, done = saving(text, ""), func(out mcpserver.SaveOut) {
						ids = append(ids, out.Memory.ID)
						*of(out.Memory.ID) = wrote{id: out.Memory.ID, body: text, fresh: true}
					}
				case kind == 3:
					tags := []string{fmt.Sprintf("tag%d", step)}
					in, done = updating(mcpserver.UpdateIn{ID: id, Tags: &tags}), func(mcpserver.SaveOut) { of(id).tags = tags }
				default:
					in, done = updating(mcpserver.UpdateIn{ID: id, Action: "pin"}), func(mcpserver.SaveOut) { of(id).pinned = true }
				}
				done(s.waits(in))
			}
			// 남의 고침과 치움을 섞는다.
			for _, id := range ids[:3] {
				switch rng.IntN(3) {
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
				}
			}
			if rng.IntN(2) == 0 {
				must(t, s.accounts.SetAccess(s.user.ID, s.a.Device, server.AccessRead))
			}
			if rng.IntN(3) == 0 {
				s.refuseAll("받지 않는다")
			}
			_ = s.sync()

			st, got := s.kept()

			left := func(match func(Left) bool) bool { return slices.ContainsFunc(got.Left, match) }
			for _, w := range mine {
				m, err := st.Get(w.id)
				there := err == nil
				if w.fresh && w.removed {
					continue
				}
				if w.body != "" && !(there && m.Body == w.body) && !left(func(l Left) bool { return l.Body == w.body }) {
					t.Errorf("%s의 글 %q: 이 컴퓨터에도 남은 글에도 없다 (%+v / %+v)", w.id, w.body, m, got.Left)
				}
				lost := w.removed && there && m.State != memory.StateRemoved ||
					w.tags != nil && !(there && slices.Equal(m.Tags, w.tags)) ||
					w.pinned && !w.removed && !(there && m.Pinned)
				if lost && !left(func(l Left) bool { return true }) {
					t.Errorf("%s의 고침(%+v)이 말없이 없어졌다 (%+v)", w.id, *w, m)
				}
				if w.removed && there && m.State != memory.StateRemoved && !left(func(l Left) bool { return strings.Contains(l.Title, m.Title) }) {
					t.Errorf("%s의 치움이 말없이 없어졌다 (%+v)", w.id, got.Left)
				}
			}
		})
	}
}
