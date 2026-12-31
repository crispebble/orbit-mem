package inject

// 두 공간을 하나로 본다. 세션이 받은 기억은 그 뒤에 다른 공간으로 옮겨질 수 있다(cloud push). 그래서 그 기억이 지금 어디에 어떤
// 값으로 있는지, 후계가 무엇인지, 세션에 넣었거나 이미 말했는지, 저장된 묶음이 아직 맞는지는 한 공간이 아니라 여기서 묻는다.

import (
	"errors"
	"maps"
	"slices"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// both are the stores of a session, this computer's first, read as one.
type both struct {
	stores  []*memory.Store
	viewers map[*memory.Store]memory.Viewer
}

func readAsOne(stores ...*memory.Store) both {
	return both{stores: stores, viewers: map[*memory.Store]memory.Viewer{}}
}

// viewer is the Viewer of st, read once: it reads the topic heads, so a request with nothing to judge reads none.
func (b both) viewer(st *memory.Store) (memory.Viewer, error) {
	if vw, ok := b.viewers[st]; ok {
		return vw, nil
	}
	vw, err := st.Viewer()
	if err == nil {
		b.viewers[st] = vw
	}
	return vw, err
}

// get reads memory id from home, else from the first other store that has it, and says which store that was. A memory
// home has is not looked for elsewhere. With no store that has it the error is memory.ErrNotFound.
func (b both) get(home *memory.Store, id string) (memory.Memory, *memory.Store, error) {
	m, err := home.Get(id)
	in := home
	for _, st := range b.stores {
		if !errors.Is(err, memory.ErrNotFound) {
			break
		}
		if st != home {
			m, err = st.Get(id)
			in = st
		}
	}
	return m, in, err
}

// deleted says whether a store recorded that id was deleted for good. A memory moved to another space leaves no such
// record, so one that no store has and none deleted is not known to be gone: that space may not be readable now.
func (b both) deleted(id string) (bool, error) {
	in, err := b.deletedIn(id)
	return in >= 0, err
}

// deletedIn is the store that recorded the deletion of id, or -1.
func (b both) deletedIn(id string) (int, error) {
	for i, st := range b.stores {
		_, ok, err := st.ForgottenAt(id)
		if err != nil {
			return -1, err
		}
		if ok {
			return i, nil
		}
	}
	return -1, nil
}

// successor follows superseded_by from m, in whichever store has each step, to the current value that replaces it
// (memory.Viewer.LiveSuccessor across the stores).
func (b both) successor(m memory.Memory) (memory.Memory, *memory.Store, bool, error) {
	next := m.SupersededBy
	for range maxHops {
		if next == "" {
			break
		}
		n, in, err := b.get(b.stores[0], next)
		if errors.Is(err, memory.ErrNotFound) {
			break
		}
		if err != nil {
			return memory.Memory{}, nil, false, err
		}
		if n.State == memory.StateCurrent {
			return n, in, true, nil
		}
		next = n.SupersededBy
	}
	return memory.Memory{}, nil, false, nil
}

// maxHops bounds a chain of replacements, as memory.Viewer.Successor does.
const maxHops = 8

// marks are the ids any store marked for the session as kind.
func (b both) marks(host, session, kind string) map[string]bool {
	out := map[string]bool{}
	for _, st := range b.stores {
		maps.Copy(out, st.SessionMarks(host, session, kind))
	}
	return out
}

// touched are the memories the session itself changed since it started, by the ledger of any store: what it saved on
// this computer and moved since is still its own.
func (b both) touched(host, session string, from int64) map[string]bool {
	out := map[string]bool{}
	for _, st := range b.stores {
		ids, _ := st.TouchedBySessionFrom(host, session, from)
		maps.Copy(out, ids)
	}
	return out
}

// bundleStands judges the saved bundles of a session, ids by the store each was saved in (the order of b.stores).
// lapsed says a memory of one no longer shows as a current value, so the bundles are to be made anew. unknown says a
// memory is in no store that can be read and none recorded its deletion, while the replica it may have moved to is
// away: the saved bundle is then handed back as it is. A read that fails judges nothing.
//
// stale says for each store whether a memory that lapsed lives, or was deleted, there: the changes of that store are
// in the new bundles, so its ledger position moves. A memory that two saved bundles hold lapses them too, with no
// store stale: a write of one bundle failed or was cut off (SessionBundles), and it is to be told once again.
func (b both) bundleStands(ids [][]string, replicaAway bool) (lapsed, unknown bool, stale []bool) {
	stale = make([]bool, len(b.stores))
	held := map[string]bool{}
	for _, list := range ids {
		for _, id := range list {
			lapsed = lapsed || held[id]
			held[id] = true
		}
	}
	for i, list := range ids {
		if len(list) == 0 { // 기억 없는 묶음은 판정할 것이 없다: 주제 머리도 읽지 않는다
			continue
		}
		home := b.stores[i]
		vw, err := b.viewer(home)
		if err != nil {
			return false, false, stale
		}
		changed, err := vw.NotCurrent(list)
		if err != nil {
			return false, false, stale
		}
		var away []string
		for _, id := range changed {
			if home.Exists(id) {
				lapsed, stale[i] = true, true
			} else {
				away = append(away, id)
			}
		}
		for j, other := range b.stores {
			if j == i || len(away) == 0 {
				continue
			}
			var here []string
			away = slices.DeleteFunc(away, func(id string) bool {
				there := other.Exists(id)
				if there {
					here = append(here, id)
				}
				return there
			})
			if len(here) == 0 {
				continue
			}
			ovw, err := b.viewer(other)
			if err != nil {
				return false, false, stale
			}
			gone, err := ovw.NotCurrent(here)
			if err != nil {
				return false, false, stale
			}
			if len(gone) > 0 {
				lapsed, stale[j] = true, true
			}
		}
		for _, id := range away {
			in, err := b.deletedIn(id)
			switch {
			case err != nil:
				return false, false, stale
			case in >= 0:
				lapsed, stale[in] = true, true
			case !replicaAway:
				lapsed, stale[i] = true, true
			default:
				unknown = true
			}
		}
	}
	return lapsed, unknown, stale
}

// markCarried records as told the core changes of s whose new value the rebuilt bundles, holding ids, give the
// session. It is for a store whose ledger position stayed: the other changes of it are still to be told. beside is
// the other store, where a memory a change touched may be now. head is the last ledger row the bundles of s were made
// from: a file that shows writes not sent yet may be older than the replica, and a change after it is not in them.
func markCarried(s *memory.Store, host, session string, ids []string, beside *memory.Store, head int64) {
	all := readAsOne(s, beside)
	told := all.marks(host, session, markCoreChange)
	lines, err := s.CoreChangesAcross(host, session, s.SessionBundleAt(host, session), told, beside)
	if err != nil {
		return
	}
	carried := map[string]bool{}
	for _, l := range lines {
		given := false
		switch l.Label {
		case memory.ChangeLabelEdit, memory.ChangeLabelAdd, memory.ChangeLabelPin:
			given = slices.Contains(ids, l.Memory)
		case memory.ChangeLabelSupersede: // 옛 기억의 줄이다: 새 값을 실었는지 본다
			old, _, err := all.get(s, l.Memory)
			given = err == nil && slices.Contains(ids, old.SupersededBy)
		}
		given = given && l.Row <= head
		was, seen := carried[l.ChangeID]
		carried[l.ChangeID] = given && (was || !seen)
	}
	for change, all := range carried {
		if all {
			_ = s.MarkSession(host, session, markCoreChange, change)
		}
	}
}
