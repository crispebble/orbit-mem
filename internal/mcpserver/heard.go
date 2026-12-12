package mcpserver

import (
	"fmt"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 사용자 말 대조와 저장 순간 따라잡기(계획 · 묻지 않고 알아서 하는 기억 관리 T3, 명세 V-5·V-7·V-8). 저장 출처의 발췌(목록)와
// memory_update·proposal_decide·memory_forget의 userQuote를 같은 규칙으로 사용자 발언 기록과 대조한다(heard):
//
//   - 대조는 지금처럼 모든 호스트·모든 세션의 최근 UtteranceDays일 발언과 한다. 세션은 따라잡을 기록을 고르는 데만 쓴다.
//   - 하나라도 기록에 없거나 기록이 하나도 없으면, 이 연결이 자기 대화를 알 때(canCatchUp) 그 대화의 기록에서 아직 읽지 않은
//     줄을 한 번 읽어(Transcript.CatchUp) 발언으로 남기고 한 번 더 대조한다. 대화를 모르면(세션 환경 변수 없음, 실행 id로
//     대신한 세션, 지금 세션을 확정하지 못함) 따라잡지 않고 처음 대조 그대로다.
//   - 실패는 닫힌 쪽이다: 대조 오류나 기록에 없는 말은 사용자 말로 쓰지 않는다. 기록이 하나도 없을 때만(기록을 남기지 않는
//     호스트) 지금처럼 받고 「대조 못 함」을 알린다.

// RunSessionPrefix starts the session id an MCP server gives itself when the host gave none (one run of the
// server). Such a session has no conversation record to catch up with.
const RunSessionPrefix = "run-"

// Transcript is the port of the save-time catch-up: CatchUp reads the part of the conversation record of host
// and session (the session the server was started in; the reader follows the conversation to the session it is
// in now) that was not read yet, and records the person's words in it. It reports whether it recorded
// anything new. A conversation it cannot settle or a record it cannot read is skipped; its error is dropped.
type Transcript interface {
	CatchUp(s *memory.Store, host, session string) (bool, error)
}

// maxExcerpts bounds the excerpts of one quote source.
const maxExcerpts = 20

// excerptClip is how much of a failed excerpt the answer repeats.
const excerptClip = 60

// hostSession is the host's own session id of this connection, "" when the server does not know it (none, or
// its own run id standing in for one). Only such a session keeps an ask to confirm a change of the user's rule or
// decision and passes a confirmation (D5, confirm.go).
func (o Options) hostSession() string {
	if strings.HasPrefix(o.Session, RunSessionPrefix) {
		return ""
	}
	return o.Session
}

// canCatchUp says whether this connection knows its conversation: a host, the host's session id (not one the
// server made itself) and a reader.
func (o Options) canCatchUp() bool {
	return o.Transcript != nil && o.Host != "" && o.hostSession() != ""
}

// matchAll matches each text against the user's utterances of every host and session: the results in order
// and the latest time of the matched ones.
func (h handlers) matchAll(texts []string) ([]memory.QuoteMatch, int64, error) {
	ms := make([]memory.QuoteMatch, 0, len(texts))
	var at int64
	for _, t := range texts {
		m, when, err := h.s.MatchQuote("", "", t)
		if err != nil {
			return nil, 0, err
		}
		ms = append(ms, m)
		at = max(at, when)
	}
	return ms, at, nil
}

// heard matches texts by the rules in this file's head: when one is not matched it catches up once with the
// conversation's record, if the connection knows it, and matches all again.
func (h handlers) heard(texts []string) ([]memory.QuoteMatch, int64, error) {
	var ms []memory.QuoteMatch
	var at int64
	err := h.retried(func() (bool, error) {
		var err error
		ms, at, err = h.matchAll(texts)
		return !slices.ContainsFunc(ms, func(m memory.QuoteMatch) bool { return m != memory.QuoteMatched }), err
	})
	return ms, at, err
}

// retried runs try, a match against the recorded utterances that reports whether it found what it needs. When it
// did not (and failed with no error) and the connection knows its conversation, it catches up once with the
// conversation's record and runs try again: the last run's results are the caller's. A catch-up that fails
// leaves the record as it was, so the second run gives what the first gave.
func (h handlers) retried(try func() (bool, error)) error {
	done, err := try()
	if err != nil || done || !h.o.canCatchUp() {
		return err
	}
	_, _ = h.o.Transcript.CatchUp(h.s, h.o.Host, h.o.Session)
	_, err = try()
	return err
}

// quoteTexts are the excerpts of a quote source: excerpt, then each of more, without the blank ones.
func quoteTexts(excerpt string, more []string) []string {
	var out []string
	for _, t := range append([]string{excerpt}, more...) {
		if strings.TrimSpace(t) != "" {
			out = append(out, t)
		}
	}
	return out
}

// clipped are the texts at excerptClip runes each, in 「」, for an answer.
func clipped(texts []string) string {
	out := make([]string, len(texts))
	for i, t := range texts {
		r := []rune(strings.TrimSpace(t))
		if len(r) > excerptClip {
			r = append(r[:excerptClip], '…')
		}
		out[i] = "「" + string(r) + "」"
	}
	return strings.Join(out, ", ")
}

// userWords checks the userQuote of a change (memory_update, proposal_decide, memory_forget) like a quote
// source (heard) and gives the words the change may carry as the user's, with what the caller should know.
// Words not found in the user's utterances, or a check that fails, are not the user's: "" is given, so a change
// that needs the user's words is refused by the store and the AI learns why from the notes. Without utterances
// to compare with the words are taken, unchecked. A person's own channel (TrustLimit owner, actor user) is not
// checked.
func (h handlers) userWords(quote string) (string, []string) {
	if strings.TrimSpace(quote) == "" || h.o.TrustLimit == memory.TrustOwner || h.o.who("", "").Actor == memory.ActorUser {
		return quote, nil
	}
	ms, _, err := h.heard([]string{quote})
	switch {
	case err != nil:
		return "", []string{i18n.T("trail.user_quote.error")}
	case ms[0] == memory.QuoteMatched:
		return quote, nil
	case ms[0] == memory.QuoteNotFound:
		return "", []string{i18n.T("trail.user_quote.not_found", memory.UtteranceDays)}
	}
	return quote, []string{i18n.T("trail.user_quote.unchecked", memory.UtteranceDays)}
}

// withNotes adds notes to the error of a refused change.
func withNotes(err error, notes []string) error {
	if len(notes) == 0 {
		return err
	}
	return fmt.Errorf("%w (%s)", err, strings.Join(notes, " "))
}
