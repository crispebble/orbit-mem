package memory

// 상시 핵심: 세션 시작에 늘 들어가는 작은 묶음. 승격은 확정과 따로이고,
// 층(user·제품)마다 글자 수 한도가 있다. 한도를 넘는 승격은 자르지 않고 거절한다.

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/place"
)

// Core limits in characters (D2): the user layer and each product layer.
const (
	UserCoreRunes    = 3000
	ProductCoreRunes = 2000
)

// CoreLimit is the limit of the core layer of a stored scope, or 0 when memories of that scope cannot be
// pinned (a repository, product:?).
func CoreLimit(scope string) int {
	switch {
	case scope == ScopeGlobal:
		return UserCoreRunes
	case place.ProductOf(scope) != "":
		return ProductCoreRunes
	}
	return 0
}

// CoreEntry is how a memory goes into the session start: its title and id on one line, its body indented.
func CoreEntry(m Memory) string {
	entry := fmt.Sprintf("- %s (%s)\n", m.Title, m.ID)
	if text := strings.TrimSpace(m.Body); text != "" {
		entry += "  " + strings.ReplaceAll(text, "\n", "\n  ") + "\n"
	}
	return entry
}

// CoreRunes is the length of CoreEntry, what a memory takes of its core layer.
func CoreRunes(m Memory) int { return utf8.RuneCountInString(CoreEntry(m)) }

// CoreUsed is the length of a core layer.
func CoreUsed(core []Memory) int {
	n := 0
	for _, m := range core {
		n += CoreRunes(m)
	}
	return n
}

// Core is the core layer of a stored scope: its confirmed pinned memories, most recently changed first.
func (s *Store) Core(scope string) ([]Memory, error) { return coreTx(s.db, scope) }

func coreTx(q querier, scope string) ([]Memory, error) {
	rows, err := q.Query(`SELECT `+memoryCols+` FROM memories WHERE scope=? AND pinned=1 AND state='current' ORDER BY updated_at DESC, id`, scope)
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
	return out, fillTrust(q, out, `memory_id IN (SELECT id FROM memories WHERE scope=? AND pinned=1 AND state='current')`, scope)
}

// ErrCoreFull is a pin past the limit of its core layer.
var ErrCoreFull = errors.New("core full")

// CoreFullError says which layer is full, how much it holds and what is in it, so the caller merges or
// unpins and pins again.
type CoreFullError struct {
	Layer       string   // 저장 범위(global·product:<이름>)
	Limit, Used int      // 한도와 지금 쓴 글자 수
	Need        int      // 승격하려던 기억의 글자 수
	Items       []Memory // 지금 핵심
}

func (e *CoreFullError) Unwrap() error { return ErrCoreFull }

func (e *CoreFullError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "상시 핵심 한도를 넘어 승격하지 않았습니다: %s 핵심 %s/%s자, 이 기억 %s자. 자르지 않습니다. 핵심을 합치거나 내린(memory_update action=unpin) 뒤 다시 승격하세요.\n지금 %s 핵심:",
		place.AppliesTo(e.Layer), comma(e.Used), comma(e.Limit), comma(e.Need), place.AppliesTo(e.Layer))
	for _, m := range e.Items {
		fmt.Fprintf(&b, "\n- %s · %s (%s자)", m.ID, m.Title, comma(CoreRunes(m)))
	}
	return b.String()
}

// comma writes n with thousands separators (3,000).
func comma(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// pinnable says why m cannot be pinned, or nil.
func pinnable(m Memory) error {
	if CoreLimit(m.Scope) == 0 {
		return i18n.Errorf("memory.err.pin_layer", ErrInvalid, place.AppliesTo(m.Scope))
	}
	if m.State != StateCurrent {
		return i18n.Errorf("memory.err.pin_state", ErrInvalid, m.State)
	}
	// 출처가 믿을 수 없는 것뿐인 기억은 핵심에 오르지 않는다(쓰기 규칙 표의 믿음 칸, D7). 통로 칸은 pin을 부른 쪽이 정하고
	// 여기서는 모든 통로에 같은 믿음 칸만 본다.
	if !writePolicy(ChannelCLI, OpPin, m.Trust).Allowed {
		return fmt.Errorf("%w: %s", ErrUntrusted, m.ID)
	}
	return nil
}

// coreRoomTx checks, in the transaction that writes, that m fits its core layer next to the others.
func coreRoomTx(q querier, m Memory) error {
	core, err := coreTx(q, m.Scope)
	if err != nil {
		return err
	}
	var keep []Memory
	for _, c := range core {
		if c.ID != m.ID {
			keep = append(keep, c)
		}
	}
	limit, used, need := CoreLimit(m.Scope), CoreUsed(keep), CoreRunes(m)
	if used+need > limit {
		sort.SliceStable(keep, func(i, j int) bool { return CoreRunes(keep[i]) > CoreRunes(keep[j]) })
		return &CoreFullError{Layer: m.Scope, Limit: limit, Used: used, Need: need, Items: keep}
	}
	return nil
}

// stillPinned says whether a pinned memory keeps its core place after a change: it must stay a confirmed
// user or product memory and fit its layer (moved, grown, demoted or replaced, it leaves the core).
func stillPinned(q querier, m Memory) bool {
	return pinnable(m) == nil && coreRoomTx(q, m) == nil
}

// Pin puts a confirmed user or product memory into the core of its layer, if it fits (D2). Any writer pins
// without the user's words; words who carries stay on the memory as a quote source.
func (s *Store) Pin(id string, who Who) (Memory, error) {
	m, _, err := s.setPin(id, true, who, true)
	return m, err
}

// Unpin takes a memory out of the core. It stays confirmed and comes through the work recall. Like Pin it
// needs no user's words.
func (s *Store) Unpin(id string, who Who) (Memory, error) {
	m, _, err := s.setPin(id, false, who, true)
	return m, err
}

// SetPin is Pin (on) or Unpin that also gives the change's ledger line ("" when the memory already was so and
// nothing was written).
func (s *Store) SetPin(id string, on bool, who Who) (Memory, string, error) {
	return s.setPin(id, on, who, true)
}

// setPin pins or unpins memory id in one transaction with its ledger line; withWords keeps the user's words who
// carries on it (a writer's own pin, not a core place passed on by a replacement).
func (s *Store) setPin(id string, on bool, who Who, withWords bool) (Memory, string, error) {
	var change string
	err := s.inTx(func(tx *sql.Tx) error { // _txlock=immediate: 검사와 쓰기 사이에 다른 프로세스가 끼지 못한다
		m, err := getTx(tx, id)
		if err != nil || m.Pinned == on {
			return err
		}
		cs := beginChange(tx)
		defer cs.close(tx)
		now := s.nowMs()
		if withWords {
			if err := attachQuoteTx(tx, who, now, id); err != nil {
				return err
			}
		}
		if err := pinTx(tx, &m, on, who, now); err != nil {
			return err
		}
		kind := ChangePin
		if !on {
			kind = ChangeUnpin
		}
		change, err = s.finishChangeTx(tx, cs, Change{Kind: kind}, who)
		return err
	})
	if err != nil {
		return Memory{}, "", err
	}
	m, err := s.Get(id)
	return m, change, err
}

// pinTx pins or unpins m in tx, checking the layer and its limit when pinning.
func pinTx(tx *sql.Tx, m *Memory, on bool, who Who, now int64) error {
	if on {
		if err := pinnable(*m); err != nil {
			return err
		}
		if err := coreRoomTx(tx, *m); err != nil {
			return err
		}
	}
	m.Pinned = on
	m.Version++
	m.UpdatedAt = now
	action, reason := "pin", "상시 핵심으로 승격"
	if !on {
		action, reason = "unpin", "상시 핵심에서 내림"
	}
	if who.actor() != ActorUser {
		reason += " (" + who.actor() + ")"
	}
	return writeTx(tx, *m, action, reason, now)
}

// passSeatPinTx passes the core place of loser, the version a memory had before tx superseded it, on to heir, the
// current memory that stands in its place now, by the rule of every replacement (pinIfFits). It is for the changes
// that settle a place without a changeSet (the schema 8 migration, Import), and gives what their ledger line
// keeps: before, the versions undoing the line puts back (loser, and heir when this call pinned it), and drops,
// the place heir could not take (NotePinDropped). Call it once every memory of the change that leaves the core has
// left it, or the limit counts places that are about to be free.
func (s *Store) passSeatPinTx(tx *sql.Tx, loser Memory, heir string, w Who) (before []Memory, drops []PinDrop, err error) {
	before = []Memory{loser}
	if loser.State != StateCurrent || !loser.Pinned {
		return before, nil, nil
	}
	was, err := getTx(tx, heir)
	if err != nil {
		return nil, nil, err
	}
	if was.Pinned {
		return before, nil, nil
	}
	pinned, reason, err := s.pinIfFits(tx, heir, w)
	if err != nil {
		return nil, nil, err
	}
	if !pinned {
		return before, []PinDrop{{Memory: loser.ID, Heir: heir, Reason: reason}}, nil
	}
	return append(before, was), nil, nil
}

// inheritPin passes the core place of the pinned memories a save superseded to the new value when it fits,
// and says which pinned one left the core when it does not.
func (s *Store) inheritPin(m Memory, superseded []string, who Who) (Memory, string) {
	if m.Pinned {
		return m, ""
	}
	var gone string
	for _, id := range superseded {
		if old, err := s.Get(id); err == nil && old.Pinned {
			gone = id
			break
		}
	}
	if gone == "" {
		return m, ""
	}
	// 사용자의 새 말이 옛 핵심을 대체했으면 새 판이 그 자리를 잇는다: 저장 자체가 근거라 사용자 말을 다시 묻지 않는다.
	if pm, _, err := s.setPin(m.ID, true, who, false); err == nil {
		return pm, ""
	}
	return m, gone
}

// ErrKeepCore refuses a write that would change the core, on a store that keeps it (Store.KeepCore).
var ErrKeepCore = i18n.Err("memory.err.keep_core")

// 핵심을 지키는 저장소(KeepCore)가 지키는 것. 쓰기 트랜잭션의 처음과 끝을 견준다: 무엇을 시켰는지는 보지 않는다.
//   - 핵심 기억의 줄은 한 글자도 바뀌지 않는다: 들고 나는 것, 글, 상태, 범위, 재검토 기간, 태그, 도구, 별칭, 출처, 본 날.
//   - 핵심 기억은 줄이 그대로여도 새 값에 가려지거나(같은 주제의 며칠짜리 기억) 어긋나는 말이 옆에 붙을 수 있다.
//     이런 것은 줄기만 한다.
//   - 다른 기억과의 연결은 memory_links에 있어 견주지 않는다.
//
// 핵심의 id를 먼저 찾아 나머지는 그 id로만 읽는다(ofCore의 ?). 모든 기억을 훑는 질의는 그 하나다: 쓰기 잠금을 쥔 채 두 번씩 돈다.
const ofCore = `(SELECT value FROM json_each(?))`

var coreRows = []string{
	`SELECT * FROM memories WHERE id IN ` + ofCore + ` ORDER BY id`,
	`SELECT * FROM sources WHERE memory_id IN ` + ofCore + ` ORDER BY id`,
	`SELECT * FROM sightings WHERE memory_id IN ` + ofCore + ` ORDER BY memory_id, day`,
	`SELECT * FROM sighting_sessions WHERE memory_id IN ` + ofCore + ` ORDER BY memory_id, session, day`,
}

// keepCore reads the core in tx, at now, and gives the check for the end of the transaction: ErrKeepCore when what the
// computers take from the core is no longer the same.
func keepCore(tx *sql.Tx, now int64) (func() error, error) {
	rows, over, err := coreView(tx, now)
	if err != nil {
		return nil, err
	}
	return func() error {
		nowRows, nowOver, err := coreView(tx, now)
		if err != nil {
			return err
		}
		if !slices.Equal(rows, nowRows) || slices.ContainsFunc(nowOver, func(x string) bool { return !slices.Contains(over, x) }) {
			return ErrKeepCore
		}
		return nil
	}, nil
}

// coreView is the core as q has it: its rows, and what lies over or beside a core memory at the session start (the newer
// value that hides it, the newer values that disagree with it).
func coreView(q querier, now int64) (rows, over []string, err error) {
	var ids string
	if err := q.QueryRow(`SELECT json_group_array(id) FROM memories WHERE pinned=1 AND state='current'`).Scan(&ids); err != nil {
		return nil, nil, err
	}
	for _, query := range coreRows {
		r, err := rowTexts(q, query, ids)
		if err != nil {
			return nil, nil, err
		}
		rows = append(rows, r...)
	}
	heads, err := topicHeadsTx(q, now, `AND (scope, topic) IN (SELECT scope, topic FROM memories WHERE id IN `+ofCore+`)`, ids)
	if err != nil {
		return nil, nil, err
	}
	core, err := q.Query(`SELECT id, scope, project, kind, topic FROM memories WHERE id IN `+ofCore, ids)
	if err != nil {
		return nil, nil, err
	}
	defer core.Close()
	for core.Next() {
		var m Memory
		if err := core.Scan(&m.ID, &m.Scope, &m.Project, &m.Kind, &m.Topic); err != nil {
			return nil, nil, err
		}
		if heads.Superseding(m) != "" {
			over = append(over, m.ID)
		}
	}
	if err := core.Err(); err != nil {
		return nil, nil, err
	}
	beside, err := rowTexts(q, `SELECT o.id, n.id, n.title FROM (`+openConflictQuery+`) f JOIN memories o ON o.id=f.other_id JOIN memories n ON n.id=f.memory_id
		WHERE o.pinned=1`, FlagConflict)
	return rows, append(over, beside...), err
}

// rowTexts gives each row of query as one text that has every column.
func rowTexts(q querier, query string, args ...any) ([]string, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []string
	for rows.Next() {
		values, at := make([]any, len(cols)), make([]any, len(cols))
		for i := range values {
			at[i] = &values[i]
		}
		if err := rows.Scan(at...); err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("%#v", values))
	}
	return out, rows.Err()
}
