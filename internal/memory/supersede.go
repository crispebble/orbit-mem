package memory

// 주제별 현재값과 저장 때 대체(설계 · orbit-mem 2판 4.2·4.3), 도구 트리거(6절), 세션 표시(정정·새 기억·도구 회상을
// 한 세션에 한 번만 알리는 기록). 대체는 상태를 새로 만들지 않고 1판의 stale + superseded_by를 쓴다.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// supersedeTx replaces, for the memory m just saved, the current value of its scope and
// topic (when topic is true and m has one and is not volatile) and the memories in
// in.Supersedes and in.Replaces, by the replacement table (replaceTable) and the trust levels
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
	// 쓰는 쪽이 직접 고른 옛 버전(Replaces)은 그 고름이 근거다: 사용자 말 기억도 사용자 말 없이 대체한다(명세 · orbit-mem 2판 6절,
	// 사용자 말 보호를 걷어냄). 믿음 등급은 아래 mayOverride가 그대로 본다.
	explicitGround := GroundQuote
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
		trustBlocked := false
		// 사용자 말 출처의 새 버전은 owner라 늘 지난다. 직접 고른 Replaces도 믿음 등급에서는 사용자 말이 아니다(지금처럼 막는다).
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
		rep.Superseded = append(rep.Superseded, id)
	}
	return rep, nil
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

// 대체 정책(명세 · orbit-mem 기억 정확성과 회상 품질 개선 4.3 C절). 저장한 새 기억이 같은 범위·주제의 현재값이나 지목한 옛
// 기억(supersedes·Replaces)을 만나면, 대체할지·자동 대체할지·어긋남으로 둘지를 「종류 × 새 근거 × 옛 근거」 표 하나로 정한다.
// 조건문으로 흩어 두지 않는 까닭: 이번에 사실만 다르게 다루고, 종류나 출처가 앞으로 늘 수 있다(명세 6.2).
//
// 지키는 것:
//   - 규칙·결정은 사용자 말이 아닌 것으로 대체하지 않는다(C-4). 자동 모드를 켜도 같다. 쓰는 쪽이 Replaces로 직접 고른 옛
//     기억은 그 고름이 근거라 사용자 말처럼 대체한다(supersedeTx).
//   - 사실은 근거가 적힌 검증 출처(서버가 다시 확인한 것 포함)일 때 자동 모드를 켠 경우에만 같은 범위·주제의 사용자 말 사실을
//     대체한다(C-1·C-8). 꺼져 있으면 어긋남으로 둔다. 대화로 배운 사실은 대체하지 않는다(C-7). 사람의 방식·사정(user 범위)
//     사실은 대상이 아니다(C-1).
//   - 자동 대체는 원장에 자동 변경으로 남아 감사 목록에서 되돌린다(C-3, recordAutoReplaceTx).
//   - 자동 대체는 같은 범위·주제의 옛 사실만이다(C-1). supersedes로 다른 자리를 지목해도 어긋남이다.
//   - 사람이 자동 대체를 되돌린 옛 기억은 어떤 새 기억으로든 사용자 말이 아니면 다시 대체하지 않는다(C-3).
//   - 표에 없는 조합은 어긋남이다.

// Outcome is what a save does to one old memory it meets.
type Outcome int

const (
	// OutcomeSupersede puts the old memory out of date by the new one, as a save always did (no ledger line).
	OutcomeSupersede Outcome = iota
	// OutcomeAutoSupersede does the same as an automatic change: a proposal kept as auto and a ledger line, so
	// the audit list shows it and undoes it (C-3).
	OutcomeAutoSupersede
	// OutcomeConflict leaves the old memory as it is and marks the pair as going against each other.
	OutcomeConflict
	// OutcomeRefuse refuses the whole save: a conflict with the memory the save named in Replaces (supersedeTx
	// turns OutcomeConflict into it there, as the save path always refused).
	OutcomeRefuse
)

func (o Outcome) String() string {
	switch o {
	case OutcomeSupersede:
		return "supersede"
	case OutcomeAutoSupersede:
		return "auto_supersede"
	case OutcomeConflict:
		return "conflict"
	case OutcomeRefuse:
		return "refuse"
	}
	return "unknown"
}

// NewGround is what the save at hand stands on: only this save's own source (newGroundOf), never a source the
// memory got earlier — so an AI saving again a memory that once carried the user's words is not the user.
type NewGround int

const (
	GroundQuote     NewGround = iota // 사용자 말(대조를 통과했거나 대조할 기록이 없는 말, 사람의 통로, 사용자 말을 함께 준 Replaces)
	GroundRechecked                  // 검증 출처, 서버가 파일을 직접 읽어 발췌를 확인함(Source.Rechecked). 즉시 확정을 가를 뿐 대체는 GroundStated와 같다
	GroundStated                     // 검증 출처, 근거(ref·발췌)는 적혔으나 서버가 다시 확인하지 못함(명령 출력·외부 문서)
	GroundTalk                       // 그 밖의 믿을 수 있는 출처(대화·파일·명령·근거 없는 검증)
	GroundUntrusted                  // 믿을 수 없는 출처(untrusted·system)
)

// OldGround is what the old memory stands on.
type OldGround int

const (
	OldQuote          OldGround = iota // 사용자 말 출처가 있다(user 범위가 아님)
	OldQuoteUserScope                  // 사용자 말 출처가 있고 user 범위(사람의 방식·사정)다
	OldOther                           // 사용자 말이 아니고 믿을 수 있다
	// OldUntrusted is an old memory whose sources are all untrusted or system. It keeps the trust rule that
	// such memories replace one another (D7): with OldOther alone the row 「믿을 수 없음 → 그 밖」 would make
	// two untrusted memories a conflict.
	OldUntrusted
)

// kindMixed is the kind decideReplace gets for a pair of two different kinds where the old one is not a rule or
// a decision (replaceKind): only the rows for every kind match it, so a fact never replaces the user's lesson.
const kindMixed = ""

// replaceRow is one row of the table: the kinds it covers (nil is every kind), the grounds of the new and the
// old memory, whether it holds only for an old memory of the new one's own place (SameSlot: the same scope and
// the same, non-empty topic), and the outcome with the auto mode off and on.
type replaceRow struct {
	Kinds    []string
	New      []NewGround
	Old      []OldGround
	SameSlot bool
	Off, On  Outcome
}

var (
	anyOld    = []OldGround{OldQuote, OldQuoteUserScope, OldOther, OldUntrusted}
	notQuote  = []NewGround{GroundRechecked, GroundStated, GroundTalk, GroundUntrusted}
	trustedNw = []NewGround{GroundRechecked, GroundStated, GroundTalk}
)

// replaceTable is read top to bottom; the first row that matches decides.
var replaceTable = []replaceRow{
	// 사용자 말은 무엇이든 대체한다(D1). 사용자 말 규칙·결정을 다른 사용자 말로 바꿀 때 대화에서 묻던 줄은 걷어냈다(명세 ·
	// orbit-mem 2판 6절): 이력과 되돌리기가 대신한다.
	{nil, []NewGround{GroundQuote}, anyOld, false, OutcomeSupersede, OutcomeSupersede},
	{nil, notQuote, []OldGround{OldQuoteUserScope}, false, OutcomeConflict, OutcomeConflict},
	{[]string{KindRule, KindDecision}, notQuote, []OldGround{OldQuote}, false, OutcomeConflict, OutcomeConflict},
	// 자동 대체는 같은 범위·주제의 사실만이다(C-1): supersedes로 다른 자리를 지목하면 아래 줄(어긋남)로 떨어진다.
	// 서버가 다시 확인한 사실도 근거만 적힌 사실과 같다: 자동 모드가 꺼져 있으면 사용자 말 사실을 대체하지 않고 어긋남으로 두어
	// 사용자가 고르게 하고(C-1), 켜면 자동 대체한다(C-8). 다시 확인했는지는 대체를 가르지 않고 즉시 확정만 가른다(E-4).
	{[]string{KindFact}, []NewGround{GroundRechecked, GroundStated}, []OldGround{OldQuote}, true, OutcomeConflict, OutcomeAutoSupersede},
	{[]string{KindFact}, []NewGround{GroundTalk, GroundUntrusted}, []OldGround{OldQuote}, false, OutcomeConflict, OutcomeConflict},
	{nil, notQuote, []OldGround{OldQuote}, false, OutcomeConflict, OutcomeConflict},
	{nil, []NewGround{GroundUntrusted}, []OldGround{OldUntrusted}, false, OutcomeSupersede, OutcomeSupersede},
	{nil, []NewGround{GroundUntrusted}, []OldGround{OldOther}, false, OutcomeConflict, OutcomeConflict},
	{nil, trustedNw, []OldGround{OldOther, OldUntrusted}, false, OutcomeSupersede, OutcomeSupersede},
}

// replaceRowOf is the index of the first row of replaceTable that matches, or -1. sameSlot says the old memory
// has the new one's scope and its same, non-empty topic.
func replaceRowOf(kind string, nw NewGround, old OldGround, sameSlot bool) int {
	for i, r := range replaceTable {
		if (r.Kinds == nil || slices.Contains(r.Kinds, kind)) && slices.Contains(r.New, nw) && slices.Contains(r.Old, old) && (!r.SameSlot || sameSlot) {
			return i
		}
	}
	return -1
}

// decideReplace is the outcome of the table for a pair. sameSlot says the old memory has the new one's scope and
// same, non-empty topic. revertedOld is true when the person undid an automatic replacement of the old memory
// before, by any new memory (supersede_reverts): it is a conflict unless the new ground is the user's words —
// saving the same ground again under another title must not replace it again. A pair the table does not cover
// is a conflict. The trust levels are also checked by mayOverride in supersedeTx, and the more careful answer
// wins there.
func decideReplace(kind string, nw NewGround, old OldGround, sameSlot, autoMode, revertedOld bool) Outcome {
	if revertedOld && nw != GroundQuote {
		return OutcomeConflict
	}
	i := replaceRowOf(kind, nw, old, sameSlot)
	if i < 0 {
		return OutcomeConflict
	}
	if autoMode {
		return replaceTable[i].On
	}
	return replaceTable[i].Off
}

// replaceKind is the kind the table sees for a new memory of newKind meeting an old one of oldKind: the old kind
// when it is a rule or a decision (what C-4 keeps), the kind of both when they are the same, else kindMixed.
func replaceKind(newKind, oldKind string) string {
	switch {
	case oldKind == KindRule || oldKind == KindDecision:
		return oldKind
	case newKind == oldKind:
		return newKind
	}
	return kindMixed
}

// newGroundOf is the ground of a save's source. A quote is the user's words whether or not it could be checked
// against the recorded utterances: a quote not found there was already lowered to a session source before the
// save (mcpserver checkQuote), and one left unchecked comes from a host that records no utterances, which keeps
// the behavior of before (명세 S-4 「지금 동작을 유지」) — taking it as not the user would stop every user
// replacement on such a host. A verification source counts as a ground only with what was run (Ref) and its
// result (Excerpt), like the confirmation evidence ③.
func newGroundOf(src Source) NewGround {
	switch {
	case src.Kind == SourceQuote:
		return GroundQuote
	case Untrusted(SourceTrust(src)):
		return GroundUntrusted
	case src.Kind == SourceVerification && strings.TrimSpace(src.Ref) != "" && strings.TrimSpace(src.Excerpt) != "":
		if src.Rechecked {
			return GroundRechecked
		}
		return GroundStated
	}
	return GroundTalk
}

// oldGroundOf is the ground of old memory old (its trust filled, as getTx does).
func oldGroundOf(q querier, old Memory) (OldGround, error) {
	p, err := protectedTx(q, old.ID)
	switch {
	case err != nil:
		return OldOther, err
	case p && old.Scope == ScopeGlobal:
		return OldQuoteUserScope, nil
	case p:
		return OldQuote, nil
	case Untrusted(old.Trust):
		return OldUntrusted, nil
	}
	return OldOther, nil
}

// revertedOldTx says whether the person chose memory old over a newer one before, so that only the user's words
// replace it: the person undid an automatic replacement of it, by whatever new memory (undoing that undo,
// ledger.go, takes the pair out again), or closed a conflict mark against it as dismissed (ResolveFlag) or with
// their words on the old side (settleConflictsAfterQuote: keep_old in the same place, user_words elsewhere): the
// user kept it.
func revertedOldTx(q querier, old string) (bool, error) {
	var n int
	err := q.QueryRow(`SELECT (SELECT COUNT(*) FROM supersede_reverts WHERE old_id=?)
		+ (SELECT COUNT(*) FROM audit_flags WHERE kind=? AND other_id=? AND resolved_at>0 AND resolution IN ('dismissed','user_words',?))`,
		old, FlagConflict, old, resolutionKeepOld).Scan(&n)
	return n > 0, err
}

// sameSlot says whether old is in the place of nw: the same scope and the same, non-empty topic (C-1 「같은
// 범위·주제」). A memory named in supersedes or met on the same-title path may be anywhere.
func sameSlot(nw, old Memory) bool {
	return nw.Topic != "" && old.Scope == nw.Scope && TopicKey(old.Topic) == TopicKey(nw.Topic)
}

// autoMode is the auto mode a save is decided under: the save's own (a server that reads the setting on every
// save), else the store's policy.
func (s *Store) autoMode(in SaveInput) bool {
	if in.AutoMode != nil {
		return *in.AutoMode
	}
	return s.Policy.AutoMode
}

// AutoSupersede is one automatic replacement of a user's fact (OutcomeAutoSupersede) as the session
// start tells it: the old and new memory with the titles they have now (the old one's from before the change).
type AutoSupersede struct {
	LedgerID string
	At       int64
	OldID    string
	OldTitle string
	Scope    string // 옛 기억의 범위: 알림은 그 기억이 보이는 자리에서만 낸다
	Project  string
	NewID    string
	NewTitle string // 새 기억을 읽을 수 없으면(지웠다) ""
}

// metaAutoNoticeAt is the prefix of the meta keys that keep, per scope, the time (ms) of the newest automatic
// replacement a session start told there. metaAutoNoticeFloor keeps the time up to which the ledger was found to
// hold no automatic replacement at all.
const (
	metaAutoNoticeAt    = "notice.auto_supersede_at:"
	metaAutoNoticeFloor = "notice.auto_supersede_floor"
)

// AutoNoticeAt is the time (ms) up to which automatic replacements of memories in scope were told at a session
// start, 0 when none was. The mark is per scope: a session in one project telling its own replacements must not
// use up the notice of another project's.
func (s *Store) AutoNoticeAt(scope string) int64 {
	n, _ := strconv.ParseInt(s.Meta(metaAutoNoticeAt+scope), 10, 64)
	return n
}

// SetAutoNoticeAt keeps that the automatic replacements of scope up to at (ms) were told. Only a real session
// start (a bundle kept for a session) sets it: a request or a tool call never does, so the notice is told at the
// next session start and then not again (명세 C-2).
func (s *Store) SetAutoNoticeAt(scope string, at int64) error {
	return s.SetMeta(metaAutoNoticeAt+scope, strconv.FormatInt(at, 10))
}

// AutoSupersedesUnnoticed lists the automatic replacements a session start has not told yet where sees says the
// old memory shows (the session's place), oldest first: each one newer than the mark of its own scope
// (AutoNoticeAt). It reads the ledger only past the floor, and a ledger found to hold no automatic replacement
// at all moves the floor to now, so a DB that never had one is not scanned again at every session start.
func (s *Store) AutoSupersedesUnnoticed(sees func(scope, project string) bool) ([]AutoSupersede, error) {
	// 시각은 읽기 전에 잡는다: 읽은 뒤에 잡으면 읽기와 옮기기 사이에 다른 프로세스가 쓴 자동 대체가 floor 밑에 묻힌다.
	asOf := s.nowMs()
	floor, _ := strconv.ParseInt(s.Meta(metaAutoNoticeFloor), 10, 64)
	all, err := s.AutoSupersedesSince(floor)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		_ = s.SetMeta(metaAutoNoticeFloor, strconv.FormatInt(asOf, 10))
		return nil, nil
	}
	marks := map[string]int64{}
	var out []AutoSupersede
	for _, a := range all {
		if !sees(a.Scope, a.Project) {
			continue
		}
		at, ok := marks[a.Scope]
		if !ok {
			at = s.AutoNoticeAt(a.Scope)
			marks[a.Scope] = at
		}
		if a.At > at {
			out = append(out, a)
		}
	}
	return out, nil
}

// AutoSupersedesSince lists the automatic replacements of a user's fact made after at (ms), in any scope, oldest first, that
// the person has not undone: the ones the next session start tells (명세 C-2). It is the supersede lines of the
// ledger kept as auto whose proposal names the new memory (Payload.NewID), so the daily tidy's own automatic
// changes are not among them.
func (s *Store) AutoSupersedesSince(at int64) ([]AutoSupersede, error) {
	rows, err := s.db.Query(`SELECT `+prefixed("l.", ledgerCols)+`, p.title, p.payload FROM ledger l JOIN proposals p ON p.id=l.proposal_id
		WHERE p.status=? AND p.kind=? AND l.at>? AND l.revert_of='' AND l.reverted_by='' ORDER BY l.at, l.rowid`, StatusAuto, ProposalSupersede, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AutoSupersede
	for rows.Next() {
		var title, payload string
		e, err := scanLedgerWith(rows, &title, &payload)
		if err != nil {
			return nil, err
		}
		var pl Payload
		if json.Unmarshal([]byte(payload), &pl) != nil || pl.NewID == "" || len(e.Targets) == 0 {
			continue
		}
		a := AutoSupersede{LedgerID: e.ID, At: e.At, OldID: e.Targets[0], NewID: pl.NewID}
		if len(e.Before.Memories) > 0 {
			b := e.Before.Memories[0]
			a.OldTitle, a.Scope, a.Project = b.Title, b.Scope, b.Project
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if m, err := getTx(s.db, out[i].NewID); err == nil {
			out[i].NewTitle = m.Title
		}
	}
	return out, nil
}
