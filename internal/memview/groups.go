// Package memview turns the ledger and the memories into what the memory pages show: groups of changes, their
// rows and sentences, the changed words and the places memories apply to. It opens no database, space or account.
package memview

import (
	"cmp"
	"slices"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// Say gives the text of a message key in the language of the page, formatted with args.
type Say func(key string, args ...any) string

// GroupBy says what the changes of a group share.
type GroupBy string

const (
	BySession GroupBy = "session" // 한 세션
	ByLearn   GroupBy = "learn"   // 배우는 정리 한 번
	ByDay     GroupBy = "day"     // 통로와 연결의 하루
	ByUnknown GroupBy = "unknown" // 어디에서 바꿨는지 적히지 않은 하루
)

// Group is the first changes that one place made one after another.
type Group struct {
	// ID is the first change of the group written last; Page continues after it.
	ID string
	By GroupBy
	// At is the latest time among the first changes (Unix ms).
	At int64
	// Actor, Channel, Session, Host and Connection are those of the change ID. A ByDay group shares Channel and
	// Connection, a BySession group Session.
	Actor, Channel, Session, Host, Connection string
	// Changes are the first changes, the one written last first.
	Changes []string
}

// Groups makes the groups of heads, the lines of the ledger in the order they were written, the group with the
// latest change first. A line that reverts another makes no group. Days are those of loc. To keep pages steady
// while changes arrive, give for every page the lines up to the one that was last in the ledger when the first
// page was made. That is not the ID of a group of that page: a group can have lines before and after it.
func Groups(heads []memory.LedgerHead, loc *time.Location) []Group {
	type key struct {
		by                     GroupBy
		id, channel, conn, day string
	}
	at := map[key]int{}
	var out []Group
	// 새 줄부터 보아 묶음의 첫 줄이 그 묶음의 가장 새것이 되게 한다.
	for i := len(heads) - 1; i >= 0; i-- {
		h := heads[i]
		if h.RevertOf != "" {
			continue
		}
		var k key
		switch {
		case h.Channel == memory.ChannelLearnReport || h.Kind == memory.ChangeLearnReport:
			k = key{by: ByLearn, id: h.ID}
		case h.Session != "":
			k = key{by: BySession, id: h.Session}
		case h.Channel == "" || h.Connection == "":
			k = key{by: ByUnknown, day: time.UnixMilli(h.At).In(loc).Format(time.DateOnly)}
		default:
			k = key{by: ByDay, channel: h.Channel, conn: h.Connection, day: time.UnixMilli(h.At).In(loc).Format(time.DateOnly)}
		}
		n, ok := at[k]
		if !ok {
			n = len(out)
			at[k] = n
			out = append(out, Group{ID: h.ID, By: k.by, At: h.At, Actor: h.Actor, Channel: h.Channel,
				Session: h.Session, Host: h.Host, Connection: h.Connection})
		}
		out[n].At = max(out[n].At, h.At)
		out[n].Changes = append(out[n].Changes, h.ID)
	}
	// 때가 같으면 나중에 적힌 묶음이 앞에 남는다(안정 정렬). 시계가 뒤로 가도 차례가 흔들리지 않는다.
	slices.SortStableFunc(out, func(a, b Group) int { return cmp.Compare(b.At, a.At) })
	return out
}

// Page is the n groups that follow the group after, or the first n when after is empty or names no group. n
// of 0 or less takes all that are left.
func Page(groups []Group, after string, n int) []Group {
	if after != "" {
		if i := slices.IndexFunc(groups, func(g Group) bool { return g.ID == after }); i >= 0 {
			groups = groups[i+1:]
		}
	}
	if n > 0 && len(groups) > n {
		groups = groups[:n]
	}
	return groups
}
