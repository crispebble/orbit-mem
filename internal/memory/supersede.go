package memory

// 저장 때 대체(명세 · orbit-mem 2판 10절), 도구 트리거(6절), 세션 표시(정정·새 기억·도구 회상을 한 세션에 한 번만
// 알리는 기록). 대체된 기억은 superseded + superseded_by다. 쓰는 쪽이 지목한 기억은 supersedeTx가, 같은 자리(범위·종류
// 무리·주제)의 현재값은 저장 끝의 주제 자리 맞추기(seat.go)가 대체한다. 되는지는 쓰기 규칙 표(rules.go writePolicy)가 정한다.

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

// supersedeTx replaces, for memory m just saved, the memories the writer named (in.Supersedes, in.Replaces): a
// named memory of any scope, kind or topic is replaced at once, whoever's words it holds (명세 · orbit-mem 2판 10절
// 「주제가 다른 옛 판은 supersedes로 직접 지목해 대체한다」, 「출처 종류는 대체를 막지 않는다」). The write policy holds the trust
// levels (writePolicy OpSupersede): a save standing on untrusted sources only does not replace an owner or agent
// memory. That refuses the whole save for the one in Replaces (ErrUntrusted); one in Supersedes is left as it is and
// reported in Conflicts. The current value of m's own topic seat is not here: settleSeatTx replaces it (seat.go),
// so a topic replaces only within the same scope, kind group and topic, and a volatile or untrusted save replaces
// nothing by its topic.
func (s *Store) supersedeTx(tx *sql.Tx, m Memory, in SaveInput, now int64) (SaveReport, error) {
	var rep SaveReport
	targets := slices.Clone(in.Supersedes)
	if in.Replaces != "" {
		targets = append(targets, in.Replaces)
	}
	if len(targets) == 0 {
		return rep, nil
	}
	// 이번 저장의 믿음 등급으로 판단한다: 같은 제목 경로의 m은 예전 출처를 가진 기억이라 그 등급은 이번 저장의 것이 아니다.
	newTrust := in.saveTrust()
	if in.Who.quote() != "" { // 함께 준 사용자 말은 사용자 말 출처처럼 믿는다(owner)
		newTrust = TrustOwner
	}
	permit, err := checkWrite(in.Who, OpSupersede, newTrust)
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
		if old.State != StateCurrent {
			continue // 이미 대체됐거나 치운 판
		}
		if !permit.mayWriteOver(old.Trust) {
			if id == in.Replaces {
				return rep, fmt.Errorf("%w: %s", ErrUntrusted, m.ID)
			}
			rep.Conflicts = append(rep.Conflicts, id)
			rep.untrusted = append(rep.untrusted, id)
			continue
		}
		reason := "지목해 대체: " + m.Title
		old.State, old.SupersededBy, old.StaleReason = StateSuperseded, m.ID, reason
		old.Version++
		old.UpdatedAt = max(now, old.UpdatedAt)
		if err := writeTx(tx, old, "supersede", reason, now); err != nil {
			return rep, err
		}
		rep.Superseded = append(rep.Superseded, id)
	}
	return rep, nil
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
	const live = `tools NOT IN ('','[]') AND state='current'`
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
	MarkCandidate  = "candidate"  // 요청 회상의 후보 줄로 제목만 보임: 본문은 아직 주지 않았다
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

// ConfirmedSince maps the memories that became current after at (Unix ms) to when: the first version after at
// whose snapshot reads as current (snapshotCurrentSQL, the mapping of legacyState for old snapshots), with no
// such version at or before at. A memory already current by then is not one, however often it was saved again
// or edited.
func (s *Store) ConfirmedSince(at int64) (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT memory_id, MIN(at) FROM memory_versions v WHERE at>? AND `+snapshotCurrentSQL("v")+`
		AND NOT EXISTS (SELECT 1 FROM memory_versions p WHERE p.memory_id=v.memory_id AND p.at<=? AND `+snapshotCurrentSQL("p")+`)
		GROUP BY memory_id`, at, at)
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
