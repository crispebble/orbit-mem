// Package sessionlink holds the rules that say which tool calls of the event record belong to one conversation, so
// that a find and a later read can be taken as one. The usage metrics and the check of a search pack share what a
// learning cleanup is; which calls they link differs (Joinable, Calls).
package sessionlink

import (
	"encoding/json"
	"strings"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// RunPrefix starts the session id an MCP server gives itself when the host gave none (one run of the server).
const RunPrefix = "run-"

// Joinable says whether a tool call's session can be matched with the hooks' session: the MCP server makes up its
// own id when the host gave none.
func Joinable(session string) bool {
	return session != "" && !strings.HasPrefix(session, RunPrefix)
}

// Cleanups follows the learning cleanup of each conversation. The cleanup agent is a subagent, so its finds and
// reads carry the session of the conversation that started it: from the material call to the done call they are
// not the conversation's. An agent that dies never calls done, so the span ends at the latest when the ticket
// expires (memory.LearnRunTTL from a moment no later than the material call). The conversation's own finds and
// reads made inside the span are left out too; the events do not tell the two apart.
type Cleanups map[string]int64 // 대화 → 빼기가 끝나는 시각(ms)

// Skip notes the learning calls and says whether e is a find or a read made inside a cleanup. conv is the
// conversation of e, or "" when it is not known, and ok whether its call succeeded. Events must be given oldest first.
func (k Cleanups) Skip(e memory.Event, conv string, ok bool) bool {
	if conv == "" {
		return false
	}
	switch e.Kind {
	case memory.EventToolPrefix + "memory_learn_material":
		if ok {
			k[conv] = e.At + memory.LearnRunTTL.Milliseconds()
		}
	case memory.EventToolPrefix + "memory_learn_done":
		delete(k, conv)
	case memory.EventToolPrefix + "memory_find", memory.EventToolPrefix + "memory_get":
		return e.At < k[conv]
	}
	return false
}

// Calls links the tool calls of one record with each other for the check of a search pack. The zero value is ready.
// Give it the tool events oldest first, all of them, since the calls that mark a cleanup are what leave finds and
// reads out. It does not join the sessions of a conversation that /clear or a compaction split (the tools keep the id
// they started with).
type Calls struct{ cleanups Cleanups }

// Key is the same for calls that may be of one conversation: the session, that of a subagent being the one that
// started it, and a session the MCP server made up being as good as another. A call without a session has the project
// scope of its folder, which every event keeps, under a key that is no session's. Key is "" for a find or read of a
// learning cleanup, and when there is neither.
func (c *Calls) Key(e memory.Event) string {
	if c.cleanups == nil {
		c.cleanups = Cleanups{}
	}
	var d struct {
		OK *bool `json:"ok"`
	}
	_ = json.Unmarshal(e.Data, &d)
	conv, _, _ := strings.Cut(e.Session, "/")
	if e.Session == "" && e.Scope != "" {
		conv = "folder\x00" + e.Scope
	}
	if c.cleanups.Skip(e, conv, d.OK == nil || *d.OK) {
		return ""
	}
	return conv
}
