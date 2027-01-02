package memory

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 쓰기 규칙. 누가(통로) 무엇을(동작) 어떤 믿음 등급으로 쓰는지에 따라 되는지를
// 표 하나(writePolicy)가 정한다. 규칙은 이 저장 계층에 있다: 대화·정리 보고·하루 정리·사람 명령 어느 통로로 오든 이
// API를 거치면 같은 규칙을 지킨다.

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
// it. No change needs the words any more except a forget by other than the person;
// words given stay on the changed memory as a quote source.
type Who struct {
	Actor string // 비우면 사람(user)
	// Channel is the way the change came (ChannelConversation, ChannelLearnReport, ChannelDaily, ChannelCLI): the
	// write policy decides by it (계획 P-8). Empty is read from Actor (channel).
	Channel   string
	UserQuote string // 사용자 말 그대로. 주면 바꾼 기억에 사용자 말 출처로 남는다
	Ref       string // 그 말의 위치(호스트:세션 id 같은 것)
	// Session and Host are where the writer works (the host's session id and the host's name): the ledger line
	// of the change keeps them, and a session revert finds the changes by Session (RevertSession).
	Session string
	Host    string
	// Connection is what the change came over, set by the assembly point and never by a request: "" is ConnectionLocal,
	// a device of a server is DeviceConnection, a person in the browser WebConnection.
	Connection string
	// collect, when set, is where a write puts what it changed instead of writing its own ledger line: a proposal's
	// approval writes one line for all the writes it makes (recordLedgerTx), with the memories they put out of
	// their seat and the sources and links they attached (finishChangeTx).
	collect *changeSet
}

func (w Who) actor() string {
	if w.Actor == "" {
		return ActorUser
	}
	return w.Actor
}

func (w Who) human() bool { return w.actor() == ActorUser }

// channel is the channel of the change: ChannelWeb for a web connection, whatever else w says; else the one given,
// else the one the actor writes by — the person by the command line, the AI in a conversation, an automation by the
// daily tidy (the cleanup agent's report names its own channel, as two automations cannot be told apart by the
// actor, 계획 P-8).
func (w Who) channel() string {
	// Channel보다 먼저 본다: 통로를 빠뜨리거나 잘못 준 웹 요청이 터미널의 권한(완전 삭제까지)을 얻지 않게 한다.
	if strings.HasPrefix(w.Connection, webConnection) {
		return ChannelWeb
	}
	if w.Channel != "" {
		return w.Channel
	}
	switch w.actor() {
	case ActorAI:
		return ChannelConversation
	case ActorAutomation:
		return ChannelDaily
	}
	return ChannelCLI
}

func (w Who) quote() string { return strings.TrimSpace(w.UserQuote) }

// ErrProtected means a change was refused because of what the user said or did: a forget without the user's
// words (forgetWordsError), an automation's undo of a change the person made.
var ErrProtected = i18n.Err("memory.err.protected")

// ErrForgetNeedsWords means a writer other than the person tried to forget memories without the user's
// words that ask for it. Forget returns it so that it is ErrProtected as well.
var ErrForgetNeedsWords = i18n.Err("memory.err.forget_words")

// ErrForgetAutomation means an automation, or a channel the write policy never lets forget, tried to forget
// memories: it never does, words or not. It is ErrNotAllowed as well.
var ErrForgetAutomation error = notAllowed{i18n.Err("memory.err.forget_automation")}

// notAllowed is a refusal with its own message that callers looking for ErrNotAllowed find too: wrapping
// ErrNotAllowed with fmt.Errorf would put its text in front of the message.
type notAllowed struct{ error }

func (notAllowed) Is(target error) bool { return target == ErrNotAllowed }

// ErrForgotten means a memory or a save request points at a memory that was forgotten (deleted for good).
var ErrForgotten = i18n.Err("memory.err.forgotten")

// ErrLedgerForgotten means a ledger change cannot be reverted: a memory it changed was forgotten.
var ErrLedgerForgotten = i18n.Err("memory.err.ledger_forgotten")

// ErrLedgerMoved means a ledger change cannot be reverted here: a memory it changed was moved to another store
// (MoveOut, which cloud push runs), not deleted.
var ErrLedgerMoved = i18n.Err("memory.err.ledger_moved")

// ErrAutoSkip means an automatic change has nothing left to do (already done another way).
var ErrAutoSkip = i18n.Err("memory.err.auto_skip")

// ErrSplitSettled means the mark of a split text to choose from is settled already: nothing was changed.
var ErrSplitSettled = i18n.Err("memory.err.split_settled")

// ErrChangedSince means the changes to revert are not as the caller saw them any more: nothing was changed.
var ErrChangedSince = i18n.Err("memory.err.changed_since")

// Policy holds the store's write settings. CorrectionSessions (E2) starts
// as a recommended value; Audit marks it policyPending.
type Policy struct {
	CorrectionSessions int `json:"correctionRepeatSessions"` // 반복 교정 표시: 같은 대상 교정이 나온 세션 수
}

// DefaultPolicy is the recommended policy (E2).
func DefaultPolicy() Policy { return Policy{CorrectionSessions: 3} }

func (p Policy) orDefault() Policy {
	if p.CorrectionSessions < 1 {
		p.CorrectionSessions = DefaultPolicy().CorrectionSessions
	}
	return p
}

// protectedTx says whether memory id carries the user's own words.
func protectedTx(q querier, id string) (bool, error) {
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM sources WHERE memory_id=? AND kind=?`, id, SourceQuote).Scan(&n)
	return n > 0, err
}

// Protected says whether memory id carries the user's own words (a quote source). It no longer guards a write: it
// marks the user's words in the core suggestions (coresuggest.go) and keeps the daily tidy from moving such a
// memory by a guessed word match (placemove.go).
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

// Write operations the policy table knows (the table's columns).
const (
	OpAdd       = "add"       // 새 기억
	OpEdit      = "edit"      // 고침(범위 옮기기 포함)
	OpSupersede = "supersede" // 다른 기억을 대체함(supersedes·Replaces·대체 동작)
	OpRemove    = "remove"    // 치움(removed, 되살릴 수 있음)
	OpForget    = "forget"    // 영구 삭제
	OpRevert    = "revert"    // 되돌리기·판 복원
	OpPin       = "pin"       // 상시 핵심에 올림
	OpChoose    = "choose"    // 두 글 가운데 고르기
)

// Permit is what the write policy allows for one write.
type Permit struct {
	// Allowed says the operation may be done at all by this channel with this trust.
	Allowed bool
	// Seat says the memory written may hold its topic seat (seat.go), and so replace the seat's holder: false for
	// a write that stands on untrusted sources only, which is kept current and found beside the holder.
	Seat bool
	// OverTrusted says the write may write over or replace a memory believed as owner or agent. A memory that is
	// itself untrusted may always be written over by an allowed write.
	OverTrusted bool
}

// channelCell is one cell of the channel table: allowed or not, with the limit the code path that writes on that
// channel holds (kept here so that the table reads as the spec does).
type channelCell struct {
	allowed bool
	note    string
}

// channelTable is the write policy by channel (rows) and operation (cells). A channel or an
// operation not in it is refused.
var channelTable = map[string]map[string]channelCell{
	ChannelConversation: {
		OpAdd: {true, ""}, OpEdit: {true, ""}, OpSupersede: {true, ""}, OpRemove: {true, ""}, OpRevert: {true, ""}, OpPin: {true, ""},
		// F-1 가: AI는 치움만 하고 영구 삭제는 사람 명령만이다(MCP에 영구 삭제 도구가 없다).
		OpForget: {false, "F-1: AI는 치움(remove)만"},
		OpChoose: {false, "두 글 고르기는 웹에서만"},
	},
	ChannelLearnReport: {
		OpAdd: {true, ""}, OpEdit: {true, ""}, OpSupersede: {true, ""}, OpPin: {true, ""},
		OpRemove: {true, "상시 핵심 내리기·치움은 보고 한 번에 5개까지(보고 실행이 센다, 계획 P-8)"},
		OpForget: {false, ""}, OpRevert: {false, "되돌리기는 사람·대화 AI가 한다"}, OpChoose: {false, ""},
	},
	ChannelDaily: {
		OpEdit:   {true, "product:? 기억을 제품 지도로 옮기기만"},
		OpRemove: {true, "날이 지난 휘발 기억의 만료만"},
		OpAdd:    {false, ""}, OpSupersede: {false, ""}, OpForget: {false, ""}, OpRevert: {false, ""}, OpPin: {false, ""},
		OpChoose: {false, ""},
	},
	ChannelCLI: {
		OpAdd: {true, ""}, OpEdit: {true, ""}, OpSupersede: {true, ""}, OpRemove: {true, ""}, OpForget: {true, ""}, OpRevert: {true, ""}, OpPin: {true, ""},
		OpChoose: {false, ""},
	},
	// 웹은 되돌리기와 두 글 고르기만이다. 화면을 잘못 만들어도 저장 계층이 막는다.
	ChannelWeb: {
		OpRevert: {true, ""}, OpChoose: {true, ""},
		OpAdd: {false, ""}, OpEdit: {false, ""}, OpSupersede: {false, ""}, OpRemove: {false, ""}, OpForget: {false, ""}, OpPin: {false, ""},
	},
}

// trustCell is what a write standing on one class of trust may do with an operation the channel allows.
type trustCell struct {
	allowed, seat, overTrusted bool
}

// trustTable is the policy for untrusted sources against the trusted rest: an untrusted write
// is kept current with its mark but takes no topic seat, replaces or writes over no trusted memory, and never goes
// into the core (D7). The trust of a write is the highest of the sources it stands on, owner when the user's words
// come with it.
var trustTable = map[bool]map[string]trustCell{
	false: { // 믿을 수 있음(owner·agent)
		OpAdd: {true, true, true}, OpEdit: {true, true, true}, OpSupersede: {true, true, true}, OpRemove: {true, true, true},
		OpForget: {true, true, true}, OpRevert: {true, true, true}, OpPin: {true, true, true}, OpChoose: {true, true, true},
	},
	true: { // 믿을 수 없음(untrusted·system)
		OpAdd: {true, false, false}, OpEdit: {true, false, false}, OpSupersede: {true, false, false}, OpRemove: {true, false, false},
		OpForget: {true, false, false}, OpRevert: {true, false, false}, OpPin: {false, false, false},
		OpChoose: {false, false, false}, // 바깥 글은 골라도 지금 글이 되지 않는다
	},
}

// writePolicy is the write policy (계획 P-8): what channel may do with op when the write stands on trust (a trust
// level of trust.go; "" is agent). It is a pure function of its arguments and reads no database (계획 P-10), so
// the same table holds whatever store is behind it. The callers in this package check it before they write:
// save (add, supersede), update (edit, remove), the replacement of a named memory (supersede), the topic seat
// (seatOf), pin (core.go), forget, and the links, review marks and audit marks (as edit).
func writePolicy(channel, op, trust string) Permit {
	c, ok := channelTable[channel][op]
	if !ok || !c.allowed {
		return Permit{}
	}
	t := trustTable[Untrusted(trust)][op]
	return Permit{Allowed: t.allowed, Seat: t.seat, OverTrusted: t.overTrusted}
}

// mayWriteOver says whether a write allowed with permit p may write over or replace a memory of trust cur.
func (p Permit) mayWriteOver(cur string) bool {
	return p.Allowed && (p.OverTrusted || Untrusted(cur))
}

// ErrNotAllowed means the write policy does not allow the operation on the channel it came by (writePolicy).
var ErrNotAllowed = i18n.Err("memory.err.not_allowed")

// checkWrite is writePolicy for writer w, as an error: ErrNotAllowed when the channel may not do op at all,
// ErrUntrusted when it may but not standing on trust (an untrusted pin).
func checkWrite(w Who, op, trust string) (Permit, error) {
	if c := channelTable[w.channel()][op]; !c.allowed {
		return Permit{}, fmt.Errorf("%w: %s %s", ErrNotAllowed, w.channel(), op)
	}
	p := writePolicy(w.channel(), op, trust)
	if !p.Allowed {
		return p, ErrUntrusted
	}
	return p, nil
}
