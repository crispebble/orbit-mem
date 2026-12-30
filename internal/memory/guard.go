package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 지키는 저장소(Store.Guarded): 쓰는 쪽이 앱이다. 앱이 보내는 글에는 남의 글이 섞일 수 있고, 앱은 그것을 사용자의 말이라고 할 수
// 있다. 그런데 기억은 모든 컴퓨터에 닿는다.
//
// 지키는 것:
//   - 컴퓨터가 늘 지키거나 도구를 부르기 직전에 확인하고 따르는 기억(지키는 기억: 현재값이면서 상시 핵심이거나 tools가 있는 것)은
//     앱의 쓰기로 생기지도, 바뀌지도, 가려지지도, 없어지지도 않는다(keepGuarded).
//   - 앱이 쓴 글은 어느 컴퓨터에서도 사용자의 말로 읽히지 않는다(lowerWordsTx). 사용자의 말에서 온 기억을 앱이 고치면, 거절하지 않고
//     그 출처를 AI의 것으로 바꾼다. 말은 발췌로 남고, 바꾸기 전 출처는 원장 줄에 있어 되돌리면 글과 함께 돌아온다. 앱의 글은 컴퓨터가
//     고치거나 되돌린 뒤에도 앱의 글이라, 컴퓨터의 되돌리기와 버전 복원에서도 본다. 앱이 치우거나 대체하기만 한 글은 여전히 사용자의
//     것이다.
//   - 사용자의 글이어도 그것이 지금도 맞다는 말은 앱의 것일 수 있다. 앱이 아닌 쪽(컴퓨터, 사람, 하루 정리)이 치우거나 대체한 기억을
//     앱이 되살리면 같은 길로 AI의 것이 된다(claimedTx): 같은 주제의 새 규칙을 모든 컴퓨터에서 밀어낼 수 있다. 앱이 제가 치운 것을
//     되살리는 것은 제 변경을 물리는 것뿐이라 등급이 그대로다.
//
// 둘 다 무엇을 시켰는지가 아니라 트랜잭션이 바꾼 것을 본다. 그래서 쓰는 길이 늘어도 여기는 그대로다.

var (
	// ErrKeepCore refuses a write that would change the core, on a guarded store (Store.Guarded).
	ErrKeepCore = i18n.Err("memory.err.keep_core")
	// ErrKeepTools refuses a write that would change what comes before a tool call (a current memory with tools), on a
	// guarded store.
	ErrKeepTools = i18n.Err("memory.err.keep_tools")
)

// What a guarded store does not change (Store.GuardOf).
const (
	GuardCore  = "core"  // 상시 핵심
	GuardTools = "tools" // 도구를 부르기 직전에 떠올리는 기억
)

// GuardOf says why the writer of this store may not change m: GuardCore, GuardTools, or "" when it may.
func (s *Store) GuardOf(m Memory) string {
	switch {
	case !s.Guarded || m.State != StateCurrent:
		return ""
	case m.Pinned:
		return GuardCore
	case len(m.Tools) > 0:
		return GuardTools
	}
	return ""
}

// 지키는 기억을 견주는 법. 쓰기 트랜잭션의 처음과 끝을 견준다.
//   - 줄은 한 글자도 바뀌지 않는다: 들고 나는 것, 글, 상태, 범위, 재검토 기간, 태그, 도구, 별칭, 출처, 본 날.
//   - 줄이 그대로여도 새 값에 가려지거나(같은 주제의 며칠짜리 기억) 어긋나는 말이 옆에 붙을 수 있다. 이런 것은 줄기만 한다.
//   - 다른 기억과의 연결은 memory_links에 있어 견주지 않는다.
//
// 지키는 기억의 id를 먼저 찾아 나머지는 그 id로만 읽는다(ofGuarded의 ?). 모든 기억을 훑는 질의는 그 하나다: 쓰기 잠금을 쥔 채 두 번씩
// 돈다.
const ofGuarded = `(SELECT value FROM json_each(?))`

// guardedRows read the rows of the guarded memories, the id of the memory first.
var guardedRows = []string{
	`SELECT id, * FROM memories WHERE id IN ` + ofGuarded + ` ORDER BY id`,
	`SELECT memory_id, * FROM sources WHERE memory_id IN ` + ofGuarded + ` ORDER BY id`,
	`SELECT memory_id, * FROM sightings WHERE memory_id IN ` + ofGuarded + ` ORDER BY memory_id, day`,
	`SELECT memory_id, * FROM sighting_sessions WHERE memory_id IN ` + ofGuarded + ` ORDER BY memory_id, session, day`,
}

// guardedRow is one thing a computer takes from the guarded memory id, as a text to compare.
type guardedRow struct{ id, text string }

// guardedView is the guarded memories as one reading has them: which are core, their rows, and what lies over or beside
// them on a computer.
type guardedView struct {
	core map[string]bool
	rows []guardedRow
	over []guardedRow
}

// keepGuarded reads the guarded memories in tx, at now, and gives the check for the end of the transaction: ErrKeepCore or
// ErrKeepTools when what the computers take from them is no longer the same.
func keepGuarded(tx *sql.Tx, now int64) (func() error, error) {
	was, err := readGuarded(tx, now)
	if err != nil {
		return nil, err
	}
	return func() error {
		is, err := readGuarded(tx, now)
		if err != nil {
			return err
		}
		var changed []guardedRow
		if !slices.Equal(was.rows, is.rows) {
			changed = append(notIn(was.rows, is.rows), notIn(is.rows, was.rows)...)
		}
		changed = append(changed, notIn(is.over, was.over)...)
		switch {
		case len(changed) == 0:
			return nil
		case slices.ContainsFunc(changed, func(r guardedRow) bool { return was.core[r.id] || is.core[r.id] }):
			return ErrKeepCore
		}
		return ErrKeepTools
	}, nil
}

// notIn are the rows of a that b does not have.
func notIn(a, b []guardedRow) []guardedRow {
	has := make(map[guardedRow]bool, len(b))
	for _, r := range b {
		has[r] = true
	}
	return slices.DeleteFunc(slices.Clone(a), func(r guardedRow) bool { return has[r] })
}

func readGuarded(q querier, now int64) (guardedView, error) {
	v := guardedView{core: map[string]bool{}}
	var ids, core string
	if err := q.QueryRow(`SELECT json_group_array(id), COALESCE(group_concat(CASE WHEN pinned=1 THEN id END),'') FROM memories
		WHERE state='current' AND (pinned=1 OR tools NOT IN ('','[]'))`).Scan(&ids, &core); err != nil {
		return v, err
	}
	for id := range strings.SplitSeq(core, ",") {
		v.core[id] = true
	}
	for _, query := range guardedRows {
		rows, err := rowTexts(q, query, ids)
		if err != nil {
			return v, err
		}
		v.rows = append(v.rows, rows...)
	}
	var err error
	v.over, err = lyingOver(q, now, ids)
	return v, err
}

// lyingOver is what lies over the guarded memories ids or beside them: the newer value that hides one, and the newer
// values that disagree with one (what a computer writes under it).
func lyingOver(q querier, now int64, ids string) ([]guardedRow, error) {
	sides, err := memoriesBy(q, `SELECT f.other_id, `+memoryCols+` FROM (`+openConflictQuery+`) f JOIN memories ON id=f.memory_id
		WHERE f.other_id IN `+ofGuarded, FlagConflict, ids)
	if err != nil {
		return nil, err
	}
	own, err := memoriesBy(q, `SELECT id, `+memoryCols+` FROM memories WHERE id IN `+ofGuarded, ids)
	if err != nil {
		return nil, err
	}
	places := []string{ids}
	where := `AND (scope, topic) IN (SELECT scope, topic FROM memories WHERE id IN ` + ofGuarded + `)`
	if len(sides) > 0 {
		var near []string
		for _, ms := range sides {
			for _, m := range ms {
				near = append(near, m.ID)
			}
		}
		b, _ := json.Marshal(near)
		places = append(places, string(b))
		where = `AND (scope, topic) IN (SELECT scope, topic FROM memories WHERE id IN ` + ofGuarded + ` OR id IN ` + ofGuarded + `)`
	}
	args := make([]any, len(places))
	for i, p := range places {
		args[i] = p
	}
	heads, err := topicHeadsTx(q, now, where, args...)
	if err != nil {
		return nil, err
	}
	var out []guardedRow
	for id, ms := range own {
		if heads.Superseding(ms[0]) != "" {
			out = append(out, guardedRow{id, "hidden"})
		}
	}
	// 옆에 붙는 줄은 지금 보이는지까지 견준다(inject의 conflictReader와 같은 판정): 어긋남이 이미 있던 기억을 다른 대상으로 옮기거나,
	// 확인을 기다려 빠져 있던 것을 확인하면 그 제목이 새로운 곳에 보인다. 지금 보이지 않아도 글과 자리는 견준다: 뒤에 저절로 보인다.
	judge := Viewer{now: time.UnixMilli(now), heads: heads, conflicts: sides}
	for id, ms := range sides {
		shown := judge.ShownSides(id, nil)
		for _, n := range ms {
			until := n.ExpiresAt
			if n.hasShortPeriod() {
				until = n.ReviewAt
			}
			row := guardedRow{id, fmt.Sprintf("beside %q %q %q %q %d", n.ID, n.Title, n.Scope, n.Project, until)}
			out = append(out, row)
			if slices.ContainsFunc(shown, func(m Memory) bool { return m.ID == n.ID }) && !n.HeldForReview(judge.now) {
				out = append(out, guardedRow{id, "shown " + row.text})
			}
		}
	}
	return out, nil
}

// memoriesBy reads the memories of query, whose first column is a key and the rest memoryCols, by that key.
func memoriesBy(q querier, query string, args ...any) (map[string][]Memory, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Memory{}
	for rows.Next() {
		var key string
		m, err := scanMemory(after{rows, &key})
		if err != nil {
			return nil, err
		}
		out[key] = append(out[key], m)
	}
	return out, rows.Err()
}

// after scans a row whose first column is key.
type after struct {
	rows *sql.Rows
	key  *string
}

func (a after) Scan(dest ...any) error { return a.rows.Scan(append([]any{a.key}, dest...)...) }

// rowTexts gives each row of query as one text that has every column, with its first column as the id.
func rowTexts(q querier, query string, args ...any) ([]guardedRow, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []guardedRow
	for rows.Next() {
		values, at := make([]any, len(cols)), make([]any, len(cols))
		for i := range values {
			at[i] = &values[i]
		}
		if err := rows.Scan(at...); err != nil {
			return nil, err
		}
		id, _ := values[0].(string)
		out = append(out, guardedRow{id, fmt.Sprintf("%#v", values)})
	}
	return out, rows.Err()
}

// lowerWordsTx takes the user's grade from the text of an app, and from a text that only an app says holds now: where the
// change c, which wrote cs, leaves a source that reads as the user's own words (owner) on a memory it may not stand on, the
// source becomes one of an AI. The words stay as the excerpt. A source of before the change is taken off whole and a copy
// put in its place (GoneSource.Lowered), both kept in cs: undoing the change brings the text and its source back together.
// finishChangeTx calls it before it writes the ledger line. c.Before.App says that an app made the change.
//
//   - 앱의 변경에서, 앱이 새로 댄 출처는 늘 AI의 것이다. 서 있던 출처와 되돌리기가 도로 붙인 출처는 글과 자리가 그대로이고
//     (sameSaying) 앱이 아닌 쪽이 치운 것을 앱이 되살리지 않았을 때만 남는다(claimedTx). 연결, 재검토했다는 표시, 치우기, 대체는 어느
//     쪽도 아니므로 등급도 그대로다.
//   - 컴퓨터는 제가 고른 글에 제가 고른 출처를 붙인다. 보는 것은 옛 글이나 옛 출처를 그대로 가져오는 되돌리기와 버전 복원뿐이다: 그
//     길로는 앱의 글과 사용자의 말이 저절로 만난다(fitsTx).
func lowerWordsTx(tx *sql.Tx, cs *changeSet, c Change) error {
	app := c.Before.App
	if !app && c.Kind != ChangeRevert && c.Kind != ChangeRestore {
		return nil
	}
	keepsTx := func(src string, m Memory) (bool, error) { return fitsTx(tx, src, m) }
	if app {
		keepsTx = func(src string, m Memory) (bool, error) { return cs.saidTx(tx, c, src, m) }
	}
	ids := slices.Concat(cs.order, cs.created)
	for _, id := range cs.sources {
		ids = append(ids, cs.owners[id])
	}
	for _, id := range uniq(ids) {
		m, err := getTx(tx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return err
		}
		words, err := ownerSourcesTx(tx, id)
		if err != nil {
			return err
		}
		for _, w := range words {
			if keeps, err := keepsTx(w.ID, m); err != nil {
				return err
			} else if keeps {
				continue
			}
			src := w.lowered()
			was, back := cs.back[w.ID]
			if !back && slices.Contains(cs.sources, w.ID) { // 이 변경이 처음 붙인 것: 남길 앞 모습이 없다
				if _, err := tx.Exec(`UPDATE sources SET kind=?, trust=? WHERE id=?`, src.Kind, src.Trust, w.ID); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.Exec(`DELETE FROM sources WHERE id=?`, w.ID); err != nil {
				return err
			}
			if w.Version = was.Version; !back { // 도로 붙인 것은 지금 글이 아니라 떼던 때의 글의 것이다
				if w.Version, err = cs.versionBeforeTx(tx, id); err != nil {
					return err
				}
			}
			w.Lowered = NewID("s-")
			cs.sourcesGone, cs.lowered = append(cs.sourcesGone, w), append(cs.lowered, id)
			if err := insertSourceTx(tx, w.Lowered, id, src, w.At); err != nil {
				return err
			}
		}
	}
	return nil
}

// saidTx says whether source src, which reads as the user's own words, still has the text it stood under, and that not only
// by an app's word (claimedTx), after the change c of an app, which wrote cs, left memory m: the text before the change, or
// for a source the change put back the one it was taken off.
func (cs *changeSet) saidTx(tx *sql.Tx, c Change, src string, m Memory) (bool, error) {
	stands := func(then Memory) (bool, error) {
		if !sameSaying(then, m) {
			return false, nil
		}
		claimed, err := cs.claimedTx(tx, c, m, then.Version)
		return !claimed, err
	}
	if !slices.Contains(cs.sources, src) {
		b, wrote := cs.before[m.ID]
		if !wrote {
			return true, nil
		}
		return stands(b)
	}
	was, back := cs.back[src]
	if !back {
		return false, nil
	}
	then, ok, err := versionSnapshotTx(tx, m.ID, was.Version)
	if err != nil || !ok {
		return false, err
	}
	if slices.Contains(cs.expiryReset, m.ID) { // 날이 지난 것을 되살리면 만료일만 새로 잡는다
		then.ExpiresAt = m.ExpiresAt
	}
	return stands(then)
}

// claimedTx says whether it is only by an app's word that memory m holds, as the change c, which wrote cs, left it: since
// version since, an app brought it back to current after someone else had put it away or replaced it, and no one else has
// put it away or brought it back again after that. When the ledger does not say who put it away, it was not an app.
//
// 상태가 바뀐 자리를 새 버전부터 거슬러 본다. 앱이 치운 것을 앱이 되살린 짝은 없던 일이라 그 앞을 본다. 앱이 제 변경을 되돌려 치운
// 상태로 돌아간 것도 치운 것이 아니다: 되살렸다가 물리는 것만으로 치운 쪽이 앱으로 바뀌면 안 된다.
func (cs *changeSet) claimedTx(tx *sql.Tx, c Change, m Memory, since int) (bool, error) {
	states, err := versionStatesTx(tx, m.ID)
	if err != nil {
		return false, err
	}
	now := LedgerEntry{RevertOf: c.RevertOf, Before: LedgerBefore{App: c.Before.App, After: map[string]int{m.ID: m.Version}}}
	if b, wrote := cs.before[m.ID]; wrote {
		now.Before.Memories = []Memory{b}
	}
	var lines []LedgerEntry
	claimed := false // 앱이 되살렸고, 치운 쪽을 아직 만나지 않았다
	for v := m.Version; ; {
		current, known := states[v]
		if v <= since && (current || !claimed) { // since에 서 있던 그대로다
			return false, nil
		}
		before, any := states[v-1]
		if !known || !any { // 여기까지 온 까닭을 버전이 말하지 않는다
			return v > 1 || !current, nil
		}
		if before == current {
			v--
			continue
		}
		if lines == nil {
			if lines, err = ledgerLinesTx(tx, `targets LIKE ?`, `%"`+m.ID+`"%`); err != nil {
				return false, err
			}
			lines = append([]LedgerEntry{now}, lines...)
		}
		i := slices.IndexFunc(lines, func(e LedgerEntry) bool { return wroteVersion(e, m.ID, v) })
		app := i >= 0 && lines[i].Before.App
		switch {
		case current && i >= 0 && !app: // 다른 쪽이 되살렸다
			return false, nil
		case current:
			claimed = true
		case !app:
			return claimed, nil
		default:
			undone, err := wentBackTx(tx, lines[i], m.ID)
			if err != nil {
				return false, err
			}
			if undone > 0 && undone < v {
				v = undone
				continue
			}
		}
		v--
	}
}

// versionStatesTx says of each version of memory id that can be read whether it is a current one.
func versionStatesTx(tx *sql.Tx, id string) (map[int]bool, error) {
	rows, err := tx.Query(`SELECT v.version, COALESCE(`+snapshotCurrentSQL("v")+`,0) FROM memory_versions v WHERE v.memory_id=? AND json_valid(v.snapshot)`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var version int
		var current bool
		if err := rows.Scan(&version, &current); err != nil {
			return nil, err
		}
		out[version] = current
	}
	return out, rows.Err()
}

// wentBackTx is, for line e, a change of an app that took memory id out of current, the version it went back to when it
// undid an app's change of the memory, else 0: then it put nothing away, it only gave back the state from before.
func wentBackTx(tx *sql.Tx, e LedgerEntry, id string) (int, error) {
	if e.RevertOf == "" {
		return 0, nil
	}
	of, err := ledgerLineTx(tx, e.RevertOf)
	if errors.Is(err, ErrInvalid) || err == nil && !of.Before.App {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	for _, b := range of.Before.Memories {
		if b.ID == id {
			return b.Version, nil
		}
	}
	return 0, nil
}

// fitsTx says whether source src, which reads as the user's own words, may stand on the title and body of m, which an undo
// or a restore on a computer brought together: always, unless they are an app's text and src never stood on it before.
//
// 글은 처음 나타날 때 누구의 것인지 정해진다. 앱의 변경이 남긴 새 글은 앱의 것이고, 앱의 글을 고친 글도 그렇다: 앱의 말이 남아 있을 수
// 있다. 앱이 한 번도 바꾸지 않은 기억은 여기서 걸리지 않는다.
func fitsTx(tx *sql.Tx, src string, m Memory) (bool, error) {
	lines, err := ledgerLinesTx(tx, `targets LIKE ?`, `%"`+m.ID+`"%`)
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(lines, func(e LedgerEntry) bool { return e.Before.App }) {
		return true, nil
	}
	slices.Reverse(lines)
	attached := func(e LedgerEntry) bool { return slices.Contains(e.Before.SourceIDs, src) }
	gone := func(e LedgerEntry) bool {
		return slices.ContainsFunc(e.Before.SourcesGone, func(g GoneSource) bool { return g.ID == src })
	}
	// 원장이 붙였다고 하기 전에 떼였다고 하거나 아무 말이 없으면, 원장보다 먼저 붙어 있었다
	first := slices.IndexFunc(lines, func(e LedgerEntry) bool { return attached(e) || gone(e) })
	on := first < 0 || !attached(lines[first])
	type text struct{ title, body string }
	fromApp, under := map[text]bool{}, map[text]bool{} // under: src가 서 있던 글
	last := false
	see := func(v Memory, app bool) {
		t := text{v.Title, v.Body}
		if _, known := fromApp[t]; !known {
			fromApp[t] = app || last
		}
		last, under[t] = fromApp[t], under[t] || on
	}
	for _, e := range lines {
		for _, b := range e.Before.Memories {
			if b.ID == m.ID {
				see(b, false)
			}
		}
		on = (on || attached(e)) && !gone(e) // 도로 붙이자마자 낮춘 줄에는 둘 다 있다
		app := e.Before.App && bumped(e, m.ID)
		v, ok, err := versionSnapshotTx(tx, m.ID, e.Before.After[m.ID])
		if err != nil || !ok && app { // 앱이 무엇을 썼는지 알 수 없다
			return false, err
		}
		if ok {
			see(v, app)
		}
	}
	t := text{m.Title, m.Body}
	return under[t] || !fromApp[t], nil
}

// sameSaying says whether a and b, two readings of one memory, say the same and are to be shown at the same places for as
// long. Whether they are shown now (the state) is not asked: a text put away or brought back is still whose it was.
func sameSaying(a, b Memory) bool {
	return a.Title == b.Title && a.Body == b.Body && a.Kind == b.Kind && a.Scope == b.Scope && a.Project == b.Project &&
		a.Topic == b.Topic && slices.Equal(a.Tags, b.Tags) && slices.Equal(a.Aliases, b.Aliases) && slices.Equal(a.Tools, b.Tools) &&
		a.Retention == b.Retention && a.ExpiresAt == b.ExpiresAt
}

// lowered is g as a source of an AI.
func (g GoneSource) lowered() Source {
	src := Source{Kind: g.Kind, Ref: g.Ref, Excerpt: g.Excerpt, Hash: g.Hash, Rechecked: g.Rechecked}
	if src.Kind == SourceQuote {
		src.Kind = SourceSession
	}
	return src
}

// ownerSourcesTx are the sources of memory id that read as the user's own words.
func ownerSourcesTx(tx *sql.Tx, id string) ([]GoneSource, error) {
	rows, err := tx.Query(`SELECT id,memory_id,kind,ref,excerpt,hash,at,trust,rechecked FROM sources WHERE memory_id=? AND (kind=? OR trust=?) ORDER BY rowid`,
		id, SourceQuote, TrustOwner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GoneSource
	for rows.Next() {
		var g GoneSource
		if err := rows.Scan(&g.ID, &g.MemoryID, &g.Kind, &g.Ref, &g.Excerpt, &g.Hash, &g.At, &g.Trust, &g.Rechecked); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
