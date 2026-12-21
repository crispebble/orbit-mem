package legacy

import (
	"slices"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 고정 사본(87ab0fb)은 스키마 8 전의 상태 넷(candidate·confirmed·stale·hidden)으로 판단한다. 스키마 8 DB에는 그 상태가
// 없으므로, 이 패키지는 기억을 읽을 때 옛 상태로 되돌려 본다(oldView): 「AI 추론」 태그(memory.InferredTag)가 달린 현재값은
// 옛 후보, 나머지 현재값은 확정, 대체·치움은 낡음이다. 태그는 이전이 단 표시라 옛 판에는 없었으므로 보이는 기억에서 뺀다.
// 이 상태는 이 패키지 안에서만 쓰고 DB에 쓰지 않는다.
const (
	oldCandidate = "candidate"
	oldConfirmed = "confirmed"
	oldStale     = "stale"
)

// oldView is m as the frozen copy saw it: its state of before schema 8 and its tags without memory.InferredTag.
func oldView(m memory.Memory) memory.Memory {
	inferred := slices.Contains(m.Tags, memory.InferredTag)
	if inferred {
		m.Tags = slices.DeleteFunc(slices.Clone(m.Tags), func(t string) bool { return t == memory.InferredTag })
	}
	switch {
	case m.State == memory.StateCurrent && inferred:
		m.State = oldCandidate
	case m.State == memory.StateCurrent:
		m.State = oldConfirmed
	default:
		m.State = oldStale
	}
	return m
}

// listOld is memory.Store.List by the old states: the memories whose oldView state is one of states.
func listOld(s *memory.Store, states ...string) ([]memory.Memory, error) {
	all, err := s.List(memory.LegacyStateFilter(states)...)
	if err != nil {
		return nil, err
	}
	out := make([]memory.Memory, 0, len(all))
	for _, m := range all {
		if v := oldView(m); slices.Contains(states, v.State) {
			out = append(out, v)
		}
	}
	return out, nil
}

// getOld is memory.Store.Get seen through oldView.
func getOld(s *memory.Store, id string) (memory.Memory, error) {
	m, err := s.Get(id)
	if err != nil {
		return m, err
	}
	return oldView(m), nil
}

// topicHeads is memory.TopicHeads as 87ab0fb read them (internal/memory/lifecycle.go): one value per (scope,
// topic), confirmed first, then the newest; candidates and stale memories lead only a topic with no confirmed one.
type topicHeads map[string]string

func topicKey(scope, topic string) string { return scope + "\x00" + topic }

// Superseding is the newer memory of m's topic that recall serves instead of m, or "".
func (h topicHeads) Superseding(m memory.Memory) string {
	if m.Topic == "" {
		return ""
	}
	if head := h[topicKey(m.Scope, m.Topic)]; head != m.ID {
		return head
	}
	return ""
}

// topicHeadsOld reads the topic heads of 87ab0fb: candidate, confirmed and stale memories with a topic, without
// volatile ones past their days and without those whose sources are all untrusted, confirmed first, then the
// newest created.
func topicHeadsOld(s *memory.Store) (topicHeads, error) {
	all, err := listOld(s, oldCandidate, oldConfirmed, oldStale)
	if err != nil {
		return nil, err
	}
	now := s.Now().UnixMilli()
	var ms []memory.Memory
	for _, m := range all {
		if m.Topic == "" || (m.ExpiresAt > 0 && m.ExpiresAt <= now) || memory.Untrusted(m.Trust) {
			continue
		}
		ms = append(ms, m)
	}
	slices.SortStableFunc(ms, func(a, b memory.Memory) int {
		if ca, cb := a.State == oldConfirmed, b.State == oldConfirmed; ca != cb {
			if ca {
				return -1
			}
			return 1
		}
		if a.CreatedAt != b.CreatedAt {
			if a.CreatedAt > b.CreatedAt {
				return -1
			}
			return 1
		}
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	h := topicHeads{}
	for _, m := range ms {
		if k := topicKey(m.Scope, m.Topic); h[k] == "" {
			h[k] = m.ID
		}
	}
	return h, nil
}
