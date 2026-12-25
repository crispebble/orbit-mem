package metrics

import (
	"encoding/json"
	"strings"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// SessionCalls applies, to a caller outside this package, the rules by which the usage metrics take the finds and
// reads of the record as one conversation's. The zero value is ready. It follows one record: give it the tool
// events oldest first, all of them, since the calls that mark a cleanup are what leave finds and reads out. It
// does not join the sessions of a conversation that /clear or a compaction split (the tools keep the id they
// started with).
type SessionCalls struct{ cleanup cleanupCalls }

// Key is the session e's call belongs to, the subagents' calls with their session, or "" when the call cannot be
// linked with another: no session, a session the MCP server made up, or a find or read of a learning cleanup.
func (c *SessionCalls) Key(e memory.Event) string {
	if c.cleanup == nil {
		c.cleanup = cleanupCalls{}
	}
	var d struct {
		OK *bool `json:"ok"`
	}
	_ = json.Unmarshal(e.Data, &d)
	conv, _, _ := strings.Cut(e.Session, "/")
	if c.cleanup.skip(e, conv, d.OK == nil || *d.OK) || !joinable(e.Session) {
		return ""
	}
	return conv
}
