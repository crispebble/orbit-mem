package mcpserver

import (
	"context"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/transcript"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// CleanupAgentKind is the agent kind of the learning cleanup agent: the value host.CleanupAgentKind has, which
// this package cannot import (host depends on it). A test in an outside package keeps the two equal. It is
// the memory.LearnOptions.SkipAgent of both learning calls, so the cleanup agent's own injection events are not
// counted as memories put into a session.
const CleanupAgentKind = "orbit-mem:cleanup"

// LearnTicketIn is the input of memory_learn_material and memory_learn_done: the lock ticket the cleanup was
// started with. The tools take no other argument; what a ticket allows is decided by memory.Store.
type LearnTicketIn struct {
	Ticket string `json:"ticket"`
}

// LearnReportIn is memory_learn_report's input. Each item has the fields of memory.LearnItem; the cleanup
// agent's definition tells which kind needs which.
type LearnReportIn struct {
	Ticket string             `json:"ticket"`
	Items  []memory.LearnItem `json:"items"`
}

// LearnMaterialOut is memory_learn_material's result: the material as memory.LearnMaterial gives it, and why
// its digests are left out when this connection cannot read a conversation record.
type LearnMaterialOut struct {
	memory.LearnMaterial
	DigestNote string `json:"digestNote,omitempty"`
}

// digestReader is what Options.Transcript gives besides the catch-up when it can read a session's record
// for the material (transcript.Reader).
type digestReader interface {
	Digest(s *memory.Store, host, session string) (transcript.Digest, error)
}

// sessionDigest adapts the connection's transcript reader to memory.SessionDigest, or gives nil when it has
// none (the material then leaves every digest out). The digest is computed on the spot and written nowhere.
func (h handlers) sessionDigest() memory.SessionDigest {
	r, ok := h.o.Transcript.(digestReader)
	if !ok {
		return nil
	}
	return func(host, session string) (memory.LearnDigest, error) {
		d, err := r.Digest(h.s, host, session)
		if err != nil {
			return memory.LearnDigest{}, err
		}
		var out memory.LearnDigest
		for _, t := range d.Turns {
			switch t.Role {
			case transcript.RoleUser:
				out.Prompts = append(out.Prompts, t.Text)
			case transcript.RoleAssistant:
				out.Replies = append(out.Replies, t.Text)
			case transcript.RoleTool:
				out.Tools = append(out.Tools, t.Text)
			}
		}
		return out, nil
	}
}

func (h handlers) learnOptions() memory.LearnOptions {
	return memory.LearnOptions{Digest: h.sessionDigest(), SkipAgent: CleanupAgentKind}
}

// learnMaterial gives the material of the ticket's run. Every refusal is the store's error as the tool error;
// nothing of the ticket or of the material's words is put in an event.
func (h handlers) learnMaterial(_ context.Context, _ *mcp.CallToolRequest, in LearnTicketIn) (*mcp.CallToolResult, LearnMaterialOut, error) {
	m, err := h.s.LearnMaterial(in.Ticket, h.learnOptions())
	if err != nil {
		r, _ := toolError(err)
		return r, LearnMaterialOut{}, nil
	}
	out := LearnMaterialOut{LearnMaterial: m}
	if h.sessionDigest() == nil {
		out.DigestNote = i18n.T("learn.tool.no_digest")
	}
	return nil, out, nil
}

// learnReport hands the items to the store, which checks the ticket, the limit, the user's words and the
// ledger. A rejected item is in the result with its reason; only a ticket the store refuses is a tool error.
func (h handlers) learnReport(_ context.Context, _ *mcp.CallToolRequest, in LearnReportIn) (*mcp.CallToolResult, memory.LearnReportResult, error) {
	res, err := h.s.LearnReport(in.Ticket, in.Items, h.learnOptions())
	if err != nil {
		r, _ := toolError(err)
		return r, memory.LearnReportResult{}, nil
	}
	return nil, res, nil
}

// learnDone finishes the ticket's run; a second call answers that it was already finished.
func (h handlers) learnDone(_ context.Context, _ *mcp.CallToolRequest, in LearnTicketIn) (*mcp.CallToolResult, memory.LearnDoneResult, error) {
	res, err := h.s.LearnDone(in.Ticket)
	if err != nil {
		r, _ := toolError(err)
		return r, memory.LearnDoneResult{}, nil
	}
	return nil, res, nil
}

// addLearnTools registers the three learning tools beside the others. They are for the cleanup agent; the
// host's call list does not carry them, and the lock ticket is what lets a call do anything.
func addLearnTools(srv *mcp.Server, h handlers) {
	addPlain(srv, &mcp.Tool{Name: "memory_learn_material", Description: "정리 에이전트 전용(잠금 표 필요). 정리할 세션의 재료를 받는다.", Annotations: writeHints(false, true)},
		track(h, "memory_learn_material", h.learnMaterial, func(_ LearnTicketIn, out LearnMaterialOut) map[string]any {
			return map[string]any{"sessions": len(out.Sessions), "runes": out.Runes, "digestErrors": out.DigestErrors}
		}))
	addPlain(srv, &mcp.Tool{Name: "memory_learn_report", Description: "정리 에이전트 전용(잠금 표 필요). 정리 결과 항목(50개 이하)을 보고한다.", Annotations: writeHints(false, false)},
		track(h, "memory_learn_report", h.learnReport, func(in LearnReportIn, out memory.LearnReportResult) map[string]any {
			applied := 0
			for _, it := range out.Items {
				if it.Applied {
					applied++
				}
			}
			return map[string]any{"items": len(in.Items), "applied": applied}
		}))
	addPlain(srv, &mcp.Tool{Name: "memory_learn_done", Description: "정리 에이전트 전용(잠금 표 필요). 정리를 끝낸다.", Annotations: writeHints(false, true)},
		track(h, "memory_learn_done", h.learnDone, func(_ LearnTicketIn, out memory.LearnDoneResult) map[string]any {
			return map[string]any{"already": out.Already}
		}))
}

// learnResponseMaxRunes is a placeholder until the fix.
var learnResponseMaxRunes = 45000
