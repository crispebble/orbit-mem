package memory

// 화면이 읽는 변경 기록이다. 여기서는 쓰지 않는다.
//
// 읽는 것은 묶음과 되돌리기 상태를 구하는 얇은 줄(LedgerHeads, Standings)과, 보일 줄만 통째로 읽는 것(LedgerChanges, LedgerAbout)의 둘로
// 나뉜다. 원장이 커도 목록을 만들 때 바뀌기 전 값과 글을 읽지 않으려는 것이다.
//
// 읽기 트랜잭션을 쓰지 않는다: 질의 사이에 들어온 쓰기가 섞여 보일 수 있고, 바꾸는 쪽은 제 트랜잭션에서 다시 본다.

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// LedgerHead is a ledger line without its text and without what it replaced.
type LedgerHead struct {
	ID string
	At int64 // Unix ms, when the line was recorded
	// Written is when the change was made (Unix ms), the time the history of a memory gives its version. It is At
	// but for a late write, which is recorded later than it was made.
	Written int64
	// Kind is the kind of the change (ChangeSave and the others).
	Kind string
	// Actor, Channel, Session, Host and Connection are those of LedgerEntry.
	Actor, Channel, Session, Host, Connection string
	// RevertOf is the line this one reverted and RevertedBy the line that reverted this one, both "" for none.
	RevertOf, RevertedBy string
	// Op is the id of the late write that made this line (NoteOp), "" for a line made at once and for a line whose own
	// id is that of the write.
	Op string
}

// ChangeStanding is how a first change stands now. A first change is a line that reverts none (RevertOf is empty); the
// revert of it, the revert of that revert and so on are its chain.
type ChangeStanding struct {
	// Live says that the change is in effect: its chain holds an even number of reverts.
	Live bool
	// Last is the last line of the chain, the change itself when it has no revert. Reverting Last flips Live.
	Last LedgerHead
	// With are the other first changes that always move with this one, in the order they were written: one late write
	// reverted a line of each chain. Nil when it moves alone.
	With []string
}

// LedgerChange is a ledger line with what a screen shows of it.
type LedgerChange struct {
	LedgerEntry
	// After is the version of each memory as the line left it, without its sources and links. A memory that was deleted
	// for good or moved to another store is not in it.
	After map[string]Memory
	// Reasons is, for the memories of After, the reason written on the version the line left: why it was removed, for
	// one. A memory without one, and one deleted for good, is not in it.
	Reasons map[string]string
	// Linked are the links the line made or removed; Before.Links and Before.LinksGone say which.
	Linked []Link
	// Imported says that the line is a link or a core place that came with the move of memories into this store. A core
	// place counts only when the connection that moved the memory gave it within a minute of the move.
	Imported bool
	// Lost are the memories for which the line wrote a text that was never in use (a late write that lost), as their
	// history says of that version.
	Lost []string
	// Stuck is why the chain of the line cannot be reverted or applied again, nil when it can: ErrLedgerForgotten,
	// ErrLedgerMoved, ErrNotRevertable, or ErrMovesTogether for a change that is held by those it moves with. It does
	// not tell whether later changes refuse the revert; the revert itself does.
	Stuck error
}

// Written is when the change of the line was made (LedgerHead.Written).
func (c LedgerChange) Written() int64 { return c.madeAt() }

// ErrMovesTogether is the ErrNotRevertable of a change that moves with others (ChangeStanding.With) when one of them
// cannot be reverted or some are in effect and some are not.
var ErrMovesTogether error = movesTogether{ErrNotRevertable}

type movesTogether struct{ error }

func (e movesTogether) Unwrap() error { return e.error }

// LedgerHeads reads every line of the ledger in the order it was written, oldest first.
func (s *Store) LedgerHeads() ([]LedgerHead, error) { return ledgerHeads(s.db) }

// ledgerHeads는 LedgerHeads다. 차례는 rowid다: 때(at)는 같을 수도, 시계가 뒤로 가 거꾸로일 수도 있다.
func ledgerHeads(q querier) ([]LedgerHead, error) {
	rows, err := q.Query(`SELECT id,at,proposal_kind,actor,channel,session,host,connection,revert_of,reverted_by,
		CASE WHEN json_valid(notes) THEN COALESCE(json_extract(notes,'$.` + NoteOp + `'),'') ELSE '' END,
		CASE WHEN json_valid(notes) THEN COALESCE(json_extract(notes,'$.` + NoteMade + `'),at) ELSE at END FROM ledger ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LedgerHead
	for rows.Next() {
		var h LedgerHead
		if err := rows.Scan(&h.ID, &h.At, &h.Kind, &h.Actor, &h.Channel, &h.Session, &h.Host, &h.Connection, &h.RevertOf, &h.RevertedBy, &h.Op, &h.Written); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// Standings gives how each first change of heads stands, by its id. heads are all the lines in the order they were
// written (LedgerHeads).
func Standings(heads []LedgerHead) map[string]ChangeStanding {
	standings, _, blocks := standingsOf(heads)
	for id, block := range blocks {
		st := standings[id]
		st.With = slices.DeleteFunc(slices.Clone(block), func(member string) bool { return member == id })
		standings[id] = st
	}
	return standings
}

// standingsOf는 With를 채우지 않은 Standings와, 줄마다 그 줄이 든 사슬의 첫 변경과, 함께 움직이는 첫 변경마다 그 덩어리(저를 넣어
// 적힌 차례, 덩어리의 것이 한 조각을 나눠 쓴다)다. 혼자 움직이는 것은 덩어리가 없고, 사슬이 끊긴 되돌리기 줄(가리키는 줄이 없다)은 어느
// 쪽에도 없다.
func standingsOf(heads []LedgerHead) (map[string]ChangeStanding, map[string]string, map[string][]string) {
	reverts := map[string]LedgerHead{}
	for _, h := range heads {
		if h.RevertOf != "" {
			reverts[h.RevertOf] = h
		}
	}
	standings, firstOf := map[string]ChangeStanding{}, map[string]string{}
	var firsts []string
	// 한 덩어리는 서로소 집합으로 잇는다: 사슬 하나가 늦은 쓰기 둘에 걸치면 두 쓰기의 것이 모두 함께 움직인다.
	parent, owner := map[string]string{}, map[string]string{}
	var root func(string) string
	root = func(id string) string {
		if p, ok := parent[id]; ok {
			parent[id] = root(p)
			return parent[id]
		}
		return id
	}
	for _, h := range heads {
		if h.RevertOf != "" {
			continue // RevertOf가 없는 revert 줄(이미 되돌린 것을 늦게 또 되돌렸다)은 첫 변경이다
		}
		last, live := h, true
		firstOf[h.ID] = h.ID
		firsts = append(firsts, h.ID)
		for r, ok := reverts[last.ID]; ok; r, ok = reverts[last.ID] {
			last, live = r, !live
			firstOf[r.ID] = h.ID
			// 쓰기의 첫 줄은 id가 op고 notes에 적지 않는다.
			op := cmp.Or(r.Op, r.ID)
			if other, ok := owner[op]; !ok {
				owner[op] = h.ID
			} else if a, b := root(other), root(h.ID); a != b {
				parent[b] = a
			}
		}
		standings[h.ID] = ChangeStanding{Live: live, Last: last}
	}
	roots := map[string][]string{}
	for _, id := range firsts {
		roots[root(id)] = append(roots[root(id)], id)
	}
	blocks := map[string][]string{}
	for _, block := range roots {
		if len(block) == 1 {
			continue
		}
		for _, id := range block {
			blocks[id] = block
		}
	}
	return standings, firstOf, blocks
}

// blockStuck says, for each of the lines ids, why the block of its chain cannot be reverted or applied again, nil when
// it can. The block is the first change and those it moves with (ChangeStanding.With): it is refused whole when one of
// them can never be reverted here or they are not all in effect or all reverted. heads are all the lines (ledgerHeads),
// read by q as the rest is. 화면과 함께 되돌리는 쓰기가 이 함수 하나로 같은 답을 낸다. 화면의 묶음이 갈리는지는 보지 않는다.
func blockStuck(q querier, heads []LedgerHead, ids []string) (map[string]error, error) {
	return blockStuckWith(q, heads, ids, nil)
}

// blockStuckWith는 have에 있는 줄을 다시 읽지 않는 blockStuck이다. 화면은 보일 줄을 이미 읽었다.
func blockStuckWith(q querier, heads []LedgerHead, ids []string, have map[string]LedgerEntry) (map[string]error, error) {
	standings, firstOf, blocks := standingsOf(heads)
	blockOf := func(first string) []string {
		if block, ok := blocks[first]; ok {
			return block
		}
		return []string{first}
	}
	// 덩어리마다 한 번만 읽고 판정한다: 쓰기 트랜잭션 안에서도 부르고, 덩어리는 수백일 수 있다.
	var need []string
	read := map[string]bool{}
	for _, id := range ids {
		if first, ok := firstOf[id]; ok && !read[first] {
			for _, member := range blockOf(first) {
				read[member] = true
				need = append(need, member, standings[member].Last.ID)
			}
		}
	}
	lines, missing := map[string]LedgerEntry{}, []string{}
	for _, id := range need {
		if e, ok := have[id]; ok {
			lines[id] = e
		} else {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		more, err := linesByID(q, missing)
		if err != nil {
			return nil, err
		}
		maps.Copy(lines, more)
	}
	f, err := presentTx(q, lines)
	if err != nil {
		return nil, err
	}
	// never는 첫 변경 first의 사슬을 여기서 아예 되돌릴 수 없는 까닭(why)이다. err는 읽지 못한 것이다.
	never := func(first string) (why, err error) {
		for _, id := range []string{first, standings[first].Last.ID} {
			e := lines[id]
			// 되돌릴 것을 가리키지 않는 되돌리기는 늦게 온 쓰기가 남긴다. 아무것도 바꾸지 않았을 때만 되돌릴 것이 없다.
			if e.ProposalKind == ChangeRevert && e.RevertOf == "" {
				if nothing, err := changedNothing(q, e); err != nil {
					return nil, err
				} else if nothing {
					return fmt.Errorf("%w: %s", ErrNotRevertable, e.ID), nil
				}
			}
			if why := sessionLineRefusal(e, f); why != nil {
				return why, nil
			}
		}
		return nil, nil
	}
	verdicts := map[string]error{}
	judge := func(block []string) error {
		own := make([]error, len(block))
		held := false
		for i, member := range block {
			why, err := never(member)
			if err != nil {
				return err
			}
			own[i] = why
			held = held || why != nil || standings[member].Live != standings[block[0]].Live
		}
		for i, member := range block {
			if own[i] == nil && held && len(block) > 1 {
				own[i] = ErrMovesTogether
			}
			verdicts[member] = own[i]
		}
		return nil
	}
	out := map[string]error{}
	for _, id := range ids {
		first, ok := firstOf[id]
		if !ok {
			out[id] = fmt.Errorf("%w: %s", ErrNotRevertable, id)
			continue
		}
		if _, done := verdicts[first]; !done {
			if err := judge(blockOf(first)); err != nil {
				return nil, err
			}
		}
		out[id] = verdicts[first]
	}
	return out, nil
}

// changedNothing says whether line e left the text, state, seat and links of every memory as it found them.
func changedNothing(q querier, e LedgerEntry) (bool, error) {
	if len(e.Before.Created)+len(linksMade(e.Before))+len(e.Before.LinksGone) > 0 {
		return false, nil
	}
	after, err := leftBy(q, e)
	if err != nil {
		return false, err
	}
	written := writtenMemories(e)
	return !slices.ContainsFunc(e.Before.Memories, func(m Memory) bool {
		left, ok := after[m.ID]
		return slices.Contains(written, m.ID) && (!ok || !SameHeld(m, left))
	}), nil
}

// linesByID reads the lines ids, by id; one that is not there is left out.
func linesByID(q querier, ids []string) (map[string]LedgerEntry, error) {
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	lines, err := ledgerLinesTx(q, `id IN (SELECT value FROM json_each(?))`, string(list))
	if err != nil {
		return nil, err
	}
	out := map[string]LedgerEntry{}
	for _, e := range lines {
		out[e.ID] = e
	}
	return out, nil
}

// presentTx is the part of revertFacts that says which memories of lines are still here (lineRefusal).
func presentTx(q querier, lines map[string]LedgerEntry) (revertFacts, error) {
	f := revertFacts{Now: map[string]int{}, Moved: map[string]bool{}}
	var ids []string
	for _, e := range lines {
		ids = append(ids, lineMemories(e)...)
	}
	ids = uniq(ids)
	list, err := json.Marshal(ids)
	if err != nil {
		return f, err
	}
	rows, err := q.Query(`SELECT id,version FROM memories WHERE id IN (SELECT value FROM json_each(?))`, string(list))
	if err != nil {
		return f, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var version int
		if err := rows.Scan(&id, &version); err != nil {
			return f, err
		}
		f.Now[id] = version
	}
	if err := rows.Err(); err != nil {
		return f, err
	}
	rows.Close() // 저장소의 연결은 하나다
	for _, id := range ids {
		if _, ok := f.Now[id]; ok {
			continue
		}
		if forgotten, err := forgottenTx(q, id, ""); err != nil {
			return f, err
		} else if !forgotten {
			f.Moved[id] = true
		}
	}
	return f, nil
}

// LedgerChanges reads the lines ids whole, in the order of ids. An id that is in no line is left out, and one given twice
// comes once.
func (s *Store) LedgerChanges(ids []string) ([]LedgerChange, error) {
	found, err := linesByID(s.db, ids)
	if err != nil {
		return nil, err
	}
	var lines []LedgerEntry
	for _, id := range ids {
		if e, ok := found[id]; ok {
			lines = append(lines, e)
			delete(found, id)
		}
	}
	return s.shownChanges(lines)
}

// LedgerAbout reads the lines that are about memory memoryID, reverts among them, newest first. A line that changed only
// a link or a source of it is one of them.
func (s *Store) LedgerAbout(memoryID string) ([]LedgerChange, error) {
	lines, err := linesAboutTx(s.db, memoryID)
	if err != nil {
		return nil, err
	}
	// linesAboutTx는 targets를 글자로 찾는다: id가 아닌 글을 받아도 남의 줄을 주지 않는다.
	return s.shownChanges(slices.DeleteFunc(lines, func(e LedgerEntry) bool { return !slices.Contains(e.Targets, memoryID) }))
}

// replacedByCond는 그 기억(두 번 넣는다)에 대체된 적이 있는 기억이 든 줄이다. 대체된 적이 있는지는 지금 상태가 아니라 버전 이력에만
// 남는다. 이력은 한 번만 훑어 목록으로 둔다: 줄마다 훑으면 기억과 변경이 함께 늘 때 화면이 열리지 않는다. 앞의 조건은 글이 긴
// 버전의 JSON을 모두 풀지 않게 한다. json_valid는 빈 글이나 끊긴 JSON인 줄 하나 때문에 질의 전체가 실패하지 않게 한다(scanLedger도
// 그런 칸을 넘긴다). json_each에 NULL을 주면 줄이 없으니 조건의 차례와 상관이 없다.
const replacedByCond = `rowid IN (SELECT l.rowid FROM ledger l, json_each(CASE WHEN json_valid(l.targets) THEN l.targets END) t WHERE t.value IN (
	SELECT memory_id FROM memory_versions WHERE instr(snapshot,?)>0 AND json_extract(snapshot,'$.supersededBy')=?))`

// LedgerReplacedBy reads the lines that put another memory out of use for memory memoryID, reverts among them, newest
// first. A replacement that was undone since is one of them, and so is a line that does not have memoryID among its
// Targets (SupersedeAs writes only the replaced one). Nothing is known of a replaced memory that was deleted for good.
func (s *Store) LedgerReplacedBy(memoryID string) ([]LedgerChange, error) {
	lines, err := ledgerLinesTx(s.db, replacedByCond, memoryID, memoryID)
	if err != nil {
		return nil, err
	}
	changes, err := s.shownChanges(lines)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(changes, func(c LedgerChange) bool {
		return !slices.ContainsFunc(c.Before.Memories, func(old Memory) bool {
			now, ok := c.After[old.ID]
			return ok && now.SupersededBy == memoryID && old.SupersededBy != memoryID
		})
	}), nil
}

// linkingCond는 기억들(JSON 배열 하나)의 연결을 더하거나 뗀 줄이다. 뗀 연결도 memory_links에 남아 있다. instr은 연결이 없는 줄의
// JSON을 풀지 않게 한다. 끊긴 JSON인 before는 replacedByCond처럼 넘긴다. 마지막 갈래는 links 없이 link 하나만 적은 schema 8 전의
// 줄(연결 제안을 받아들인 줄)이다.
const linkingCond = `rowid IN (WITH ours AS MATERIALIZED (SELECT id FROM memory_links
		WHERE a IN (SELECT value FROM json_each(?1)) OR b IN (SELECT value FROM json_each(?1)))
	SELECT l.rowid FROM ledger l, json_each(CASE WHEN json_valid(l.before) THEN l.before END,'$.links') t WHERE instr(l.before,'"links":')>0 AND t.value IN (SELECT id FROM ours)
	UNION ALL
	SELECT l.rowid FROM ledger l, json_each(CASE WHEN json_valid(l.before) THEN l.before END,'$.linksGone') t WHERE instr(l.before,'"linksGone":')>0 AND t.value IN (SELECT id FROM ours)
	UNION ALL
	SELECT rowid FROM ledger WHERE instr(before,'"link":')>0 AND json_extract(CASE WHEN json_valid(before) THEN before END,'$.link') IN (SELECT id FROM ours))`

// LedgerLinking reads the lines that made or removed a link of one of the memories ids, reverts among them, newest first.
func (s *Store) LedgerLinking(ids []string) ([]LedgerChange, error) {
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	lines, err := ledgerLinesTx(s.db, linkingCond, string(list))
	if err != nil {
		return nil, err
	}
	return s.shownChanges(lines)
}

// shownChanges는 lines에 화면이 보일 것을 붙인다.
func (s *Store) shownChanges(lines []LedgerEntry) ([]LedgerChange, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	out := make([]LedgerChange, len(lines))
	ids := make([]string, len(lines))
	have := map[string]LedgerEntry{}
	// 남긴 버전은 줄마다 묻지 않고 한 번에 읽는다: 메뉴의 수는 화면마다 7일 치 줄을 모두 읽는다.
	versions, err := leftVersionsOf(s.db, lines)
	if err != nil {
		return nil, err
	}
	for i, e := range lines {
		c := LedgerChange{LedgerEntry: e, After: map[string]Memory{}, Reasons: map[string]string{}}
		for id, v := range leftNumbers(e) {
			left, ok := versions[versionKey{id, v}]
			if !ok {
				continue
			}
			c.After[id] = left.memory
			// 완전히 지운 기억의 까닭은 지운 글을 담을 수 있어 뺀다.
			if left.reason != "" && !slices.Contains(e.Before.Forgotten, id) {
				c.Reasons[id] = left.reason
			}
		}
		for id, v := range leftNumbers(e) {
			lost, err := lostBetween(s.db, id, targetVersion(e, id), v)
			if err != nil {
				return nil, err
			}
			if lost {
				c.Lost = append(c.Lost, id)
			}
		}
		have[e.ID] = e
		for _, id := range uniq(slices.Concat(linksMade(e.Before), e.Before.LinksGone)) {
			if l, err := s.linkByID(id); err == nil {
				c.Linked = append(c.Linked, l)
			} else if !errors.Is(err, ErrNotFound) {
				return nil, err
			}
		}
		if c.Imported, err = imported(s.db, c); err != nil {
			return nil, err
		}
		out[i], ids[i] = c, e.ID
	}
	heads, err := ledgerHeads(s.db)
	if err != nil {
		return nil, err
	}
	stuck, err := blockStuckWith(s.db, heads, ids, have)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Stuck = stuck[out[i].ID]
	}
	return out, nil
}

// leftNumbers는 줄 e가 남긴 버전의 번호다. 바꾼 뒤의 버전을 적지 않은 옛 줄은 바로 다음 버전을 남겼다고 본다(wroteVersion과 같다).
func leftNumbers(e LedgerEntry) map[string]int {
	versions := map[string]int{}
	for _, id := range writtenMemories(e) {
		versions[id] = targetVersion(e, id) + 1
	}
	for id, v := range e.Before.After {
		versions[id] = v
	}
	return versions
}

// leftBy는 줄 e가 남긴 버전이다.
func leftBy(q querier, e LedgerEntry) (map[string]Memory, error) {
	out := map[string]Memory{}
	for id, v := range leftNumbers(e) {
		if m, ok, err := versionSnapshotTx(q, id, v); err != nil {
			return nil, err
		} else if ok {
			out[id] = m
		}
	}
	return out, nil
}

// lostBetween은 기억 id의 버전 from과 to 사이에 쓰인 적 없는 글의 버전이 있는지다. 한 줄이 버전을 하나만 남기면 묻지 않는다.
func lostBetween(q querier, id string, from, to int) (lost bool, err error) {
	if from == 0 || to-from < 2 {
		return false, nil
	}
	err = q.QueryRow(`SELECT EXISTS(SELECT 1 FROM memory_versions WHERE memory_id=? AND version>? AND version<? AND action=?)`,
		id, from, to, actionSplitLost).Scan(&lost)
	return lost, err
}

type versionKey struct {
	id      string
	version int
}

type leftVersion struct {
	memory Memory
	reason string
}

// leftVersionsOf는 lines가 남긴 버전을 질의 하나로 읽는다. 없는 버전은 빠진다.
func leftVersionsOf(q querier, lines []LedgerEntry) (map[versionKey]leftVersion, error) {
	var want [][2]any
	for _, e := range lines {
		for id, v := range leftNumbers(e) {
			want = append(want, [2]any{id, v})
		}
	}
	list, err := json.Marshal(want)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(`SELECT v.memory_id, v.version, v.snapshot, v.reason FROM json_each(?) w
		CROSS JOIN memory_versions v ON v.memory_id=json_extract(w.value,'$[0]') AND v.version=json_extract(w.value,'$[1]')`, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[versionKey]leftVersion{}
	for rows.Next() {
		var k versionKey
		var raw, reason string
		if err := rows.Scan(&k.id, &k.version, &raw, &reason); err != nil {
			return nil, err
		}
		if _, ok := out[k]; ok {
			continue
		}
		m, err := decodeSnapshot([]byte(raw))
		if err != nil {
			return nil, err
		}
		out[k] = leftVersion{m, reason}
	}
	return out, rows.Err()
}

// RemovalNote is what a screen shows of the reason of a removal: the words a person or an AI wrote. Of one a learning
// cleanup wrote it is the agent's note alone; one the store wrote by itself is "".
func RemovalNote(reason string) string {
	if basis, ok := strings.CutPrefix(reason, learnRemoveHead); ok {
		if strings.HasPrefix(basis, learnBasisHead) { // 실행 id의 줄
			_, note, _ := strings.Cut(basis, "\n")
			return note
		}
		return basis
	}
	// 머리 뒤에 id까지 보아 같은 말로 시작하는 사람의 글은 남긴다.
	for _, head := range []string{proposalApprovedHead + "p-", revertReasonHead + "l-", JournalReason + ": "} {
		if strings.HasPrefix(reason, head) {
			return ""
		}
	}
	return reason
}

// importReason은 ImportReason의 머리다. 서버로 옮길 때는 연결이 뒤에 오고, 연결은 OriginRef에, 핵심은 그 앞 버전의 까닭에 남는다.
const importReason = "import: "

// ImportReason is the reason a move of memories writes on what it brings in, from saying where from: the connection of
// the computer for a move to a server (LedgerChange.Imported reads it back), else the address or the file.
func ImportReason(from string) string { return importReason + from }

// importPinWithin은 옮겨 오기가 기억을 넣고 핵심에 올리기까지로 보는 때(ms)다. 앞 버전의 까닭만 보면 옮긴 뒤 아무도 고치지 않은 기억을
// 며칠 뒤 사람이 처음 올린 것도 옮겨 온 것이 된다. 다시 옮길 때 늦게 올라간 핵심은 보통 줄로 남는다.
const importPinWithin = 60_000

// imported는 c가 옮겨 올 때 생긴 연결이거나 핵심인지다. 옮겨 온 기억 자체는 원장에 줄이 없다.
func imported(q querier, c LedgerChange) (bool, error) {
	switch c.ProposalKind {
	case ChangeLink:
		made := linksMade(c.Before)
		return len(made) > 0 && !slices.ContainsFunc(c.Linked, func(l Link) bool {
			return slices.Contains(made, l.ID) && !strings.HasPrefix(l.OriginRef, importReason)
		}) && slices.ContainsFunc(c.Linked, func(l Link) bool { return slices.Contains(made, l.ID) }), nil
	case ChangePin:
		for _, m := range c.Before.Memories {
			var reason string
			var at int64
			err := q.QueryRow(`SELECT reason,at FROM memory_versions WHERE memory_id=? AND version=?`, m.ID, m.Version).Scan(&reason, &at)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			} else if err != nil {
				return false, err
			}
			connection, ok := strings.CutPrefix(reason, importReason)
			if !ok || connection != c.Connection || c.At-at > importPinWithin {
				return false, nil
			}
		}
		return len(c.Before.Memories) > 0, nil
	}
	return false, nil
}
