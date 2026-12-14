package mcpserver

import (
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// 규칙·결정의 대화 확인(계획 · 묻지 않고 알아서 하는 기억 관리 T4, 명세 U-1~U-7, D5). 판정은 memory(confirm.go)가 하고, 여기서는
// 그 대화의 세션을 정하고(hostSession), confirmQuote를 그 세션의 발언 기록과 대조해 발언 시각을 넘기며(confirmWords), 묻는
// 답(SaveOut.Confirm)과 사유를 만든다.
//
//   - 확인 대조는 이 연결의 세션과, 대화 기록 읽기가 그 대화를 따라간 지금 세션(/clear·압축 뒤의 새 id)의 발언만 본다. 다른
//     대화나 세션 칸이 빈 옛 발언은 확인이 아니다. 대조가 실패하거나 맞은 발언이 물은 때보다 앞서면 대화 기록을 한 번
//     따라잡고(heard와 같은 retried) 다시 대조한다: 질문 카드로 한 확인은 요청 훅을 거치지 않고 대화 기록에만 남는다.
//   - 세션을 모르면(세션 없음, 실행 id) 묻기만 하고 대기를 남기지 않는다. 그래도 확인을 실어 오면 대체하지 않고 새 말을 후보로
//     저장해 옛 사용자 말과 어긋남으로 남긴다(saveUnconfirmed): 사용자의 새 말을 잃지 않되 사용자 말 규칙은 지킨다.

// sessionFollower is implemented by a Transcript that can tell the session a conversation started as session is
// in now (transcript.Reader.Current): after /clear the server keeps its first session id while the hooks record
// the person's words under the new one.
type sessionFollower interface {
	Current(s *memory.Store, host, session string) (string, string, error)
}

// confirmGistRunes bounds the gist of the old memory the ask quotes; confirmSummaryRunes its summary line.
const (
	confirmGistRunes    = 80
	confirmSummaryRunes = 200
)

// ConfirmOut is a user's rule or decision a save would replace with other words of the user (U-1): its id, title
// and first line, and what to ask the user.
type ConfirmOut struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Summary string `json:"summary,omitempty"`
	Ask     string `json:"ask"`
}

// conversation are the sessions whose utterances count as this conversation's: session, and the session the
// conversation went on under when the reader can tell it.
func (h handlers) conversation(session string) []string {
	out := []string{session}
	if f, ok := h.o.Transcript.(sessionFollower); ok && h.o.Host != "" {
		if cur, _, err := f.Current(h.s, h.o.Host, session); err == nil && cur != "" && cur != session {
			out = append(out, cur)
		}
	}
	return out
}

// confirmWords finds when the user said quote in this conversation, for a change that replaces the memories
// oldIDs with the user's confirmation (U-2): the latest matching utterance of the conversation's sessions. When
// none is found, or the latest is not after the latest open ask about them, it catches up once with the
// conversation's record and looks again. A failed match or a server that does not know its session gives
// SaidAt 0: the store then refuses (closed).
func (h handlers) confirmWords(quote string, oldIDs ...string) *memory.ConfirmWords {
	session := h.o.hostSession()
	if session == "" {
		return &memory.ConfirmWords{}
	}
	var asked int64
	for _, id := range oldIDs {
		if w, ok, err := h.s.ConfirmWaitOf(session, id); err == nil && ok {
			asked = max(asked, w.AskedAt)
		}
	}
	var at int64
	err := h.retried(func() (bool, error) {
		at = 0
		for _, sess := range h.conversation(session) {
			m, when, err := h.s.MatchQuote(h.o.Host, sess, quote)
			if err != nil {
				return false, err
			}
			if m == memory.QuoteMatched {
				at = max(at, when)
			}
		}
		return at > asked, nil
	})
	if err != nil {
		at = 0
	}
	return &memory.ConfirmWords{SaidAt: at}
}

// confirmedTranscript is a Transcript that can say it read the conversation's record to its end: CatchUpConfirmed
// gives the session the conversation is in now and nil only then. An exemption from asking (explicitWords)
// trusts that no later person utterance is unread, so it takes only this and fails closed on anything else (the
// plain CatchUp reports "nothing new" for a record it could not read).
type confirmedTranscript interface {
	CatchUpConfirmed(s *memory.Store, host, session string) (string, error)
}

// caughtUp reads the conversation's record to its end and gives the sessions that are the conversation's (the
// session the server was started in, and the one it went on in after a /clear). It is false, with nothing to
// trust, when the connection does not know its conversation, the reader cannot confirm, the record is missing,
// the current session is unsettled, a read fails or it stops at its limits.
func (h handlers) caughtUp() ([]string, bool) {
	session := h.o.hostSession()
	ct, ok := h.o.Transcript.(confirmedTranscript)
	if !ok || !h.o.canCatchUp() {
		return nil, false
	}
	cur, err := ct.CatchUpConfirmed(h.s, h.o.Host, h.o.Session)
	if err != nil || cur == "" {
		return nil, false
	}
	if cur == session {
		return []string{session}, true
	}
	return []string{session, cur}, true
}

// explicitWords is the exemption a call carries from asking (explicit.go, U-11·U-12), judged on the conversation
// record read to its end first: the person's typed skill call still being the last thing said in this conversation
// (Explicit skill), or directive with a quote that is the conversation's latest person utterance (Explicit said,
// limited to the memories only names, see ConfirmWords.Only; nil is not limited). A directive whose quote is not the latest gives
// NotLatest, so the ask says why. nil when neither applies, and whenever the record cannot be confirmed read (no
// session, no trail, an unsettled session, a failed or limited read): the change then asks as it did. The judging
// is the calling AI's; here only times and records are compared.
func (h handlers) explicitWords(directive bool, quote string, only []string) *memory.ConfirmWords {
	if h.o.hostSession() == "" || h.o.Host == "" {
		return nil
	}
	now := h.s.Now().UnixMilli()
	marked, err := h.s.HasExplicitMark(h.o.Host, now)
	if err != nil || (!marked && !directive) {
		return nil
	}
	sessions, ok := h.caughtUp()
	if !ok {
		return nil
	}
	if marked {
		if ok, err := h.s.ExplicitTurn(h.o.Host, sessions, now); err == nil && ok {
			return &memory.ConfirmWords{Explicit: memory.ExplicitSkill}
		}
	}
	if !directive || strings.TrimSpace(quote) == "" {
		return nil
	}
	latest, hash, err := h.s.LatestUtterance(h.o.Host, sessions)
	if err != nil || latest == 0 {
		return &memory.ConfirmWords{NotLatest: true}
	}
	if h.s.ExplicitGapAfter(h.o.Host, sessions, latest) { // 건너뛴 기록이 있으면 이 말이 가장 최근인지 알 수 없다
		return nil
	}
	for _, sess := range sessions {
		if m, at, err := h.s.MatchQuote(h.o.Host, sess, quote); err == nil && m == memory.QuoteMatched && at == latest {
			return &memory.ConfirmWords{Explicit: memory.ExplicitSaid, QuoteHash: hash, Only: only}
		}
	}
	return &memory.ConfirmWords{NotLatest: true}
}

// withExplicit adds the exemption ex (explicitWords) to the confirmation base a call already carries.
func withExplicit(base, ex *memory.ConfirmWords) *memory.ConfirmWords {
	if ex == nil {
		return base
	}
	out := memory.ConfirmWords{}
	if base != nil {
		out = *base
	}
	out.Explicit, out.QuoteHash, out.NotLatest, out.Only = ex.Explicit, ex.QuoteHash, ex.NotLatest, ex.Only
	return &out
}

// askOut is the answer of a save that wrote nothing and asks: each memory with what to ask, the choices of
// resolve, and why a confirmation it carried did not pass.
func (h handlers) askOut(asks []memory.ConfirmAsk) SaveOut {
	var out SaveOut
	for _, a := range asks {
		gist := memory.ClipRunes(a.Title, confirmGistRunes)
		out.Confirm = append(out.Confirm, ConfirmOut{ID: a.ID, Title: a.Title, Summary: memory.ClipRunes(firstLine(a.Body), confirmSummaryRunes),
			Ask: i18n.T("confirm.ask", gist, a.ID)})
		out.Choices = append(out.Choices, resolveSupersede+":"+a.ID)
		for _, why := range []memory.ConfirmRefusal{a.Refused, a.NotExplicit} {
			if note := refusedNote(why, "confirmQuote"); note != "" && !slices.Contains(out.Warnings, note) {
				out.Warnings = append(out.Warnings, note)
			}
		}
	}
	out.Choices = append(out.Choices, resolveSkip)
	if h.o.hostSession() == "" {
		out.Warnings = append(out.Warnings, i18n.T("confirm.no_session"))
	}
	return out
}

// refusedNote is why a confirmation did not pass, for the caller: param is the input that carries the user's
// answer in the tool that asked (memory_save's confirmQuote, the others' userQuote).
func refusedNote(why memory.ConfirmRefusal, param string) string {
	switch why {
	case memory.ConfirmNoWait:
		return i18n.T("confirm.refused.no_wait", param)
	case memory.ConfirmExpired:
		return i18n.T("confirm.refused.expired", param)
	case memory.ConfirmOtherBody:
		return i18n.T("confirm.refused.other_body", param)
	case memory.ConfirmNotSaid:
		return i18n.T("confirm.refused.not_said", param, memory.UtteranceDays)
	case memory.ConfirmBeforeAsk:
		return i18n.T("confirm.refused.before_ask", param)
	case memory.ConfirmNotLatest:
		return i18n.T("confirm.refused.not_latest")
	case memory.ConfirmOtherTarget:
		return i18n.T("confirm.refused.other_target")
	}
	return ""
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}

// saveUnconfirmed saves si, whose confirmation could not be checked because the server does not know its
// session, as an AI's candidate: its source becomes a session source and the memory it named in Replaces a
// memory it goes against (Supersedes, which the table leaves as a conflict for the user's words), so the user's
// rule stays the current value and the new words are kept for the person to pick (audit list).
func (h handlers) saveUnconfirmed(si memory.SaveInput, links []LinkIn) (SaveOut, error) {
	si.Source.Kind, si.QuoteMatched, si.QuoteAt, si.Confirm = memory.SourceSession, false, 0, nil
	if si.Replaces != "" {
		si.Supersedes = append(slices.Clone(si.Supersedes), si.Replaces)
		si.Replaces = ""
	}
	out, err := h.saveNow(si, links)
	if err != nil {
		return SaveOut{}, err
	}
	out.Warnings = append(out.Warnings, i18n.T("confirm.unconfirmed_saved"))
	return out, nil
}

// updateConfirm is the confirmation a memory_update of memory id with the user's words quote carries: the asks
// it may meet are about id itself (its claim or applies-to changes, or it goes stale) and about the user's rules or decisions settling id's
// conflict pairs would replace (memory.ConfirmTargets).
func (h handlers) updateConfirm(id, quote string) *memory.ConfirmWords {
	if quote == "" || h.o.hostSession() == "" {
		return nil
	}
	targets, err := h.s.ConfirmTargets(id)
	if err != nil {
		return nil
	}
	return h.pendingConfirm(quote, append(targets, id)...)
}

// pendingConfirm is the confirmation a memory_update with the user's words quote carries when an ask about one
// of ids is open in this conversation: quote is then the user's answer to it, matched as confirmQuote is. Else
// nil (the store asks first).
func (h handlers) pendingConfirm(quote string, ids ...string) *memory.ConfirmWords {
	session := h.o.hostSession()
	if quote == "" || session == "" {
		return nil
	}
	var asked []string
	for _, t := range ids {
		if _, ok, err := h.s.ConfirmWaitOf(session, t); err == nil && ok {
			asked = append(asked, t)
		}
	}
	if len(asked) == 0 {
		return nil
	}
	return h.confirmWords(quote, asked...)
}

// askTool is the tool whose answer askText writes: what the no-session note tells the caller to do instead.
type askTool int

const (
	askUpdate askTool = iota
	askDecide
	askForget
)

// askUpdateText is the answer of a memory_update that changed nothing and asks: what to ask the user about each
// memory, why a confirmation it carried did not pass, and whether the connection can check one.
func (h handlers) askUpdateText(asks []memory.ConfirmAsk) string {
	return h.askText(askUpdate, asks)
}

// askDecideText is askUpdateText for a proposal_decide that approved nothing and asks: the proposal stays pending.
func (h handlers) askDecideText(asks []memory.ConfirmAsk) string {
	return h.askText(askDecide, asks)
}

// askForgetText is the answer of a memory_forget that forgot nothing and asks (U-10): the ids that need the
// user's confirmation, then what to ask about each.
func (h handlers) askForgetText(asks []memory.ConfirmAsk) string {
	ids := make([]string, len(asks))
	for i, a := range asks {
		ids[i] = a.ID
	}
	return i18n.T("confirm.forget_held", strings.Join(ids, ", ")) + "\n" + h.askText(askForget, asks)
}

// changeText says what an update was about to change of a memory (ConfirmAsk.Changes) for the ask, "" for a
// change of its claim alone, which keeps the edit's own ask.
func changeText(a memory.ConfirmAsk) string {
	if len(a.Changes) == 0 || slices.Equal(a.Changes, []memory.ConfirmChange{memory.ChangeEdit}) {
		return ""
	}
	var parts []string
	for _, c := range a.Changes {
		switch c {
		case memory.ChangeEdit:
			parts = append(parts, i18n.T("confirm.change.edit"))
		case memory.ChangeStale:
			parts = append(parts, i18n.T("confirm.change.stale"))
		case memory.ChangeScope:
			parts = append(parts, i18n.T("confirm.change.scope", place.AppliesTo(a.To)))
		}
	}
	return strings.Join(parts, ", ")
}

func (h handlers) askText(tool askTool, asks []memory.ConfirmAsk) string {
	var lines []string
	for _, a := range asks {
		gist := memory.ClipRunes(a.Title, confirmGistRunes)
		switch what := changeText(a); {
		case tool == askDecide:
			lines = append(lines, i18n.T("confirm.ask_decide", gist, a.ID))
		case slices.Contains(a.Changes, memory.ChangeForget):
			lines = append(lines, i18n.T("confirm.ask_forget", gist, a.ID))
		case what != "":
			lines = append(lines, i18n.T("confirm.ask_change", what, gist, what, a.ID))
		default:
			lines = append(lines, i18n.T("confirm.ask_update", gist, a.ID))
		}
		for _, why := range []memory.ConfirmRefusal{a.Refused, a.NotExplicit} {
			if note := refusedNote(why, "userQuote"); note != "" && !slices.Contains(lines, note) {
				lines = append(lines, note)
			}
		}
	}
	if h.o.hostSession() == "" {
		// 세션을 모르면 이 연결에서는 확인이 지나갈 수 없다: 묻고 「응」으로 다시 부르는 고리를 돌지 않게, 사람이 직접 할 길을 알린다.
		switch tool {
		case askDecide:
			lines = append(lines, i18n.T("confirm.no_session_decide"))
		case askForget:
			lines = append(lines, i18n.T("confirm.no_session_forget"))
		default:
			lines = append(lines, i18n.T("confirm.no_session_update"))
		}
	}
	return strings.Join(lines, "\n")
}
