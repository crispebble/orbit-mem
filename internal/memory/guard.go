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
//     그 출처를 AI의 것으로 바꾼다. 말은 발췌로 남고, 바꾸기 전 출처는 원장 줄에 있어 되돌리면 글과 함께 돌아온다.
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

// lowerWordsTx makes the sources that read as the user's own words (owner) ones of an AI, for each memory that the change cs
// of an app made or left saying something else, or saying it elsewhere (sameSaying). The words stay as the excerpt. A source
// that stood before the change is taken off whole and a new one put in its place, both kept in cs: undoing the change
// brings the text and its source back together. finishChangeTx calls it before it writes the ledger line.
//
// 되돌리기가 도로 붙인 출처는, 떼던 때의 글이 함께 돌아왔을 때만 그대로 둔다. 글이 다르면 다른 글의 근거다. 컴퓨터(app이 false)의
// 변경에서는 이것만 본다: 앱이 떼었던 출처가 그 뒤 앱이 고친 글에 도로 붙는 길이다.
// 연결만 바꾸는 것과 재검토했다는 표시는 글도 대상도 바꾸지 않으므로 등급도 그대로다.
func lowerWordsTx(tx *sql.Tx, cs *changeSet, app bool) error {
	var ids []string
	if app {
		ids = slices.Concat(cs.order, cs.created)
	}
	for _, id := range cs.sources {
		if app || cs.back[id].App {
			ids = append(ids, cs.owners[id])
		}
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
		b, wrote := cs.before[id]
		said := !slices.Contains(cs.created, id) && (!wrote || sameSaying(b, m))
		for _, w := range words {
			switch attached := slices.Contains(cs.sources, w.ID); {
			case attached:
				if keeps, err := cs.keepsTx(tx, w.ID, m, app); err != nil {
					return err
				} else if keeps {
					continue
				}
				src := w.lowered()
				if _, err := tx.Exec(`UPDATE sources SET kind=?, trust=? WHERE id=?`, src.Kind, src.Trust, w.ID); err != nil {
					return err
				}
			case app && !said:
				if _, err := tx.Exec(`DELETE FROM sources WHERE id=?`, w.ID); err != nil {
					return err
				}
				gone := w
				gone.Version, gone.App = b.Version, true
				cs.sourcesGone, cs.lowered = append(cs.sourcesGone, gone), append(cs.lowered, id)
				if err := insertSourceTx(tx, NewID("s-"), id, w.lowered(), w.At); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// keepsTx says whether source src, which the change cs attached to m, may keep the user's grade: it came back together with
// the text it had been taken off. A computer (app false) attaches what it likes; of a source an app had taken off, only the
// title and the body are compared, as a computer may put a memory elsewhere.
func (cs *changeSet) keepsTx(tx *sql.Tx, src string, m Memory, app bool) (bool, error) {
	was, back := cs.back[src]
	if !app && !was.App {
		return true, nil
	}
	if !back {
		return false, nil
	}
	then, ok, err := versionSnapshotTx(tx, m.ID, was.Version)
	if err != nil || !ok {
		return false, err
	}
	if !app {
		return then.Title == m.Title && then.Body == m.Body, nil
	}
	if slices.Contains(cs.expiryReset, m.ID) { // 날이 지난 것을 되살리면 만료일만 새로 잡는다
		then.ExpiresAt = m.ExpiresAt
	}
	return sameSaying(then, m), nil
}

// sameSaying says whether a and b, two readings of one memory, say the same and are shown at the same places for as long.
func sameSaying(a, b Memory) bool {
	return a.Title == b.Title && a.Body == b.Body && a.Kind == b.Kind && a.State == b.State && a.Scope == b.Scope && a.Project == b.Project &&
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
