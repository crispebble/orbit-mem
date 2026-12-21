package memory

import (
	"database/sql"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 확정 규칙(A2, 설계 · orbit-code 자율 완수와 학습 「확정 규칙」, 계획 · AU-6). 규칙은 이 저장 계층에 있다:
// 회고든 다른 자동화든 이 API를 거치면 같은 규칙을 지킨다.

// Who writes: the person (CLI), the AI in a host conversation,
// or an automation such as the daily tidy. A tool argument never sets it; the
// server option or the process environment does.
const (
	ActorUser       = "user"       // 사람: CLI
	ActorAI         = "ai"         // 호스트 대화 중의 AI
	ActorAutomation = "automation" // 하루 정리 같은 자동화(옛 회고도)
)

// Actors are the writers the store knows.
var Actors = []string{ActorUser, ActorAI, ActorAutomation}

// Who is the writer of a change and, when the person's channel gives them, the user's own words that ask for
// it. No change needs the words any more (명세 · orbit-mem 2판 6절) except a forget by other than the person;
// words given stay on the changed memory as a quote source.
type Who struct {
	Actor     string // 비우면 사람(user)
	UserQuote string // 사용자 말 그대로. 주면 바꾼 기억에 사용자 말 출처로 남는다
	Ref       string // 그 말의 위치(호스트:세션 id 같은 것)
}

func (w Who) actor() string {
	if w.Actor == "" {
		return ActorUser
	}
	return w.Actor
}

func (w Who) human() bool { return w.actor() == ActorUser }

func (w Who) quote() string { return strings.TrimSpace(w.UserQuote) }

// ErrProtected means a change was refused because of what the user said or did: a forget without the user's
// words (forgetWordsError), an automation's undo of a change the person made, a save's choice to replace that
// the replacement table refuses.
var ErrProtected = i18n.Err("memory.err.protected")

// ErrForgetNeedsWords means a writer other than the person tried to forget memories without the user's
// words that ask for it. Forget returns it so that it is ErrProtected as well (명세 · memory_forget 5.1).
var ErrForgetNeedsWords = i18n.Err("memory.err.forget_words")

// ErrForgetAutomation means an automation tried to forget memories: it never does, words or not.
var ErrForgetAutomation = i18n.Err("memory.err.forget_automation")

// ErrForgotten means a memory or a save request points at a memory that was forgotten (deleted for good).
var ErrForgotten = i18n.Err("memory.err.forgotten")

// ErrLedgerForgotten means a ledger change cannot be reverted: a memory it changed was forgotten.
var ErrLedgerForgotten = i18n.Err("memory.err.ledger_forgotten")

// ErrAutoSkip means an automatic change has nothing left to do (already done another way).
var ErrAutoSkip = i18n.Err("memory.err.auto_skip")

// Policy holds the store's write settings. SeenDays and FollowedVerified are the settings
// confirmSeenDays and confirmFollowedVerified, still read and shown (audit) but acting on nothing:
// confirmation by evidence was removed (명세 · orbit-mem 2판 6절). CorrectionSessions is E2: measured
// on a copy of a real-use memory database and waiting for the user's decision; the default is the
// recommendation (계획 · AU-6 「E2」).
type Policy struct {
	SeenDays           int `json:"confirmSeenDays"`
	FollowedVerified   int `json:"confirmFollowedVerified"`
	CorrectionSessions int `json:"correctionRepeatSessions"` // 반복 교정 표시: 같은 대상 교정이 나온 세션 수
	// AutoMode is the setting autoMode (C-9; the setting is on by default, config.Default, while a zero Policy here
	// is off): on, a verified fact with a written ground replaces the user's words on its own, whether or not the
	// server read the ground again, kept in the ledger to be undone (replaceTable). Off, it stays a conflict.
	// Rules and decisions are never replaced that way.
	AutoMode bool `json:"autoMode"`
}

// DefaultPolicy is the recommendation until the user decides (E2).
func DefaultPolicy() Policy { return Policy{SeenDays: 2, FollowedVerified: 2, CorrectionSessions: 3} }

func (p Policy) orDefault() Policy {
	d := DefaultPolicy()
	if p.SeenDays < 1 {
		p.SeenDays = d.SeenDays
	}
	if p.FollowedVerified < 1 {
		p.FollowedVerified = d.FollowedVerified
	}
	if p.CorrectionSessions < 1 {
		p.CorrectionSessions = d.CorrectionSessions
	}
	return p
}

// protectedTx says whether memory id carries the user's own words.
func protectedTx(q querier, id string) (bool, error) {
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM sources WHERE memory_id=? AND kind=?`, id, SourceQuote).Scan(&n)
	return n > 0, err
}

// Protected says whether memory id carries the user's own words (a quote source). The replacement table reads
// it (oldGroundOf), and the cleanup agent leaves such memories alone (learnTargets).
func (s *Store) Protected(id string) (bool, error) { return protectedTx(s.db, id) }

// attachQuoteTx keeps the user's words that asked for a change on each memory: nothing when w carries none.
func attachQuoteTx(tx *sql.Tx, w Who, now int64, ids ...string) error {
	if w.quote() == "" {
		return nil
	}
	for _, id := range uniq(ids) {
		if err := addSourceTx(tx, id, Source{Kind: SourceQuote, Ref: w.Ref, Excerpt: w.quote()}, now); err != nil {
			return err
		}
	}
	return nil
}
