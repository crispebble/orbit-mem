package cloud

import (
	"bytes"
	"slices"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// ErrPushBehind is a push that cannot tell its memories apart from the writes that wait: nothing was moved.
var ErrPushBehind = i18n.Err("cloud.err.push_behind")

// names says whether the line deals with the memory id.
func (q Queued) names(id string) bool {
	_, mine := q.Mine[id]
	return mine || q.Subject == id || q.Memory == id || slices.Contains(q.Touches, id) || bytes.Contains(q.Request, []byte(id))
}

// PushBehind are the ids of the memories of list that a push leaves on the device for now, as a write that waits deals with them,
// and those that hang together with one of these by a link or a replacement. ErrPushBehind when it cannot be told.
//
// 기다리는 줄이 나중에 가서 같은 제목이나 주제나 핵심의 자리를 쓰면, 먼저 옮긴 기억을 대체하거나 그것에 합쳐진다. 이어진 기억을 따로 옮기면
// 이 기기에서 뺄 때 연결과 대체 표시가 사라진다(memory.Store.MoveOut).
func (d Dir) PushBehind(list []memory.Memory) (map[string]bool, error) {
	a, ok, err := d.Account()
	if err != nil || !ok || !exists(d.WaitingDB()) {
		return nil, err
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return nil, err
	}
	defer w.Close()
	lines, err := w.List(a.Device, StateWaiting)
	if err != nil || len(lines) == 0 {
		return nil, err
	}
	taken := map[string]bool{}
	for _, q := range lines {
		if q.Kind != KindTool || !q.whole() { // 정리의 줄은 무엇을 새로 저장하는지, 덜 채운 줄은 무엇을 다루는지 적혀 있지 않다
			return nil, ErrPushBehind
		}
		for _, name := range q.Touches {
			taken[name] = true
		}
	}
	salt, err := w.salt()
	if err != nil {
		return nil, err
	}
	behind := map[string]bool{}
	for _, m := range list {
		if slices.ContainsFunc(lines, func(q Queued) bool { return q.names(m.ID) }) ||
			slices.ContainsFunc(placesThere(salt, m, a.Device), func(at string) bool { return taken[at] }) {
			behind[m.ID] = true
		}
	}
	withTied(list, behind)
	return behind, nil
}

// placesThere are the keys of the places m takes on the server once the connection device has moved it.
func placesThere(salt string, m memory.Memory, device string) []string {
	m.Scope, m.Project = place.ToDevice(m.Scope, m.Project, device) // 서버의 이름이다. 줄은 사본과 같은 이름으로 적혀 있다
	p := placesOf(salt, m, m.Topic != "")
	if p.core != "" {
		p.keys = append(p.keys, p.core)
	}
	return p.keys
}

// withTied adds to ids every memory of list that hangs together with one of ids.
func withTied(list []memory.Memory, ids map[string]bool) {
	tied := map[string][]string{}
	tie := func(a, b string) { tied[a], tied[b] = append(tied[a], b), append(tied[b], a) }
	here := map[string]bool{}
	for _, m := range list {
		here[m.ID] = true
		if m.SupersededBy != "" {
			tie(m.ID, m.SupersededBy)
		}
		for _, l := range m.Links {
			tie(m.ID, l.MemoryID)
		}
	}
	var next []string
	for id := range ids {
		next = append(next, id)
	}
	for len(next) > 0 {
		id := next[len(next)-1]
		next = next[:len(next)-1]
		for _, other := range tied[id] {
			if here[other] && !ids[other] {
				ids[other], next = true, append(next, other)
			}
		}
	}
}
