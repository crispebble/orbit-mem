package memory

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 규칙·결정의 대화 확인 대체(명세 · 묻지 않고 알아서 하는 기억 관리 U-1~U-7, 계획 T4·D5).
//
// 사용자 말을 담은 규칙·결정을 정규화해 다른 본문의 사용자 말이 바꾸려 하면(replace.go OutcomeConfirmAsk), 저장은 아무것도 쓰지
// 않고(트랜잭션째 되돌린다) SaveReport.Asks로 확인을 청하며, 그 대화의 확인 대기(confirm_waits: 세션·옛 id·새 본문 해시·물은 때·
// 만료)만 남긴다. 확인은 SaveInput.Confirm으로 오고, 아래 세 조건을 모두 채울 때만 옛 기억을 낡게 하고 사람이 고른 대체로 원장에
// 남긴다(supersede 제안, 상태 approved: 감사 목록에서 되돌린다). 쓴 대기 행은 같은 트랜잭션에서 지운다(한 번만 쓴다).
//
//  1. 실제 세션: SaveInput.HostSession이 비어 있지 않다(호스트가 준 세션 id. MCP 서버의 실행 id는 부르는 쪽이 비운다).
//  2. 열려 있고 만료 전인 대기 행이 그 세션·옛 기억에 있고, 그 새 본문 해시가 이번 새 기억의 것과 같다.
//  3. 확인한 말의 발언 시각(ConfirmWords.SaidAt, 발언 기록의 at: 대화 기록 줄의 시각)이 물은 때보다 늦다. 이어받은 대화에 복사된
//     옛 「맞아」는 원래 시각을 지니므로 여기서 막힌다.
//
// 묻지 않고 바뀌는 것(U-7): 정규화한 본문이 같은 재저장, 사람(Who가 사람)·사람 통로(TrustLimit owner)의 저장. 사용자 말이 아닌
// 새 기억(AI 추정)은 이 길에 오지 않는다(표가 어긋남으로 둔다, U-5). 자동 모드는 이 판정을 바꾸지 않는다.
//
// 어긋남 쌍 풀기(audit.go settleConflictsAfterQuote)도 같은 문을 지난다: 사람이 아닌 쓰는 쪽이 어긋남 쌍의 한쪽에 사용자 말을
// 붙여(같은 제목의 재저장, 사용자 말로 확정·고치기) 다른 쪽인 사용자 말 규칙·결정이 낡게 될 때, 쓰기 트랜잭션 안에서 먼저
// 묻는다(guardSettleTx). 확인이 지나가면 그 자리에서 대체해 원장에 남기고, 쌍 풀기는 이미 낡은 쪽의 표시만 닫는다. 고치기(Update)는
// 묻는 대신 ErrConfirmNeeded를 돌려준다(ConfirmNeededError, 대기는 남긴다).
//
// 대기 행에는 원문을 두지 않는다: 새 본문은 정규화한 글의 SHA-256 해시로만 남는다(V-9의 원칙). 새 본문은 저장할 기억의 글이지
// 사용자 발화가 아니다.

// ErrConfirmNeeded means a change would replace the user's rule or decision with other words of the user and
// must first be confirmed with the user (U-1): nothing was written. ConfirmNeededError carries the asks.
var ErrConfirmNeeded = i18n.Err("confirm.err.needed")

// ErrRulingKind means a writer other than the person tried to change the kind of the user's rule or decision:
// a rule turned into a fact would no longer be asked about (U-1), so the kind of the user's ruling changes only
// by the person. Nothing was written.
var ErrRulingKind = i18n.Err("confirm.err.ruling_kind")

// ConfirmNeededError is ErrConfirmNeeded with the user's rules or decisions to ask about. An Update returns it,
// and so does Store.Save (SaveWith reports the asks in SaveReport.Asks instead). The waits are kept for a known
// session, as a save's are.
type ConfirmNeededError struct {
	Asks []ConfirmAsk
	hash string // 묻는 새 주장의 해시(claimHash): 트랜잭션을 되돌린 뒤 대기 행에 남긴다
}

func (e *ConfirmNeededError) Error() string {
	ids := make([]string, len(e.Asks))
	for i, a := range e.Asks {
		ids[i] = a.ID
	}
	return ErrConfirmNeeded.Error() + ": " + strings.Join(ids, ", ")
}

func (e *ConfirmNeededError) Unwrap() error { return ErrConfirmNeeded }

// confirmer is who makes a change that may replace the user's rule or decision and the confirmation it
// carries: a save's or an update's (SaveInput.confirmer, UpdateInput.confirmer).
type confirmer struct {
	Who         Who
	TrustLimit  string
	HostSession string
	Confirm     *ConfirmWords
}

func (in SaveInput) confirmer() confirmer {
	return confirmer{Who: in.Who, TrustLimit: in.TrustLimit, HostSession: in.HostSession, Confirm: in.Confirm}
}

func (in UpdateInput) confirmer() confirmer {
	return confirmer{Who: in.Who, TrustLimit: in.TrustLimit, HostSession: in.HostSession, Confirm: in.Confirm}
}

// human says whether the person makes the change (the writer, or the person's own channel): it never asks (U-7).
func (c confirmer) human() bool { return c.Who.human() || c.TrustLimit == TrustOwner }

// ConfirmRefusal is why the confirmation a save carried did not let it replace the user's rule or decision.
type ConfirmRefusal string

const (
	// ConfirmNoSession: the save does not know the host's session (HostSession is empty), so no wait is kept
	// and no confirmation passes.
	ConfirmNoSession ConfirmRefusal = "no_session"
	// ConfirmNoWait: no ask is open for that memory in that session (never asked, already used, or closed by a
	// skip).
	ConfirmNoWait ConfirmRefusal = "no_wait"
	// ConfirmExpired: the ask is older than its expiry (ConfirmWaitTTL).
	ConfirmExpired ConfirmRefusal = "expired"
	// ConfirmOtherBody: the ask was about another new body.
	ConfirmOtherBody ConfirmRefusal = "other_body"
	// ConfirmNotSaid: the confirming words are not among the session's recorded utterances (SaidAt 0).
	ConfirmNotSaid ConfirmRefusal = "not_said"
	// ConfirmBeforeAsk: the confirming words were said when or before the ask was made.
	ConfirmBeforeAsk ConfirmRefusal = "before_ask"
)

// ConfirmAsk is a user's rule or decision a save would have replaced with other words of the user: the save
// wrote nothing and asks the caller to confirm with the user (U-1). Refused says why the confirmation the save
// carried did not pass, "" when it carried none.
type ConfirmAsk struct {
	ID      string         `json:"id"`
	Title   string         `json:"title"`
	Body    string         `json:"body,omitempty"`
	Refused ConfirmRefusal `json:"refused,omitempty"`
}

// ConfirmWords is the user's answer to an ask, as the caller found it: SaidAt is the time (Unix ms) of the
// latest recorded utterance of the save's host session that has the confirming words, 0 when none has them.
// The caller matches the words (MatchQuote over that session); the store compares the time with the ask.
type ConfirmWords struct {
	SaidAt int64
}

// ConfirmWait is one open ask (confirm_waits): in Session, whether OldID may be replaced by the memory whose
// claim hashes to NewHash; asked at AskedAt, open until ExpiresAt (Unix ms).
type ConfirmWait struct {
	Session, OldID, NewHash string
	AskedAt, ExpiresAt      int64
}

// claimKey is the claim of a memory compared for U-7: its body normalized (Normalize, spaces collapsed, the
// sentence's punctuation at the ends dropped), or its title when it has no body.
func claimKey(title, body string) string {
	text := body
	if strings.TrimSpace(text) == "" {
		text = title
	}
	return strings.Trim(TitleKey(text), " .。!?")
}

// titleKey is a title normalized as claimKey normalizes a body.
func titleKey(title string) string {
	return strings.Trim(TitleKey(title), " .。!?")
}

// claimHash is the hash an ask keeps of the new memory's claim and title: a confirmation asked about one title
// does not confirm another (an edit that changes only the title asks too, editExempt).
func claimHash(title, body string) string {
	sum := sha256.Sum256([]byte("confirm\x00" + claimKey(title, body) + "\x00" + titleKey(title)))
	return hex.EncodeToString(sum[:])
}

// askExempt says whether the change by c replaces the user's rule or decision old by nw without asking (U-7):
// the same claim, or the person's own writing.
func askExempt(c confirmer, old, nw Memory) bool {
	return c.human() || claimKey(old.Title, old.Body) == claimKey(nw.Title, nw.Body)
}

// editExempt says whether the edit by c of the user's rule or decision old into nw goes without asking: the
// person's own writing, or the same claim under the same title once normalized. Unlike a replacement, a title
// that changes its meaning while the body stays asks: the title is what the recall line shows of the rule.
func editExempt(c confirmer, old, nw Memory) bool {
	return askExempt(c, old, nw) && (c.human() || titleKey(old.Title) == titleKey(nw.Title))
}

// confirmTx checks, in tx at now, the confirmation the change in carries for replacing old by nw by the three
// conditions of this file's head. On a pass it deletes the wait (it is used once) and gives "".
func confirmTx(tx *sql.Tx, in confirmer, oldID string, nw Memory, now int64) (ConfirmRefusal, error) {
	if in.HostSession == "" {
		return ConfirmNoSession, nil
	}
	var w ConfirmWait
	err := tx.QueryRow(`SELECT new_hash, asked_at, expires_at FROM confirm_waits WHERE session=? AND old_id=?`, in.HostSession, oldID).
		Scan(&w.NewHash, &w.AskedAt, &w.ExpiresAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ConfirmNoWait, nil
	case err != nil:
		return "", err
	case w.ExpiresAt <= now:
		return ConfirmExpired, nil
	case w.NewHash != claimHash(nw.Title, nw.Body):
		return ConfirmOtherBody, nil
	case in.Confirm.SaidAt == 0:
		return ConfirmNotSaid, nil
	case in.Confirm.SaidAt <= w.AskedAt:
		return ConfirmBeforeAsk, nil
	}
	_, err = tx.Exec(`DELETE FROM confirm_waits WHERE session=? AND old_id=?`, in.HostSession, oldID)
	return "", err
}

// keepAsks keeps an open wait for each ask of a save from session for the claim hash: a new one asked now, or,
// when the same claim is already asked and still open, that one as it is (so words the user said after the
// first ask still confirm it). An ask about another claim or past its expiry is asked anew. A session not
// known keeps nothing.
func (s *Store) keepAsks(session, hash string, asks []ConfirmAsk) error {
	if session == "" || len(asks) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.nowMs()
	for _, a := range asks {
		if _, err := tx.Exec(`INSERT INTO confirm_waits(session, old_id, new_hash, asked_at, expires_at) VALUES(?,?,?,?,?)
			ON CONFLICT(session, old_id) DO UPDATE SET new_hash=excluded.new_hash, asked_at=excluded.asked_at, expires_at=excluded.expires_at
			WHERE confirm_waits.new_hash <> excluded.new_hash OR confirm_waits.expires_at <= excluded.asked_at`,
			session, a.ID, hash, now, now+ConfirmWaitTTL.Milliseconds()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ConfirmWaitOf is the open or expired wait of session for memory oldID, false when there is none. It writes
// nothing.
func (s *Store) ConfirmWaitOf(session, oldID string) (ConfirmWait, bool, error) {
	w := ConfirmWait{Session: session, OldID: oldID}
	err := s.db.QueryRow(`SELECT new_hash, asked_at, expires_at FROM confirm_waits WHERE session=? AND old_id=?`, session, oldID).
		Scan(&w.NewHash, &w.AskedAt, &w.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ConfirmWait{}, false, nil
	}
	return w, err == nil, err
}

// DropConfirmWaits closes the waits of session that ask about the claim of in (its title and body): the user
// said no (resolve skip, U-4), so a later 「응」 must not confirm them. It changes no memory and says how many
// waits it closed.
func (s *Store) DropConfirmWaits(session string, in SaveInput) (int, error) {
	if session == "" {
		return 0, nil
	}
	res, err := s.db.Exec(`DELETE FROM confirm_waits WHERE session=? AND new_hash=?`, session, claimHash(strings.TrimSpace(in.Title), in.Body))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// recordConfirmedReplaceTx keeps the replacement of before by nw that the user confirmed in the conversation as
// a supersede proposal decided as approved (the user chose it, carried by the AI) with its ledger line, in tx
// with the change. The line names the new memory (Payload.NewID) like an automatic replacement's, so undoing it
// (ledger.go) puts the old memory back and the new one to candidate.
func (s *Store) recordConfirmedReplaceTx(tx *sql.Tx, before, nw Memory, in confirmer) error {
	p, err := s.insertProposalTx(tx, ProposalInput{Kind: ProposalSupersede, Title: "사용자 확인 대체: " + before.Title + " → " + nw.Title,
		Body: "사용자가 대화에서 확인함(세션 " + in.HostSession + ")", MemoryIDs: []string{before.ID, nw.ID},
		Payload: Payload{Actor: in.Who.actor(), NewID: nw.ID}}, StatusApproved)
	if err != nil {
		return err
	}
	_, err = s.recordLedgerTx(tx, p, LedgerBefore{Memories: []Memory{before}}, DecideResult{})
	return err
}

// UserWordRulings says which of ids are rules or decisions that carry the user's words (a quote source): a
// conflict between two of them asks the user once a session whatever the auto mode (U-6). Ids that are not, or
// do not exist, are left out. One query.
func (s *Store) UserWordRulings(ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	b, _ := json.Marshal(uniq(ids))
	rows, err := s.db.Query(`SELECT m.id FROM memories m WHERE m.id IN (SELECT value FROM json_each(?)) AND m.kind IN (?,?)
		AND EXISTS (SELECT 1 FROM sources c WHERE c.memory_id=m.id AND c.kind=?)`, string(b), KindRule, KindDecision, SourceQuote)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// isUserRulingTx says whether memory id is a rule or decision that carries the user's words (a quote source),
// read in q: what only a confirmed conversation or the person changes (U-1).
func isUserRulingTx(q querier, id string) (bool, error) {
	var n int
	err := q.QueryRow(`SELECT count(*) FROM memories m WHERE m.id=? AND m.kind IN (?,?)
		AND EXISTS (SELECT 1 FROM sources c WHERE c.memory_id=m.id AND c.kind=?)`, id, KindRule, KindDecision, SourceQuote).Scan(&n)
	return n > 0, err
}

// settleTargetsTx are the user's rules and decisions that settleConflictsAfterQuote would put out of date once
// the user's words come to m (its selection, read in q): the live old side, in m's place, of a conflict pair
// whose newer side is m (open, or closed as the old value kept: a changed mind), and the confirmed newer side,
// in m's place, of an open pair whose old side is m. m must be live (a memory put out of date or rejected
// replaces nothing).
func settleTargetsTx(q querier, m Memory) ([]Memory, error) {
	if m.State != StateCandidate && m.State != StateConfirmed {
		return nil, nil
	}
	rows, err := q.Query(`SELECT memory_id, other_id, resolved_at FROM audit_flags WHERE kind=? AND
		((resolved_at=0 AND (memory_id=? OR other_id=?)) OR (resolved_at>0 AND resolution IN (?,?) AND memory_id=?))`,
		FlagConflict, m.ID, m.ID, resolutionKeepOld, resolutionDismissed, m.ID)
	if err != nil {
		return nil, err
	}
	type side struct {
		id    string
		older bool // m이 새 쪽이라 이 기억이 옛 쪽이다
	}
	var sides []side
	for rows.Next() {
		var newID, oldID string
		var resolvedAt int64
		if err := rows.Scan(&newID, &oldID, &resolvedAt); err != nil {
			rows.Close()
			return nil, err
		}
		switch {
		case newID == m.ID:
			sides = append(sides, side{oldID, true})
		case resolvedAt == 0: // 닫힌 쌍은 m이 새 쪽일 때만 다시 다룬다(쌍 풀기와 같다)
			sides = append(sides, side{newID, false})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Memory
	for _, sd := range sides {
		o, err := getTx(q, sd.id)
		if errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return nil, err
		}
		live := o.State == StateConfirmed || (sd.older && o.State == StateCandidate)
		if !live || !sameSlot(m, o) || (o.Kind != KindRule && o.Kind != KindDecision) ||
			slices.ContainsFunc(out, func(x Memory) bool { return x.ID == o.ID }) {
			continue
		}
		if ruling, err := isUserRulingTx(q, o.ID); err != nil {
			return nil, err
		} else if ruling {
			out = append(out, o)
		}
	}
	return out, nil
}

// guardSettleTx keeps the conflict-pair settling of m from replacing the user's rule or decision without the
// user's confirmation (U-1), in tx before the change by c commits. For each target of settleTargetsTx that rep
// has not already replaced or asked about: a person's change or the same claim is left to the settling, as
// before; a confirmation that passes replaces it here, kept in the ledger, and adds its id to rep.Superseded;
// anything else is an ask added to rep, and the caller then writes nothing. It says whether it replaced one.
func (s *Store) guardSettleTx(tx *sql.Tx, c confirmer, m Memory, now int64, rep *SaveReport) (bool, error) {
	targets, err := settleTargetsTx(tx, m)
	if err != nil {
		return false, err
	}
	replaced := false
	for _, old := range targets {
		if slices.Contains(rep.Superseded, old.ID) || slices.ContainsFunc(rep.Asks, func(a ConfirmAsk) bool { return a.ID == old.ID }) {
			continue
		}
		out, confirmed, err := settleAskTx(tx, c, old, m, now, rep)
		if err != nil {
			return replaced, err
		}
		if out != OutcomeSupersede || !confirmed {
			continue // 물었거나(부르는 쪽이 아무것도 쓰지 않는다), 묻지 않고 바뀌는 쌍이라 쌍 풀기에 맡긴다
		}
		reason := "사용자가 대화에서 확인한 말로 대체: " + m.Title
		before := old
		old.State, old.SupersededBy, old.StaleReason = StateStale, m.ID, reason
		old.Version++
		old.UpdatedAt = now
		if err := writeTx(tx, old, "supersede", reason, now); err != nil {
			return replaced, err
		}
		if err := s.recordConfirmedReplaceTx(tx, before, m, c); err != nil {
			return replaced, err
		}
		// 그 쌍은 사용자가 고른 것으로 닫는다(쌍 풀기와 같은 사유): 뒤의 다른 자리 닫기가 「확정」 사유로 닫지 않게 여기서 닫는다.
		if _, err := tx.Exec(`UPDATE audit_flags SET resolved_at=?, resolution='user_words', resolved_by=? WHERE kind=?
			AND ((memory_id=? AND other_id=?) OR (memory_id=? AND other_id=?)) AND (resolved_at=0 OR resolution IN (?,?))`,
			now, ActorUser, FlagConflict, m.ID, old.ID, old.ID, m.ID, resolutionKeepOld, resolutionDismissed); err != nil {
			return replaced, err
		}
		rep.Superseded = append(rep.Superseded, old.ID)
		replaced = true
	}
	return replaced, nil
}

// ConfirmTargets are the ids of the user's rules or decisions that the user's words on memory id would replace
// by settling its conflict pairs (settleTargetsTx), for a caller that matches a confirmation against the asks
// about them. It writes nothing.
func (s *Store) ConfirmTargets(id string) ([]string, error) {
	m, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	targets, err := settleTargetsTx(s.db, m)
	ids := make([]string, len(targets))
	for i, t := range targets {
		ids[i] = t.ID
	}
	return ids, err
}
