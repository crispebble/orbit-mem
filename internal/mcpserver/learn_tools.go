package mcpserver

import (
	"context"
	"encoding/json"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// CleanupAgentKind is the agent kind of the learning cleanup agent: the value host.CleanupAgentKind has, which
// this package cannot import (host depends on it). A test in an outside package keeps the two equal. It is
// the memory.LearnOptions.SkipAgent of both learning calls, so the cleanup agent's own injection events are not
// counted as memories put into a session.
const CleanupAgentKind = "orbit-mem:cleanup"

// LearnMaterialIn is the input of memory_learn_material: the lock ticket the cleanup was started with, and which page of
// the material (from 1). An agent that knows no pages leaves page out and gets the first.
type LearnMaterialIn struct {
	Ticket string `json:"ticket"`
	Page   int    `json:"page,omitempty" jsonschema:"재료의 쪽 번호. 비우면 1쪽이다. 앞 쪽의 답이 more: true일 때만 다음 쪽을 청한다"`
}

// LearnTicketIn is the input of memory_learn_done: the ticket alone. What a ticket allows is decided by memory.Store.
type LearnTicketIn struct {
	Ticket string `json:"ticket"`
}

// LearnReportIn is memory_learn_report's input. Each item has the fields of memory.LearnItem; the cleanup
// agent's definition tells which kind needs which. The items are applied at once, as one change.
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

// learnOptions are what this connection gives both learning calls: its transcript reader, when it has one (the material
// then leaves every digest out and a correction's quote cannot be checked without it), and the pages of the setting. What
// is read of a record is computed on the spot and written nowhere.
func (h handlers) learnOptions() memory.LearnOptions {
	o := memory.LearnOptions{SkipAgent: CleanupAgentKind}
	if h.o.LoadLearnPages != nil {
		o.Pages = h.o.LoadLearnPages()
	}
	if r := h.o.Transcript; r != nil {
		o.Digest = func(host, session string, w memory.LearnWindow) (memory.LearnDigest, error) {
			return r.Digest(h.s, host, session, w)
		}
		o.Said = func(host, session, quote string) (bool, error) { return r.Said(h.s, host, session, quote) }
		o.ChangedAt = func(host, session string) (int64, error) { return r.ChangedAt(h.s, host, session) }
		o.SpokeAt = func(host, session string, until int64) (int64, error) { return r.SpokeAt(h.s, host, session, until) }
	}
	return o
}

// learnSpace adds to o what the account's space on a server is to the cleanup, for its material. A space this binary cannot read
// has no place: the cleanup then changes no memory of it.
func learnSpace(sp *space, o *memory.LearnOptions) {
	if sp == nil {
		return
	}
	if o.Settled = sp.Settled; sp.Early != nil {
		o.Early = sp.Early()
	}
	if sp.replica() {
		// 재료는 아직 보내지 못한 쓰기까지 얹은 것에서 읽는다: 방금 세션이 저장한 것을 또 저장하지 않게. 그 쓰기로 바뀐 것은 보내고
		// 나면 재료의 자리보다 새것이라, 그 기억을 고치는 항목은 stale로 돌아올 수 있다.
		o.Space, o.SpaceReadOnly = sp.s, sp.ReadOnly || sp.Broken != nil || sp.Learn == nil
		o.SpaceAt, o.InSpace = sp.s.ReplicaPosition, func(id string) bool { return hasMemory(id)(sp.s) }
	}
}

// learnSend is learnSpace for a report: with the way to send to the space, unless it may only be read or its settings are broken.
// What is new then stays on this device (memory.LearnOptions.Takes).
func learnSend(sp *space, o *memory.LearnOptions) {
	learnSpace(sp, o)
	if sp == nil {
		return
	}
	if sp.confirm(); sp.Broken == nil && !sp.ReadOnly && sp.Learn != nil {
		o.Takes, o.Send, o.SendMax = sp.takes, sp.Learn, sp.LearnMax
	}
}

// learnMaterial gives a page of the material of the ticket's run. Every refusal is the store's error as the tool error;
// nothing of the ticket or of the material's words is put in an event.
func (h handlers) learnMaterial(_ context.Context, _ *mcp.CallToolRequest, in LearnMaterialIn) (*mcp.CallToolResult, LearnMaterialOut, error) {
	o, out := h.learnOptions(), LearnMaterialOut{}
	if o.Digest == nil {
		out.DigestNote = i18n.T("learn.tool.no_digest")
	}
	// 재료 상한은 재료의 JSON만 센다. 껍데기(digestNote·키 이름)의 크기를 먼저 재어 상한에서 뺀다: 저장소가 준 것으로 적은 뒤에
	// 응답을 줄이면, 에이전트가 받지 못한 말이 읽은 것으로 남는다.
	bare, _ := json.Marshal(out.LearnMaterial)
	o.MaxRunes = min(memory.LearnMaterialMaxRunes, learnResponseMaxRunes-(responseRunes(out)-utf8.RuneCount(bare)))
	o.Page = in.Page
	sp := h.cloud()
	defer sp.close()
	learnSpace(sp, &o)
	m, err := h.s.LearnMaterial(in.Ticket, o)
	if err != nil {
		r, _ := toolError(err)
		return r, LearnMaterialOut{}, nil
	}
	out.LearnMaterial = m
	return nil, out, nil
}

// responseRunes is the characters of the response content the SDK writes for out: its JSON.
func responseRunes(out LearnMaterialOut) int {
	b, _ := json.Marshal(out)
	return utf8.RuneCount(b)
}

// learnReport hands the items to the store, which checks the ticket, the limits, the entry check, the write policy
// and the quotes against what the user said in the session, applies them as one change and writes the ledger. The items for
// memories of the account's space go there as one change of their own. A rejected item is in the result with its reason; only a
// ticket the store refuses is a tool error.
func (h handlers) learnReport(_ context.Context, _ *mcp.CallToolRequest, in LearnReportIn) (*mcp.CallToolResult, memory.LearnReportResult, error) {
	o := h.learnOptions()
	sp := h.cloud()
	defer sp.close()
	learnSend(sp, &o)
	res, err := h.s.LearnReport(in.Ticket, in.Items, o)
	if err != nil {
		r, _ := toolError(err)
		return r, memory.LearnReportResult{}, nil
	}
	h.changed()
	return nil, res, nil
}

// learnDone finishes the ticket's run; a second call answers that it was already finished.
func (h handlers) learnDone(_ context.Context, _ *mcp.CallToolRequest, in LearnTicketIn) (*mcp.CallToolResult, memory.LearnDoneResult, error) {
	res, err := h.s.LearnDone(in.Ticket)
	if err != nil {
		r, _ := toolError(err)
		return r, memory.LearnDoneResult{}, nil
	}
	h.changed()
	return nil, res, nil
}

// addLearnTools registers the three learning tools beside the others. They are for the cleanup agent; the
// host's call list does not carry them, and the lock ticket is what lets a call do anything.
func addLearnTools(srv *mcp.Server, h handlers) {
	addPlain(srv, &mcp.Tool{Name: "memory_learn_material", Description: "정리 에이전트 전용(잠금 표 필요). 정리할 세션의 재료를 한 쪽씩 받는다.", Annotations: writeHints(false, true)},
		track(h, "memory_learn_material", h.learnMaterial, func(_ LearnMaterialIn, out LearnMaterialOut) map[string]any {
			return map[string]any{"page": out.Page, "sessions": len(out.Sessions), "runes": out.Runes, "digestErrors": out.DigestErrors}
		}))
	addPlain(srv, &mcp.Tool{Name: "memory_learn_report", Description: "정리 에이전트 전용(잠금 표 필요). 정리 결과 항목(50개 이하)을 보고한다. 항목은 승인 없이 바로 적용되고 보고 한 번이 변경 하나로 남는다.", Annotations: writeHints(false, false)},
		track(h, "memory_learn_report", h.learnReport, func(in LearnReportIn, out memory.LearnReportResult) map[string]any {
			applied, pending := 0, 0
			for _, it := range out.Items {
				if it.Applied {
					applied++
				} else if it.State != "" {
					pending++
				}
			}
			data := map[string]any{"items": len(in.Items), "applied": applied}
			if pending > 0 {
				data["pending"] = pending
			}
			return data
		}))
	addPlain(srv, &mcp.Tool{Name: "memory_learn_done", Description: "정리 에이전트 전용(잠금 표 필요). 정리를 끝낸다.", Annotations: writeHints(false, true)},
		track(h, "memory_learn_done", h.learnDone, func(_ LearnTicketIn, out memory.LearnDoneResult) map[string]any {
			return map[string]any{"already": out.Already}
		}))
}

// learnResponseMaxRunes is the most characters the material tool's response content has. The host saves a
// longer response to a file the cleanup agent cannot open (see memory.LearnMaterialMaxRunes), so the response
// is held under it as a whole, the JSON around the material included. A variable so a test can lower it.
var learnResponseMaxRunes = 45000
