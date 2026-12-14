package memory

// 주제별 현재값과 저장 때 대체(설계 · orbit-mem 2판 4.2·4.3), 도구 트리거(6절), 세션 표시(정정·새 기억·도구 회상을
// 한 세션에 한 번만 알리는 기록). 대체는 상태를 새로 만들지 않고 1판의 stale + superseded_by를 쓴다.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// supersedeTx replaces, for the memory m just saved, the current value of its scope and
// topic (when topic is true and m has one and is not volatile) and the memories in
// in.Supersedes and in.Replaces, by the replacement table (replace.go) and the trust levels
// (mayOverride): of the two the more careful answer wins. It returns what it replaced and what it
// left as a conflict. An automatic replacement (OutcomeAutoSupersede) also writes, in tx, an auto
// proposal and its ledger line (recordAutoReplaceTx), so the audit list undoes it. A conflict with
// in.Replaces refuses the whole save (ErrUntrusted for the trust levels, else ErrProtected).
func (s *Store) supersedeTx(tx *sql.Tx, m Memory, in SaveInput, topic bool, now int64) (SaveReport, error) {
	var rep SaveReport
	targets := slices.Clone(in.Supersedes)
	if in.Replaces != "" {
		targets = append(targets, in.Replaces)
	}
	if topic && m.Topic != "" && m.Retention != RetentionVolatile {
		rows, err := tx.Query(`SELECT id FROM memories WHERE scope=? AND topic=? AND state IN ('candidate','confirmed') AND id<>?`, m.Scope, m.Topic, m.ID)
		if err != nil {
			return rep, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return rep, err
			}
			targets = append(targets, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return rep, err
		}
	}
	// 새 근거는 이번 저장의 출처로만 정한다: m이 예전에 받은 사용자 말 출처로 정하면 AI의 재저장이 사용자 말로 읽힌다.
	ground := newGroundOf(in.Source)
	// 고른 옛 버전(Replaces)은 SupersedeAs처럼 막는다: 사람이 아닌 쓰는 쪽이 사용자 말 기억을 고르면 save가 guardTx로 사용자 말
	// (userQuote)을 이미 요구했다. 그래서 사람이 고른 것과 사용자 말을 함께 준 것은 그 말이 근거다(지금 동작).
	explicitGround := ground
	if in.Who.human() || in.Who.quote() != "" {
		explicitGround = GroundQuote
	}
	auto := s.autoMode(in)
	// 믿음 등급 축은 mayOverride가 따로 본다: 출처가 믿을 수 없는 것뿐인 새 버전은 owner·agent 기억을 대체하지 못한다(D7).
	newTrust, err := memoryTrustTx(tx, m.ID)
	if err != nil {
		return rep, err
	}
	for _, id := range uniq(targets) {
		if id == m.ID {
			continue
		}
		old, err := getTx(tx, id)
		if err != nil {
			return rep, err
		}
		if old.State != StateCandidate && old.State != StateConfirmed {
			continue // 이미 낡았거나 거절된 판
		}
		oldGround, err := oldGroundOf(tx, old)
		if err != nil {
			return rep, err
		}
		reverted, err := revertedOldTx(tx, id)
		if err != nil {
			return rep, err
		}
		nw, words := ground, ""
		if id == in.Replaces {
			nw, words = explicitGround, in.Who.quote()
		}
		out := decideReplace(replaceKind(m.Kind, old.Kind), nw, oldGround, sameSlot(m, old), auto, reverted)
		confirmed := false
		if out == OutcomeConfirmAsk {
			if out, confirmed, err = settleAskTx(tx, in.confirmer(), old, m, now, &rep); err != nil {
				return rep, err
			}
			if out == OutcomeConfirmAsk {
				continue // 묻는 저장은 아무것도 쓰지 않는다: 부르는 쪽(save)이 트랜잭션째 되돌린다
			}
		}
		trustBlocked := false
		// 사용자 말 출처의 새 버전은 owner라 늘 지난다. 사람이 고른 Replaces도 여기서는 사용자 말이 아니다(지금처럼 막는다).
		if out != OutcomeConflict && !mayOverride(newTrust, old.Trust, words) {
			out, trustBlocked = OutcomeConflict, true // 표와 믿음 등급이 어긋나면 더 보수적인 쪽(어긋남)이다
		}
		untrusted := trustBlocked || (nw == GroundUntrusted && oldGround != OldQuote && oldGround != OldQuoteUserScope)
		if id == in.Replaces && out == OutcomeConflict {
			out = OutcomeRefuse
		}
		switch out {
		case OutcomeRefuse:
			if untrusted {
				return rep, fmt.Errorf("%w: %s", ErrUntrusted, m.ID)
			}
			return rep, fmt.Errorf("%w: %s", ErrProtected, id)
		case OutcomeConflict:
			rep.Conflicts = append(rep.Conflicts, id) // 대체하지 않고 어긋남으로 둔다(사용자 말·믿을 수 없는 출처·되돌린 옛 기억)
			if untrusted {
				rep.untrusted = append(rep.untrusted, id)
			}
			continue
		}
		reason := "같은 주제의 새 판: " + m.Title
		switch {
		case confirmed:
			reason = "사용자가 대화에서 확인한 말로 대체: " + m.Title // U-2
		case nw == GroundQuote && in.Source.Kind == SourceQuote:
			reason = "사용자 말로 대체: " + m.Title // D1: 새 말 자체가 근거다
		case out == OutcomeAutoSupersede:
			reason = "검증된 사실로 자동 대체(자동 모드): " + m.Title
		}
		before := old
		old.State, old.SupersededBy, old.StaleReason = StateStale, m.ID, reason
		old.Version++
		old.UpdatedAt = now
		if err := writeTx(tx, old, "supersede", reason, now); err != nil {
			return rep, err
		}
		if out == OutcomeAutoSupersede {
			if err := s.recordAutoReplaceTx(tx, before, m, in, nw); err != nil {
				return rep, err
			}
		}
		if confirmed {
			if err := s.recordConfirmedReplaceTx(tx, before, m, in.confirmer()); err != nil {
				return rep, err
			}
		}
		rep.Superseded = append(rep.Superseded, id)
	}
	return rep, nil
}

// settleAskTx settles OutcomeConfirmAsk for the user's rule or decision old met by the user's words nw (U-1~U-7,
// confirm.go): the same claim or a person's writing replaces it at once (OutcomeSupersede); a confirmation that
// passes the three conditions replaces it too, confirmed true (the caller keeps it in the ledger); anything
// else is an ask added to rep (with why the confirmation did not pass) and stays OutcomeConfirmAsk.
func settleAskTx(tx *sql.Tx, in confirmer, old, nw Memory, now int64, rep *SaveReport) (Outcome, bool, error) {
	if askExempt(in, old, nw) {
		return OutcomeSupersede, false, nil
	}
	return askOrConfirmTx(tx, in, old, nw, now, rep)
}

// askOrConfirmTx is settleAskTx past the exemptions: a confirmation that passes gives (OutcomeSupersede, true);
// anything else adds the ask to rep and gives OutcomeConfirmAsk. The ask is about nw's claim (claimHash).
func askOrConfirmTx(tx *sql.Tx, in confirmer, old, nw Memory, now int64, rep *SaveReport) (Outcome, bool, error) {
	return askOrConfirmChangeTx(tx, in, ConfirmAsk{ID: old.ID, Title: old.Title, Body: old.Body, hash: claimHash(nw.Title, nw.Body)}, now, rep)
}

// askOrConfirmChangeTx is askOrConfirmTx for the change a carries (its hash, and what it changes for the ask's
// text): a confirmation that passes for that hash gives (OutcomeSupersede, true); anything else adds a to rep,
// with why the confirmation did not pass, and gives OutcomeConfirmAsk.
func askOrConfirmChangeTx(tx *sql.Tx, in confirmer, a ConfirmAsk, now int64, rep *SaveReport) (Outcome, bool, error) {
	if in.Confirm != nil {
		explicit := in.Confirm.Explicit != "" && in.HostSession != ""
		if explicit && in.Confirm.allows(a.ID) {
			// 명시 지시: 묻지 않는다(explicit.go). 열려 있던 대기는 그대로 둔다: 이 변경이 끝내 일어나지 않아도(믿음 등급이 막는 경우)
			// 대기를 잃지 않고, 일어난 변경은 같은 말로 다시 지나가도 같은 변경이라 묻지 않는다.
			return OutcomeSupersede, true, nil
		}
		why, err := confirmTx(tx, in, a.ID, a.hash, now)
		if err != nil {
			return OutcomeConfirmAsk, false, err
		}
		if why == "" {
			return OutcomeSupersede, true, nil
		}
		a.Refused = why
		switch { // 지시가 지나가지 못한 까닭도 함께 알린다: 대기 쪽 까닭과 둘 다 해당할 수 있다
		case explicit: // 지시는 다른 기억을 가리킨다
			a.NotExplicit = ConfirmOtherTarget
		case in.Confirm.NotLatest:
			a.NotExplicit = ConfirmNotLatest
		}
	}
	rep.Asks = append(rep.Asks, a)
	return OutcomeConfirmAsk, false, nil
}

// recordAutoReplaceTx keeps the automatic replacement of before (as it was) by nw as an auto proposal and its
// ledger line, in tx with the change itself (C-3). The line's before and version check hold the old memory only;
// the new one is named in the proposal (MemoryIDs[1] and Payload.NewID): it changes again at once (confirmed by
// its evidence, saved again), and in the version check that would stop the undo (ErrMemoryChanged). Undoing the
// line (ledger.go revert) puts the old memory back and the new one to candidate, whatever its version.
func (s *Store) recordAutoReplaceTx(tx *sql.Tx, before, nw Memory, in SaveInput, ground NewGround) error {
	// 자동 모드를 켠 상태의 대체만 여기에 온다. 서버가 다시 확인했는지는 대체의 까닭이 아니라 알림으로만 적는다.
	why := "근거가 적힌 검증 사실(자동 모드, 서버가 다시 확인하지 못함)"
	if ground == GroundRechecked {
		why = "근거가 적힌 검증 사실(자동 모드, 서버가 근거 파일을 다시 읽어 발췌를 확인함)"
	}
	body := why + "\n근거: " + ClipRunes(in.Source.Ref, 200)
	p, err := s.insertProposalTx(tx, ProposalInput{Kind: ProposalSupersede, Title: "자동 대체: " + before.Title + " → " + nw.Title, Body: body,
		MemoryIDs: []string{before.ID, nw.ID}, Payload: Payload{Actor: in.Who.actor(), NewID: nw.ID}}, StatusAuto)
	if err != nil {
		return err
	}
	_, err = s.recordLedgerTx(tx, p, LedgerBefore{Memories: []Memory{before}}, DecideResult{})
	return err
}

// maxTools is how many tool triggers a memory keeps.
const maxTools = 10

// toolRE is a tool name (Bash, mcp__atlas__write_page) or a prefix of one ending in *.
var toolRE = regexp.MustCompile(`^[A-Za-z0-9_.:\-]{1,120}\*?$`)

// cleanTools trims and de-duplicates tool triggers and refuses a malformed one. A trigger is a tool name, a
// prefix ending in *, or a tool name with an input condition, Name(words) (toolcond.go), kept with the spaces of
// its condition collapsed.
func cleanTools(tools []string) ([]string, error) {
	var out []string
	for _, t := range tools {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if c, isCond, err := cleanCondTrigger(t); isCond {
			if err != nil {
				return nil, err
			}
			t = c
		} else if !toolRE.MatchString(t) || t == "*" {
			return nil, i18n.Errorf("memory.err.tool_name", ErrInvalid, t)
		}
		if slices.Contains(out, t) {
			continue
		}
		out = append(out, t)
	}
	if len(out) > maxTools {
		return nil, i18n.Errorf("memory.err.tool_count", ErrInvalid, maxTools)
	}
	return out, nil
}

func toolsJSON(tools []string) string {
	b, _ := json.Marshal(nonNil(tools))
	return string(b)
}

// Triggered lists the live (candidate or confirmed) memories that have tool triggers.
// The PreToolUse hook runs before every tool call, so it reads only these.
func (s *Store) Triggered() ([]Memory, error) {
	const live = `tools NOT IN ('','[]') AND state IN ('candidate','confirmed')`
	rows, err := s.db.Query(`SELECT ` + memoryCols + ` FROM memories WHERE ` + live + ` ORDER BY updated_at DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, fillTrust(s.db, out, `memory_id IN (SELECT id FROM memories WHERE `+live+`)`)
}

// Session marks: what a session was told once, so the hooks do not say it again.
const (
	MarkShown      = "shown"      // 요청 회상으로 넣음
	MarkCorrection = "correction" // 정정 줄이나 무효 줄로 알림(옛 버전 id)
	MarkNew        = "new"        // 새 기억 줄로 알림
	MarkTool       = "tool"       // 도구 호출 직전에 넣음
	MarkBundle     = "bundle"     // 세션 묶음에 넣었다가 다시 만들 때 뺌(ReplaceSessionBundle)
)

// MarkSession records that the session was given ids as kind.
func (s *Store) MarkSession(host, session, kind string, ids ...string) error {
	if session == "" {
		return nil
	}
	for _, id := range ids {
		if _, err := s.db.Exec(`INSERT OR IGNORE INTO session_marks(host,session,memory_id,kind,at) VALUES(?,?,?,?,?)`, host, session, id, kind, s.nowMs()); err != nil {
			return err
		}
	}
	return nil
}

// SessionMarks are the ids the session was given as kind.
func (s *Store) SessionMarks(host, session, kind string) map[string]bool {
	out := map[string]bool{}
	if session == "" {
		return out
	}
	rows, err := s.db.Query(`SELECT memory_id FROM session_marks WHERE host=? AND session=? AND kind=?`, host, session, kind)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			out[id] = true
		}
	}
	return out
}

// ResetSession forgets the session-start bundle, the marks and the delegations of a session: after a
// compaction or /clear the session starts over with a bundle made anew.
func (s *Store) ResetSession(host, session string) error {
	if session == "" {
		return nil
	}
	if err := s.DropDelegations(host, session); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM session_bundles WHERE host=? AND session=?`, host, session); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM session_marks WHERE host=? AND session=?`, host, session)
	return err
}

// SessionBundleAt is when the session's bundle was made (Unix ms), or 0 without one.
func (s *Store) SessionBundleAt(host, session string) int64 {
	var at int64
	_ = s.db.QueryRow(`SELECT at FROM session_bundles WHERE host=? AND session=?`, host, session).Scan(&at)
	return at
}

// ConfirmedSince maps the memories that became confirmed after at (Unix ms) to when. A
// memory already confirmed by then is not one, however often it was saved again or edited.
func (s *Store) ConfirmedSince(at int64) (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT memory_id, MIN(at) FROM memory_versions v WHERE at>? AND json_extract(snapshot,'$.state')=?
		AND NOT EXISTS (SELECT 1 FROM memory_versions p WHERE p.memory_id=v.memory_id AND p.at<=? AND json_extract(p.snapshot,'$.state')=?)
		GROUP BY memory_id`, at, StateConfirmed, at, StateConfirmed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var when int64
		if err := rows.Scan(&id, &when); err != nil {
			return nil, err
		}
		out[id] = when
	}
	return out, rows.Err()
}
