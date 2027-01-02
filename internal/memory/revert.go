package memory

// 되돌리기와 모든 경로의 원장 한 줄(「되돌리기」).
//
// 지키는 것(불변식):
//   - 기억을 바꾸는 쓰기 한 번은 트랜잭션 한 번이고, 그 안에서 원장 한 줄을 함께 쓴다(finishChangeTx). 줄을 못 쓰면 쓰기도
//     남지 않는다. 한 줄의 before는 그 변경이 처음 건드리기 직전의 기억 전체(P-1), 만든 기억, 붙인 출처, 이은 연결이다.
//   - 되돌리기는 그 before로 기억을 되돌리는 새 변경이다. 그래서 되돌리기도 원장 한 줄이고 다시 되돌릴 수 있다.
//   - 대상 기억이 그 변경 뒤에 다시 바뀌었으면(내용이 다르면) 아무것도 바꾸지 않고 거절한다(RevertConflict): 되돌리면 뒤의
//     변경을 말없이 지운다. 그 버전은 Restore로 늘 새 버전으로 되살린다. 번호만 다른 것(밀린 글을 이력에 넣었거나, 바꿨다가 도로
//     돌려놓은 것)은 지울 변경이 없어 되돌린다.
//   - 그 변경 뒤에 다른 세션이 근거를 더한 기억도 내용이 그대로여도 거절한다: 둘이 함께 말한 글을 한쪽만 거둘 수 없다. 같은 세션의 다시
//     저장은 세지 않는다(resavesTx). 늦은 되돌리기도 같은 것을 묻고, 거절하는 대신 글을 남기고 알린다.
//   - 늦은 되돌리기(late.go)는 거절하지 않는다. 그 변경을 여기서도 되돌릴 수 있으면 되돌리고, 아니면 되돌린 결과로 고친 것으로
//     적는다(late_revert.go).
//   - 세션 되돌리기는 한 트랜잭션이다: 하나라도 거절되면 아무것도 바뀌지 않는다.
//   - 연결은 판이 없어 거절 대신 차례를 지킨다: 두 기억의 연결은 되돌리지 않은 변경만 차례대로 적용한 상태다(undoLinksTx).
//
// 실패 경로: 트랜잭션 안의 어느 단계든 오류면 Rollback으로 기억·원장·출처·연결이 모두 그 전으로 남는다. 영구 삭제된 기억이 든
// 줄은 되돌릴 수 없다고 분명히 거절한다. 파일 대상 줄(apply_file)은 0.22처럼 해시로 그 뒤 바뀌지 않았는지 본 뒤 기억을 모두 쓰고
// 커밋 전에 파일을 쓴다(트랜잭션 밖 부작용이라 커밋이 실패하면 파일만 옛 내용이 되고, 다시 되돌리면 「이미 옛 내용」으로 보고
// 기억만 마저 되돌린다). 되돌리기·복원이 쓰는 판도 입구 검사(ScreenEntry)를 거친다.
//
// 기록 방법: 쓰기는 모두 writeSeatTx(기억 고침)·insertSourceRowTx(출처)·noteCreatedTx(새 기억)를 거친다. 그 트랜잭션에
// beginChange로 변경 기록부(changeSet)가 붙어 있으면 그 함수들이 바꾸기 전 판을 기록부에 남긴다. 기록부를 *sql.Tx로 찾는 것은
// 함수마다 기록부를 넘기면 자리 맞추기(seat.go)·대체(supersede.go)·pin처럼 깊은 곳의 쓰기를 빠뜨리기 쉬워서다. 기록부가 없는
// 트랜잭션(이전, 들여오기, 옛 제안 경로)은 아무것도 기록되지 않는다.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// Kinds of a change as the ledger keeps them (proposal_kind). The schema 8 migration and the import keep their
// own (ChangeMigrateSeat, ChangeImportSeat); the lines of before schema 8 keep the proposal kinds.
const (
	ChangeSave          = "save"           // 저장(새 기억, 같은 제목 다시 저장)
	ChangeSupersede     = "supersede"      // 지목한 대체(memory_save.supersedes, memory_update supersede)
	ChangeUpdate        = "update"         // 고침
	ChangeRemove        = "remove"         // 치움
	ChangePin           = "pin"            // 상시 핵심에 올림
	ChangeUnpin         = "unpin"          // 상시 핵심에서 내림
	ChangeReviewed      = "reviewed"       // 재검토함
	ChangeRevert        = "revert"         // 되돌리기
	ChangeRestore       = "restore"        // 판으로 복원
	ChangeLearnReport   = "learn_report"   // 정리 에이전트 보고 한 번
	ChangeMapMove       = "map_move"       // 하루 정리의 product:? 옮기기
	ChangeExpire        = "expire"         // 하루 정리의 휘발 만료
	ChangeProductRename = "product_rename" // 제품 이름 바꾸기 전체
	ChangeLink          = "link"           // 연결 잇기
	ChangeUnlink        = "unlink"         // 연결 떼기
)

// NotePinDropped is the notes key of a change after which a memory that was in the core is not any more although
// the change meant to keep it there: a replacement whose new value did not fit the core limit, a restore of a
// pinned version over the limit. Its value is a list of PinDrop.
const NotePinDropped = "pin_dropped"

// NoteExpiryReset is the notes key of a revert or restore that brought back a volatile memory past its end date
// and started its end date again from now; its value is the list of those memory ids.
const NoteExpiryReset = "expiry_reset"

// NoteBehind is the notes key of a change that replaced memories someone had removed after it was made: each stays removed, with the
// memory that stands in its place should the removal not hold (replacedByTx).
const NoteBehind = "behind"

// NoteSaidAgain is the notes key of a change that saved the text a memory had once more with a source that points at nothing, so
// that no source of the memory tells of it: the ids of such memories. Who made the change said that text too.
const NoteSaidAgain = "said_again"

// NoteReviewMoved is the notes key of a change that moved the review date of a memory with a short period without
// writing a version of it (a save of its title and body once more): undoing the change moves the date back.
const NoteReviewMoved = "review_moved"

// PinDrop is one core place a change could not keep: Memory was pinned (or a version of it that was), Heir the
// memory that was to take the place ("" when it is Memory itself), Reason why not (PinReasonCoreFull, ...).
type PinDrop struct {
	Memory string `json:"memory"`
	Heir   string `json:"heir,omitempty"`
	Reason string `json:"reason"`
}

// Reasons a core place could not be kept (pinIfFits).
const (
	PinReasonCoreFull    = "core_full"    // 그 층의 한도를 넘는다
	PinReasonNotPinnable = "not_pinnable" // 그 기억은 핵심에 오를 수 없다(층·상태·믿음)
	PinReasonWeb         = "web"          // 자리를 이을 기억을 웹에서 되살렸다: 웹은 핵심에 올리지 않는다
)

// ErrNotRevertable means a ledger line cannot be undone at all: it names a file but holds no content of it to put
// back.
var ErrNotRevertable = i18n.Err("memory.err.not_revertable")

// GoneSource is a source a change took off, kept whole in its ledger line so that undoing the change puts the
// same row back.
type GoneSource struct {
	ID        string `json:"id"`
	MemoryID  string `json:"memoryId"`
	Kind      string `json:"kind"`
	Ref       string `json:"ref,omitempty"`
	Excerpt   string `json:"excerpt,omitempty"`
	Hash      string `json:"hash,omitempty"`
	At        int64  `json:"at"`
	Trust     string `json:"trust,omitempty"`
	Rechecked bool   `json:"rechecked,omitempty"`
	// Version is the version of the memory whose text the source stood under when it was taken off, 0 on a line that does
	// not say. Lowered is the id of the copy with an AI's grade that took its place (lowerWordsTx), "" when none did.
	Version int    `json:"version,omitempty"`
	Lowered string `json:"lowered,omitempty"`
}

// changeSet is what one change wrote in its transaction, collected as it is written.
type changeSet struct {
	before      map[string]Memory // 처음 건드리기 직전의 판
	order       []string          // before에 든 차례
	created     []string
	sources     []string          // 붙인 출처 id
	owners      map[string]string // 출처 id → 기억 id
	sourcesGone []GoneSource
	back        map[string]GoneSource // 되돌리기가 도로 붙인 출처(id → 떼던 때의 것)
	lowered     []string              // 출처의 등급을 낮춘 기억(lowerWordsTx)
	links       []string              // 이은(또는 다시 살린) 연결 id
	linksGone   []string              // 뗀 연결 id
	linkEnds    []string
	dropped     []PinDrop
	displaced   []string // 되살린 기억에 주제 자리를 내준, 그 줄과 무관한 기억(되돌리기·복원 결과에 실음)
	expiryReset []string // 만료일을 지금부터 새로 잡은 휘발 기억
	moves       []reviewMove
	said        []string          // 가리키는 것이 없는 출처로 같은 글을 다시 저장한 기억(NoteSaidAgain)
	behind      map[string]string // 치워진 채 이 변경에 대체된 기억 → 대신한 기억(NoteBehind)
	seated      []string          // 쓴 쪽에서 이 저장으로 주제의 자리를 얻은 기억(NoteSeated)
	noHeirs     bool              // 핵심 자리를 잇지 않는다(inheritPinsTx). 웹의 되살리기다
	facts       splitFacts        // 갈라진 글에 대해 줄이 스스로 말하지 않는 것(split_facts.go)
}

// reviewMove is a review date a change moved by itself, with no version of the memory (a save of the same title
// once more), from From to To.
type reviewMove struct {
	Memory string `json:"memory"`
	From   int64  `json:"from"`
	To     int64  `json:"to"`
	// Version is the version of the memory the change left, whose text the new date is for. It is set on a move kept
	// in a ledger line.
	Version int `json:"version,omitempty"`
}

// keptMoves are the moves of cs that the states before of its line do not hold, one for each memory: a memory
// whose version the change raised goes back by its before, and a date the change moved back itself did not move.
func (cs *changeSet) keptMoves(q querier) ([]reviewMove, error) {
	var out []reviewMove
	for i, v := range cs.moves {
		if slices.ContainsFunc(cs.moves[:i], func(p reviewMove) bool { return p.Memory == v.Memory }) {
			continue
		}
		for _, later := range cs.moves[i+1:] {
			if later.Memory == v.Memory {
				v.To = later.To
			}
		}
		m, err := getTx(q, v.Memory)
		if errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return nil, err
		}
		if b, noted := cs.before[v.Memory]; (noted && b.Version != m.Version) || m.ReviewAt != v.To || v.From == v.To {
			continue
		}
		v.Version = m.Version
		out = append(out, v)
	}
	return out, nil
}

// movesOf reads notes.review_moved of a ledger line, whatever form JSON gave it back in.
func movesOf(notes map[string]any) ([]reviewMove, error) {
	raw, ok := notes[NoteReviewMoved]
	if !ok {
		return nil, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var out []reviewMove
	return out, json.Unmarshal(b, &out)
}

// noteReviewMoveTx keeps that the change of tx is moving the review date of memory id from from to to.
func noteReviewMoveTx(tx *sql.Tx, id string, from, to int64) {
	if cs := changeOf(tx); cs != nil {
		cs.moves = append(cs.moves, reviewMove{Memory: id, From: from, To: to})
	}
}

// unmoved is m, as read now to be kept as the state before the change, with the review date it had before the
// change moved it.
func (cs *changeSet) unmoved(m Memory) Memory {
	if i := slices.IndexFunc(cs.moves, func(v reviewMove) bool { return v.Memory == m.ID }); i >= 0 {
		m.ReviewAt = cs.moves[i].From
	}
	return m
}

// changeMark is a place in a changeSet to go back to (a SAVEPOINT of the learn report).
type changeMark struct {
	order, created, sources, gone, links, linksGone, ends, dropped, displaced, expiryReset int
	moves, said, seated, settled                                                           int
}

var changeSets sync.Map // *sql.Tx → *changeSet

// beginChange starts collecting the change written in tx. The caller ends it with close.
func beginChange(tx *sql.Tx) *changeSet {
	cs := newChangeSet()
	cs.collect(tx)
	return cs
}

// collect has cs keep what is written in tx from now on, in place of any other.
func (cs *changeSet) collect(tx *sql.Tx) { changeSets.Store(tx, cs) }

func newChangeSet() *changeSet {
	return &changeSet{before: map[string]Memory{}, owners: map[string]string{}, behind: map[string]string{}, back: map[string]GoneSource{}}
}

// mergeInto adds what cs collected to dst, keeping in dst the earliest before of each memory (a memory dst already
// made or kept stays as dst has it).
func (cs *changeSet) mergeInto(dst *changeSet) {
	for _, id := range cs.order {
		if _, ok := dst.before[id]; ok || slices.Contains(dst.created, id) {
			continue
		}
		dst.before[id] = dst.unmoved(cs.before[id])
		dst.order = append(dst.order, id)
	}
	for _, id := range cs.created {
		if !slices.Contains(dst.created, id) {
			dst.created = append(dst.created, id)
		}
	}
	for _, id := range cs.sources {
		dst.sources = append(dst.sources, id)
		dst.owners[id] = cs.owners[id]
	}
	dst.sourcesGone = append(dst.sourcesGone, cs.sourcesGone...)
	dst.links = append(dst.links, cs.links...)
	dst.linksGone = append(dst.linksGone, cs.linksGone...)
	dst.linkEnds = append(dst.linkEnds, cs.linkEnds...)
	dst.dropped = append(dst.dropped, cs.dropped...)
	dst.displaced = append(dst.displaced, cs.displaced...)
	dst.expiryReset = append(dst.expiryReset, cs.expiryReset...)
	dst.moves = append(dst.moves, cs.moves...)
	dst.said = append(dst.said, cs.said...)
	dst.seated = append(dst.seated, cs.seated...)
	maps.Copy(dst.behind, cs.behind)
	dst.facts.ends = append(dst.facts.ends, cs.facts.ends...)
}

func (cs *changeSet) close(tx *sql.Tx) { changeSets.Delete(tx) }

func changeOf(q any) *changeSet {
	tx, ok := q.(*sql.Tx)
	if !ok {
		return nil
	}
	if v, ok := changeSets.Load(tx); ok {
		return v.(*changeSet)
	}
	return nil
}

func (cs *changeSet) mark() changeMark {
	return changeMark{len(cs.order), len(cs.created), len(cs.sources), len(cs.sourcesGone), len(cs.links), len(cs.linksGone), len(cs.linkEnds), len(cs.dropped),
		len(cs.displaced), len(cs.expiryReset), len(cs.moves), len(cs.said), len(cs.seated), len(cs.facts.ends)}
}

// rollbackTo forgets what was collected after m (its writes were rolled back to the matching SAVEPOINT).
func (cs *changeSet) rollbackTo(m changeMark) {
	for _, id := range cs.order[m.order:] {
		delete(cs.before, id)
	}
	for _, id := range cs.sources[m.sources:] {
		delete(cs.owners, id)
	}
	cs.order, cs.created, cs.sources = cs.order[:m.order], cs.created[:m.created], cs.sources[:m.sources]
	cs.sourcesGone, cs.links, cs.linksGone = cs.sourcesGone[:m.gone], cs.links[:m.links], cs.linksGone[:m.linksGone]
	cs.linkEnds, cs.dropped = cs.linkEnds[:m.ends], cs.dropped[:m.dropped]
	cs.displaced, cs.expiryReset, cs.moves = cs.displaced[:m.displaced], cs.expiryReset[:m.expiryReset], cs.moves[:m.moves]
	cs.said, cs.seated = cs.said[:m.said], cs.seated[:m.seated]
	cs.facts.ends = cs.facts.ends[:m.settled]
}

func (cs *changeSet) empty() bool {
	return len(cs.order) == 0 && len(cs.created) == 0 && len(cs.sources) == 0 && len(cs.sourcesGone) == 0 &&
		len(cs.links) == 0 && len(cs.linksGone) == 0 && len(cs.moves) == 0 && len(cs.said) == 0 && len(cs.seated) == 0
}

// sourceOwners are the memories the change attached a source to, or took one off.
func (cs *changeSet) sourceOwners() []string {
	var ids []string
	for _, id := range cs.sources {
		ids = append(ids, cs.owners[id])
	}
	for _, g := range cs.sourcesGone {
		ids = append(ids, g.MemoryID)
	}
	return uniq(ids)
}

// noteBeforeTx keeps memory id as it is in tx before the change of tx first writes it.
func noteBeforeTx(tx *sql.Tx, id string) error {
	cs := changeOf(tx)
	if cs == nil {
		return nil
	}
	if _, ok := cs.before[id]; ok || slices.Contains(cs.created, id) {
		return nil
	}
	m, err := getTx(tx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	cs.before[id] = cs.unmoved(m)
	cs.order = append(cs.order, id)
	return nil
}

// noteCreatedTx keeps that the change of tx made memory id.
func noteCreatedTx(tx *sql.Tx, id string) {
	if cs := changeOf(tx); cs != nil {
		cs.created = append(cs.created, id)
	}
}

// noteSaidTx keeps that the change of tx saved the text memory id has once more, with src: as a source of the memory tells of it
// when src points at something, it does so for one that does not.
func noteSaidTx(tx *sql.Tx, id string, src Source) {
	if cs := changeOf(tx); cs != nil && !src.points() {
		cs.said = append(cs.said, id)
	}
}

// noteSource keeps that the change of q (a transaction) attached source srcID to memory memoryID.
func noteSource(q any, srcID, memoryID string) {
	if cs := changeOf(q); cs != nil {
		cs.sources = append(cs.sources, srcID)
		cs.owners[srcID] = memoryID
	}
}

// inTx runs fn in one write transaction and commits it when fn returns nil (계획 P-10). A guarded store looks at what it is
// not to change here, after everything fn wrote (keepGuarded): whatever way a write came, one that changed it is rolled
// back. A store with a Room asks it there too: what fits is told by what the write left, not by what was there before it.
// It asks instead[0] in the place of Room when that is given (UpdateWith).
func (s *Store) inTx(fn func(tx *sql.Tx) error, instead ...func(used int64) error) error {
	return s.inCheckedTx(func(tx *sql.Tx, check func() error) error {
		if err := fn(tx); err != nil {
			return err
		}
		return check()
	}, instead...)
}

// inCheckedTx is inTx for an fn that says itself when what was asked for is written: check then looks at the guarded
// memories and asks Room (watchTx). What fn writes after it, or without it, is looked at step by step (besideTx).
func (s *Store) inCheckedTx(fn func(tx *sql.Tx, check func() error) error, instead ...func(used int64) error) error {
	tx, err := s.db.Begin() // _txlock=immediate: 읽고 판단하고 쓰는 사이에 다른 쓰기가 끼지 못한다
	if err != nil {
		return err
	}
	defer tx.Rollback()
	check, err := s.watchTx(tx, instead...)
	if err != nil {
		return err
	}
	if err := fn(tx, check); err != nil {
		return err
	}
	if s.commitStep != nil {
		if err := s.commitStep(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// watchTx gives the check of what tx writes from now on: that the guarded memories are as they are now (a guarded store), and
// that there is room for it (Room, or instead[0] in its place).
func (s *Store) watchTx(tx *sql.Tx, instead ...func(used int64) error) (func() error, error) {
	unchanged := func() error { return nil }
	if s.Guarded {
		var err error
		if unchanged, err = keepGuarded(tx, s.recordedAt(s.nowMs())); err != nil {
			return nil, err
		}
	}
	before, err := s.rowsWritten(tx)
	if err != nil {
		return nil, err
	}
	room := s.Room
	if len(instead) > 0 {
		room = instead[0]
	}
	return func() error {
		if err := unchanged(); err != nil {
			return err
		}
		// 아무것도 쓰지 않았으면 묻지 않는다: 이미 이은 연결을 또 잇거나 같은 키의 저장을 다시 보낸 것까지 거절하면, 남아 있는
		// 것을 남지 않았다고 알리게 된다
		if after, err := s.rowsWritten(tx); err != nil || after == before {
			return err
		}
		return fitsOrYield(tx, room)
	}, nil
}

// noRoom is a refusal of Room inside besideTx, told by its type from a failure of the DB (refused) and from the rules of the
// memories (mayPass): the caller of the store gives Room, so its errors have no name here, and it gets them as they are.
type noRoom struct{ error }

// mayPass says whether err, of a late write, is none of the memories' rules but a fault of the DB or a lack of room: the same
// write may pass when it is sent again.
func mayPass(err error) bool {
	_, full := errors.AsType[noRoom](err)
	return full || Fault(err) != nil
}

// besideTx runs fn, one thing a write does beside what was asked for, in the write's transaction. When a rule refuses it
// (refused), it alone is undone and done is false: the write goes on without it. Any other error is one of the whole write.
// Room is asked for it on its own, or instead[0] in its place.
//
// 늦은 쓰기에서는 자리의 거절도 쓰기 전체의 오류다: 그것만 빼고 적으면 보낸 쪽의 결과(Late.Mine)와 어긋나
// 까닭을 알 수 없는 ErrUnseen이 되고, op가 남아 자리가 난 뒤에도 빠진 것을 적을 길이 없다.
func (s *Store) besideTx(tx *sql.Tx, fn func() error, instead ...func(used int64) error) (done bool, err error) {
	if _, err := tx.Exec(`SAVEPOINT beside`); err != nil {
		return false, err
	}
	room := s.Room
	if len(instead) > 0 {
		room = instead[0]
	}
	check, err := s.watchTx(tx, func(used int64) error {
		if err := room(used); err != nil {
			return noRoom{err}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	forget := s.late(tx).mark()
	if err = fn(); err == nil {
		err = check()
	}
	if full, ok := errors.AsType[noRoom](err); ok && s.late(tx) != nil {
		return false, full
	}
	if err != nil && !refused(err) {
		return false, err
	}
	if done = err == nil; !done {
		if _, err := tx.Exec(`ROLLBACK TO beside`); err != nil {
			return false, err
		}
		forget()
	}
	_, err = tx.Exec(`RELEASE beside`)
	return done, err
}

// refused says whether err is a rule of the memories refusing a write (the write policy, the core and its limit, the guarded
// memories, the room), after which the transaction is sound and may go on. Everything else, a failure of the DB or an error
// not known here, is not: a write must not say it is done when a part of it was lost.
func refused(err error) bool {
	if _, ok := errors.AsType[noRoom](err); ok {
		return true
	}
	return slices.ContainsFunc([]error{ErrInvalid, ErrNotFound, ErrNotAllowed, ErrUntrusted, ErrCoreFull, ErrKeepCore, ErrKeepTools, ErrSeatTaken},
		func(rule error) bool { return errors.Is(err, rule) })
}

// rowsWritten counts the rows the connection of tx has written, for a store with a Room. Without one it is always 0.
func (s *Store) rowsWritten(tx *sql.Tx) (n int64, err error) {
	if s.Room != nil {
		err = tx.QueryRow(`SELECT total_changes()`).Scan(&n)
	}
	return n, err
}

// fits asks room, when there is one, whether the DB may be as big as tx leaves it. It is the last thing before a commit.
func fits(tx *sql.Tx, room func(used int64) error) error {
	if room == nil {
		return nil
	}
	used, err := sqlitedb.Used(tx)
	if err != nil {
		return err
	}
	return room(used)
}

// fitsOrYield is fits for a write of memories: when there is no room it has the tool records make some, a batch of them. The
// records an account's calls leave never take the place of its memories. When that is not enough the caller rolls back, and
// the records are there again.
func fitsOrYield(tx *sql.Tx, room func(used int64) error) error {
	refused := fits(tx, room)
	if refused == nil {
		return nil
	}
	deleted, _, err := pruneToolRecordsTx(tx, 1) // 하나는 아직 오지 않은 것이다: 있는 것을 다 비운다
	if err != nil {
		return err
	}
	if deleted == 0 {
		return refused
	}
	return fits(tx, room)
}

// finishChangeTx ends the change cs collected in tx: it passes the core place of each pinned memory the change
// superseded on to the memory that replaced it (inheritPinsTx; of a revert only the ones it put out of their topic
// seat, as the versions it put back say themselves whether they are in the core) and writes ledger line c, filled
// from cs and w (who, by which channel, in which session of which host). It returns the line's id, or "" and writes
// nothing when the change touched nothing (a revert always writes, to mark what it undid) or w says the caller keeps
// the line itself (a proposal's approval, Who.collect: what cs collected goes there instead). Before that it
// takes the user's grade from the text of an app, or one an app brought back (lowerWordsTx).
func (s *Store) finishChangeTx(tx *sql.Tx, cs *changeSet, c Change, w Who) (string, error) {
	replaced := cs.order
	if c.Kind == ChangeRevert {
		replaced = cs.displaced
	}
	if !cs.noHeirs {
		if err := s.inheritPinsTx(tx, cs, replaced, w); err != nil {
			return "", err
		}
	}
	c.Before.App = s.Guarded
	if err := lowerWordsTx(tx, cs, c); err != nil {
		return "", err
	}
	line := changeLine{conn: w.Connection, kind: c.Kind, revertOf: c.RevertOf, created: cs.created}
	for _, id := range cs.order {
		line.before = append(line.before, cs.before[id])
	}
	if w.collect != nil {
		cs.mergeInto(w.collect)
		return "", s.settleSplitsTx(tx, line, splitFacts{})
	}
	if cs.empty() && c.RevertOf == "" {
		return "", nil
	}
	c.Actor, c.Channel, c.Session, c.Host = w.actor(), w.channel(), strings.TrimSpace(w.Session), strings.TrimSpace(w.Host)
	c.Connection = w.Connection
	var diff strings.Builder
	targets := slices.Clone(c.Targets)
	for _, id := range cs.order {
		b := cs.before[id]
		c.Before.Memories = append(c.Before.Memories, b)
		targets = append(targets, id)
		if after, err := getTx(tx, id); err == nil {
			if d := LineDiff(memoryText(b), memoryText(after), 2); strings.TrimSpace(d) != "" {
				fmt.Fprintf(&diff, "기억 %s\n%s", id, d)
			}
		}
	}
	for _, id := range cs.created {
		c.Before.Created = append(c.Before.Created, id)
		targets = append(targets, id)
		if m, err := getTx(tx, id); err == nil {
			fmt.Fprintf(&diff, "새 기억 %s\n%s", id, LineDiff("", memoryText(m), 0))
		}
	}
	for _, id := range cs.sources {
		targets = append(targets, cs.owners[id])
	}
	for _, g := range cs.sourcesGone {
		targets = append(targets, g.MemoryID)
	}
	for _, id := range uniq(cs.lowered) {
		fmt.Fprintf(&diff, "기억 %s의 출처 등급을 사용자에서 AI로 낮춤(앱의 글이거나 앱이 되살림)\n", id)
	}
	targets = append(targets, cs.linkEnds...)
	c.Before.SourceIDs = append(c.Before.SourceIDs, cs.sources...)
	c.Before.SourcesGone = append(c.Before.SourcesGone, cs.sourcesGone...)
	c.Before.Links = append(c.Before.Links, cs.links...)
	c.Before.LinksGone = append(c.Before.LinksGone, cs.linksGone...)
	if len(cs.links)+len(cs.linksGone) > 0 {
		fmt.Fprintf(&diff, "연결 이음 %v, 뗌 %v\n", cs.links, cs.linksGone)
	}
	// 영구 삭제된 기억(대상이 없음)은 대상에서 뺀다: recordChangeTx가 지금 판을 읽는다.
	c.Targets = slices.DeleteFunc(uniq(targets), func(id string) bool { _, err := getTx(tx, id); return err != nil })
	if len(cs.dropped) > 0 {
		if c.Notes == nil {
			c.Notes = map[string]any{}
		}
		c.Notes[NotePinDropped] = cs.dropped
	}
	moves, err := cs.keptMoves(tx)
	if err != nil {
		return "", err
	}
	if len(moves) > 0 {
		if c.Notes == nil {
			c.Notes = map[string]any{}
		}
		c.Notes[NoteReviewMoved] = moves
		for _, v := range moves {
			targets = append(targets, v.Memory)
		}
		c.Targets = slices.DeleteFunc(uniq(targets), func(id string) bool { _, err := getTx(tx, id); return err != nil })
	}
	if len(cs.said) > 0 {
		if c.Notes == nil {
			c.Notes = map[string]any{}
		}
		c.Notes[NoteSaidAgain] = uniq(cs.said)
		c.Targets = uniq(append(c.Targets, cs.said...))
	}
	if len(cs.behind) > 0 {
		if c.Notes == nil {
			c.Notes = map[string]any{}
		}
		c.Notes[NoteBehind] = cs.behind
	}
	if len(cs.seated) > 0 {
		if c.Notes == nil {
			c.Notes = map[string]any{}
		}
		c.Notes[NoteSeated] = uniq(cs.seated)
		c.Targets = uniq(append(c.Targets, cs.seated...))
	}
	if len(cs.expiryReset) > 0 {
		if c.Notes == nil {
			c.Notes = map[string]any{}
		}
		c.Notes[NoteExpiryReset] = cs.expiryReset
	}
	if c.Summary == "" {
		c.Summary = diff.String()
	} else {
		c.Summary = strings.TrimSpace(c.Summary) + "\n" + diff.String()
	}
	id, err := s.recordChangeTx(tx, c)
	if err != nil {
		return "", err
	}
	line.id = id
	return id, s.settleSplitsTx(tx, line, cs.facts)
}

// inheritPinsTx passes, for every memory of ids the change made superseded while it was a current pinned one, its core
// place to the memory at the end of its successors (heirTx: the change may have superseded the successor too) when
// that is current, not pinned and fits (명세 11절 「대체로 생긴 새 기억은 옛 기억의 pin을 잇는다. 한도를 넘으면 pin 없이
// 두고 알린다」). One that does not fit, or that the change itself put away, is kept in cs.dropped.
func (s *Store) inheritPinsTx(tx *sql.Tx, cs *changeSet, ids []string, w Who) error {
	for _, id := range slices.Clone(ids) {
		b := cs.before[id]
		if b.State != StateCurrent || !b.Pinned {
			continue
		}
		cur, err := getTx(tx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return err
		}
		if cur.State != StateSuperseded || cur.SupersededBy == "" {
			continue
		}
		heir, err := heirTx(tx, cur)
		if errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return err
		}
		if heir.State != StateCurrent {
			// 이 변경이 치운 후계면 핵심 자리는 이 변경이 없앤 것이라 남긴다(pinIfFits가 까닭을 준다). 전부터 현재값이 아니던
			// 후계는 이 변경이 잃은 것이 아니다.
			if _, wrote := cs.before[heir.ID]; !wrote && !slices.Contains(cs.created, heir.ID) {
				continue
			}
		} else if heir.Pinned {
			continue
		}
		pinned, reason, err := s.pinIfFits(tx, heir.ID, w)
		if err != nil {
			return err
		}
		if !pinned {
			cs.dropped = append(cs.dropped, PinDrop{Memory: id, Heir: heir.ID, Reason: reason})
		}
	}
	return nil
}

// heirTx is the memory that stands in the place of superseded memory m now: its successor, or the successor's own when
// that was superseded as well, and so on. It is not current when the last one was put away. ErrNotFound when a
// successor was forgotten.
func heirTx(tx *sql.Tx, m Memory) (Memory, error) {
	seen := map[string]bool{}
	for m.State == StateSuperseded && m.SupersededBy != "" && !seen[m.ID] { // seen: 손으로 고친 DB의 고리에서 멈춘다
		seen[m.ID] = true
		next, err := getTx(tx, m.SupersededBy)
		if err != nil {
			return m, err
		}
		m = next
	}
	return m, nil
}

// pinIfFits pins memory id in tx when it can be in the core and fits its layer's limit, and says whether it is
// pinned now; when not, reason says why (PinReasonNotPinnable, PinReasonCoreFull). It never fails for the limit:
// a restore and a replacement go on without the pin (명세 10절 「pin 한도를 넘으면 pin 없이 복원」).
func (s *Store) pinIfFits(tx *sql.Tx, id string, w Who) (bool, string, error) {
	m, err := getTx(tx, id)
	if err != nil {
		return false, "", err
	}
	if m.Pinned {
		return true, "", nil
	}
	if pinnable(m) != nil {
		return false, PinReasonNotPinnable, nil
	}
	if err := coreRoomTx(tx, m); err != nil {
		var full *CoreFullError
		if errors.As(err, &full) {
			return false, PinReasonCoreFull, nil
		}
		return false, "", err
	}
	if err := pinTx(tx, &m, true, w, s.nowMs()); err != nil {
		return false, "", err
	}
	return true, "", nil
}

// RevertResult is what a revert did.
type RevertResult struct {
	// ChangeID is the change the revert is (the last one of a session revert).
	ChangeID string `json:"changeId"`
	// Changes are the change of each reverted line, in the order they were made (a session revert has several).
	Changes []string `json:"changes,omitempty"`
	// Reverted are the lines undone, newest first.
	Reverted []string `json:"reverted"`
	// Changed are the memories the revert wrote.
	Changed []string `json:"changed,omitempty"`
	// Unchanged says that the lines undone had changed nothing here, so neither did the revert.
	Unchanged bool `json:"unchanged,omitempty"`
	// PinDropped are the core places the revert could not give back (the layer is full now).
	PinDropped []PinDrop `json:"pinDropped,omitempty"`
	// Unlinked are the links the revert removed.
	Unlinked []string `json:"unlinked,omitempty"`
	// File is the file the revert wrote back (a line of apply_file), "" for none.
	File string `json:"file,omitempty"`
	// Displaced are the memories put out of their topic seat by a memory the revert brought back: holders that
	// did not change since the reverted line (one that did refuses the revert, RevertConflict).
	Displaced []string `json:"displaced,omitempty"`
	// ExpiryReset are the volatile memories the revert brought back past their end date: their end date starts
	// again from now (their lifespan as it was), so the next daily tidy does not remove them again.
	ExpiryReset []string `json:"expiryReset,omitempty"`
}

// RevertConflict is the refusal of a revert because a memory the change touched changed again after it, or a
// memory made or changed after it holds a topic seat the revert would take back: Now is its version now, Target
// the version the revert would have put back (0 for a memory the change made or a seat holder it would not write;
// restore that version instead), Later the ledger lines that changed it after the change.
type RevertConflict struct {
	Change string   `json:"change"`
	Memory string   `json:"memory"`
	Now    int      `json:"now"`
	Target int      `json:"target"`
	Later  []string `json:"later,omitempty"`
	// Revived says that Change, a change of the session to revert, had been reverted and is in effect only because
	// another session brought it back by Later: once that is reverted, the session revert goes on.
	Revived bool `json:"revived,omitempty"`
	// Confirmed says that Memory still holds what Change left, and that the lines Later, of other sessions, gave it sources of
	// their own since: what it says is theirs too.
	Confirmed bool `json:"confirmed,omitempty"`
	// SameSession says with Confirmed that the lines Later are of the session of Change after all: it said the same again in a way
	// that is no mere save, which only the revert of those takes back.
	SameSession bool `json:"sameSession,omitempty"`
	// Back says that Memory already holds what it held before Change: nothing is left to undo on it.
	Back bool `json:"back,omitempty"`
	// Rest are the changes of the session, newest first, that Revert undoes one after the other in this order as things stand
	// now: each was tried (Store.undoable). Only with Confirmed, and empty for the revert of one change and of chosen ones (RevertChanges).
	Rest []string `json:"rest,omitempty"`
}

// restNamed is how many of RevertConflict.Rest its message names: once those are reverted, the next refusal names the others.
const restNamed = 20

func (c *RevertConflict) Error() string {
	later := strings.Join(c.Later, ", ")
	if c.Revived {
		return i18n.Errorf("memory.err.session_revived", ErrMemoryChanged, c.Change, later).Error()
	}
	if later == "" {
		later = "-"
	}
	if c.Confirmed {
		// 「다시 바뀌었습니다」(ErrMemoryChanged)를 앞에 붙이지 않는다: 근거만 늘었고 글은 그대로다.
		msg := i18n.T("memory.err.revert_confirmed", c.Memory, c.Change, later)
		if c.SameSession {
			msg = i18n.T("memory.err.revert_confirmed_same", c.Memory, c.Change, later)
		}
		if len(c.Rest) > 0 {
			msg += i18n.T("memory.err.revert_confirmed_rest", strings.Join(c.Rest[:min(len(c.Rest), restNamed)], ", "))
		}
		return msg
	}
	return i18n.Errorf("memory.err.revert_conflict", ErrMemoryChanged, c.Change, c.Memory, c.Now, c.Target, later).Error()
}

func (c *RevertConflict) Unwrap() error { return ErrMemoryChanged }

// Revert undoes ledger line changeID for writer who: every memory it changed goes back to its version before (a
// replacement: the old memory current with its core place, the new one superseded by it), the memories it made are
// taken out (removed, or superseded by the one they had replaced), the sources it attached come off, the links it
// made are removed, and what it took off comes back (a link only as far as the changes still in effect say,
// undoLinksTx). The revert is itself a change, so it can be reverted. The write policy decides who may (writePolicy
// OpRevert: the person and the conversation AI, not the cleanup agent nor the daily tidy). It is refused, changing
// nothing, when a memory the change touched changed again since (*RevertConflict), another session gave it a source of its
// own since (*RevertConflict, Confirmed) or one made or changed after it
// holds the topic seat a memory it brings back takes (*RevertConflict naming that memory; an older holder is put
// out and listed in Displaced), when the title or body it would write fails the entry check (*RejectError; a tag or
// an alias that fails is left out), when its file changed since (ErrFileChanged), when it holds a forgotten memory
// (ErrLedgerForgotten) or was reverted already. A line of apply_file writes its file back. A reverted review mark
// takes the review date back; a volatile memory brought back past its end date gets its end date started again from
// now (ExpiryReset). Lines of before schema 8 go the same way.
//
// A late write (Store.Late) may undo one that was applied here and changed nothing, so that the ledger has no line of it: then
// this one changes nothing either.
func (s *Store) Revert(changeID string, who Who) (RevertResult, error) {
	return s.revertChange(changeID, who, "")
}

func (s *Store) revertChange(changeID string, who Who, reason string) (RevertResult, error) {
	return s.revertPlanned(who, reason, func(tx *sql.Tx) (undoPlan, error) {
		p, err := onlyLineTx(tx, changeID)
		if errors.Is(err, ErrInvalid) {
			if did, ok := s.changedNothingTx(tx, changeID); ok {
				return undoPlan{unchanged: &did}, nil
			}
		}
		return p, err
	})
}

// onlyLineTx is the plan that undoes ledger line id alone.
func onlyLineTx(tx *sql.Tx, id string) (undoPlan, error) {
	e, err := ledgerLineTx(tx, id)
	only := []LedgerEntry{e}
	return undoPlan{read: only, set: only, about: only}, err
}

// undoPlan is the lines a revert is about, newest first: read are all it looks at, set those it undoes, revived the changes
// of the session that another one brought back, and about those its writer undid, undone here already or not. session is
// empty for the revert of one change and of chosen ones.
type undoPlan struct {
	read, set, about []LedgerEntry
	revived          []revivedLine
	session          string
	chosen           [][]string   // 사람이 골라 함께 되돌리는 줄(RevertChanges). 한 조각은 모두 되거나 하나도 안 되는 줄들이다
	unchanged        *SaveRequest // 되돌릴 쓰기가 여기서 바꾼 것이 없다(changedNothingTx). 있으면 다른 칸은 비어 있다
}

// several says whether the lines are undone together (RevertSession, RevertChanges): each on what the ones before it left, and
// those with nothing left to undo passed by.
func (p undoPlan) several() bool { return p.session != "" || p.chosen != nil }

// revertPlanned undoes the lines plan finds, in one transaction.
func (s *Store) revertPlanned(who Who, reason string, plan func(tx *sql.Tx) (undoPlan, error)) (RevertResult, error) {
	var res RevertResult
	if _, err := checkWrite(who, OpRevert, ""); err != nil {
		return res, err
	}
	err := s.changeThenTx(func(tx *sql.Tx) error {
		p, err := plan(tx)
		if err != nil {
			return err
		}
		return s.undoPlannedTx(tx, p, who, reason, &res)
	}, func(*sql.Tx) error { return nil }, func(tx *sql.Tx) error {
		p, err := plan(tx)
		if err != nil {
			return err
		}
		return s.revertLateTx(tx, p, who, reason, &res)
	})
	if err != nil {
		return RevertResult{}, err
	}
	if s.Late.again() != nil {
		return s.appliedReverts()
	}
	return res, nil
}

// undoPlannedTx undoes the lines of p, each as one change of its own, or refuses them all. One of several that left nothing here
// any more is passed by; when that is all of them there is nothing to revert.
func (s *Store) undoPlannedTx(tx *sql.Tx, p undoPlan, who Who, reason string, res *RevertResult) error {
	*res = RevertResult{}
	if p.unchanged != nil {
		return nil
	}
	nothing := i18n.Errorf("memory.err.session_nothing", ErrNothingToRevert, p.session)
	if p.chosen != nil {
		nothing = i18n.Errorf("memory.err.nothing_to_revert", ErrNothingToRevert, p.set[0].ID)
	}
	f, err := revertFactsTx(tx, p)
	if err != nil {
		return err
	}
	if l := s.late(tx); l != nil {
		l.run.undoes = p.set
	}
	var left map[string]int
	if !p.several() {
		if err := revertRefusal(p.set[0], f); err != nil {
			return err
		}
	} else {
		s.late(tx).linePerRevert()
		if len(p.set)+len(p.revived) == 0 {
			return nothing
		}
		if err := sessionRefusal(p, f); err != nil {
			if c, ok := errors.AsType[*RevertConflict](err); ok && c.Confirmed && p.chosen == nil {
				if c.Rest, err = s.undoable(tx, p.set, who, reason); err != nil {
					return err
				}
				return c
			}
			return err
		}
		left = map[string]int{}
	}
	set := make([]LedgerEntry, 0, len(p.set))
	for _, e := range p.set {
		e = e.withoutMemories(func(id string) bool { return f.Steps[e.ID][id] == stepBack })
		set = append(set, e)
		for _, id := range writtenMemories(e) {
			if left != nil {
				left[id]++
			}
		}
	}
	for i, e := range set {
		for _, id := range writtenMemories(e) {
			if left != nil {
				left[id]--
			}
		}
		passes := len(e.Before.Memories) < len(p.set[i].Before.Memories)
		if err := s.revertOneTx(tx, e, who, reason, left, passes, res); err != nil {
			return err
		}
	}
	if len(res.Reverted) == 0 {
		return nothing
	}
	if e, ok := p.torn(res.Reverted); ok {
		back := slices.IndexFunc(writtenMemories(e), func(id string) bool { return f.Steps[e.ID][id] == stepBack })
		return f.conflict(e, writtenMemories(e)[back], f.outside(p.read, e, writtenMemories(e)[back]))
	}
	return nil
}

// torn finds a line that was passed by while others that go only together with it (chosen) were undone.
//
// 한 덩어리의 일부만 움직이면 그 덩어리는 다시는 되돌릴 수 없다(ErrMovesTogether). 변경 하나를 되돌릴 때처럼 거절한다.
func (p undoPlan) torn(undone []string) (LedgerEntry, bool) {
	for _, whole := range p.chosen {
		passed := slices.DeleteFunc(slices.Clone(whole), func(id string) bool { return slices.Contains(undone, id) })
		if len(passed) > 0 && len(passed) < len(whole) {
			i := slices.IndexFunc(p.set, func(e LedgerEntry) bool { return e.ID == passed[0] })
			return p.set[i], true
		}
	}
	return LedgerEntry{}, false
}

// RevertSession undoes every change made in session, newest first, in one transaction: when any of them cannot
// be undone (a memory changed again or confirmed by another session, a forgotten memory) nothing is changed and the
// refusal names it. A session holding a file line is refused too (ErrNotRevertable): a file written is not taken
// back by the database rollback, so revert its changes one by one. A change of the session and the revert of it
// cancel out and are left as they are, whichever session made the revert; one the session reverted and then brought
// back (by reverting the revert) is undone, and one another session brought back is a later change of that session,
// so the session revert is refused. A change whose memories all hold again what they held before it has nothing left to
// undo: it is passed by and is not in Reverted.
//
// A late write (Store.Late) undoes only the lines its writer undid (Late.Undone): those of them that are not here are left out,
// and when none is there is nothing to revert (ErrNothingToRevert).
func (s *Store) RevertSession(session string, who Who) (RevertResult, error) {
	session = strings.TrimSpace(session)
	nothing := i18n.Errorf("memory.err.session_nothing", ErrNothingToRevert, session)
	if session == "" {
		return RevertResult{}, nothing
	}
	return s.revertPlanned(who, "세션 "+session+" 되돌림", func(tx *sql.Tx) (undoPlan, error) {
		read, err := sessionChainsTx(tx, session)
		if err == nil && len(read) == 0 {
			err = nothing
		}
		p := undoPlan{read: read, about: read, session: session}
		p.set, p.revived = sessionLines(read, session)
		if l := s.late(tx); l != nil && !l.First && len(l.Undone) > 0 {
			other := func(e LedgerEntry) bool { return !slices.Contains(l.Undone, e.ID) }
			p.about = slices.DeleteFunc(slices.Clone(read), other)
			p.set = slices.DeleteFunc(p.set, other)
			p.revived = slices.DeleteFunc(p.revived, func(r revivedLine) bool { return other(r.change) })
			if err == nil && len(p.about) == 0 {
				err = nothing
			}
		}
		return p, err
	})
}

// revertOneTx undoes line e in tx as one change of its own and adds it to res. left is, of each memory, how many
// more lines the same session revert will undo on it after e (nil for a revert of one line): see undoSeatTx. passes says that
// memories of the line were left out of e as there is nothing to undo on them: when the rest leaves nothing either, the line is
// not one that was undone.
func (s *Store) revertOneTx(tx *sql.Tx, e LedgerEntry, who Who, reason string, left map[string]int, passes bool, res *RevertResult) error {
	cs := beginChange(tx)
	defer cs.close(tx)
	// 파일 줄: 그 뒤 파일이 바뀌었는지는 기억을 쓰기 전에 본다(바뀌었으면 아무것도 쓰지 않는다).
	var file *fileUndo
	if f := e.Before.File; f != nil {
		if !s.LocalFiles {
			return ErrNoLocalFiles
		}
		var err error
		if file, err = planFileUndo(tx, e); err != nil {
			return err
		}
	}
	changed, err := s.undoTx(tx, cs, e, reason, left)
	if err != nil {
		return err
	}
	if passes && file == nil && cs.empty() {
		return nil
	}
	c := undoChange(e, reason)
	if file != nil {
		// 파일은 기억을 모두 쓴 뒤, 커밋 전에 쓴다(0.22와 같은 순서): 쓰고 나서 커밋이 실패하면 다음 되돌리기가 「이미 옛
		// 내용」으로 보고 기억만 마저 되돌린다. 이 되돌리기를 되돌릴 때 쓸 내용은 쓰기 전 내용이다.
		if c.Before.File, err = file.apply(); err != nil {
			return err
		}
		if c.Before.File == nil {
			c.TargetKind = FileTarget(e.Before.File.Path) // 파일 줄이지만 되돌릴 내용이 없다: 다시 되돌리면 ErrNotRevertable
		}
		res.File = e.Before.File.Path
	}
	id, err := s.finishChangeTx(tx, cs, c, who)
	if err != nil {
		return err
	}
	res.add(id, e.ID, changed, cs)
	return nil
}

// undoChange is the change that undoes line e.
func undoChange(e LedgerEntry, reason string) Change {
	c := Change{Kind: ChangeRevert, RevertOf: e.ID, Basis: strings.TrimSpace(revertReasonHead + e.ID + " (" + e.ProposalKind + ")\n" + ClipRunes(MaskSecrets(reason), 300))}
	// 활동 줄: 되돌림은 그 줄이 넣은 활동 줄을 뺐고 뺀 줄을 다시 넣었다. 이 되돌림을 되돌릴 때 반대로 한다(S4-8).
	c.Before.Activity, c.Before.ActivityGone = e.Before.ActivityGone, e.Before.Activity
	return c
}

// add adds change id, the undo of line undone ("" when that was undone before), which wrote changed and cs.
func (r *RevertResult) add(id, undone string, changed []string, cs *changeSet) {
	r.Unchanged = (r.Unchanged || len(r.Changes) == 0) && cs.empty() && r.File == ""
	if id != "" {
		r.ChangeID = id
		r.Changes = append(r.Changes, id)
	}
	if undone != "" {
		r.Reverted = append(r.Reverted, undone)
	}
	r.Changed = uniq(append(r.Changed, changed...))
	r.PinDropped = append(r.PinDropped, cs.dropped...)
	r.Unlinked = append(r.Unlinked, cs.linksGone...)
	r.Displaced = append(r.Displaced, cs.displaced...)
	r.ExpiryReset = append(r.ExpiryReset, cs.expiryReset...)
}

// undoTx writes, in tx, the undo of line e: the memories it made first (so they leave their topic seat and core
// place), then the memories it changed back to their before: those that were not current first, then those that were
// not in the core, then those that were. It gives the memories it wrote. left is that of revertOneTx. The sources are put right
// before the memories, as their trust says which topic seat and core place a memory can have.
func (s *Store) undoTx(tx *sql.Tx, cs *changeSet, e LedgerEntry, reason string, left map[string]int) ([]string, error) {
	now := s.nowMs()
	why := revertReasonHead + e.ID
	snaps := e.Before.Memories
	inSnaps := func(id string) bool { return slices.ContainsFunc(snaps, func(m Memory) bool { return m.ID == id }) }
	took, err := takeSourcesTx(tx, cs, e.Before)
	if err != nil {
		return nil, err
	}
	var changed []string
	demote := map[string]string{} // 만든 기억 → 그것이 대체했던 기억("" = 치움)
	var order []string
	for _, id := range e.Before.Created {
		if !inSnaps(id) && !slices.Contains(order, id) {
			order = append(order, id)
			demote[id] = ""
		}
	}
	// 이전 전 자동 대체 줄: 새 기억은 제안의 payload에만 있다(undoAutoReplaceTx의 옛 규칙).
	if newID, oldID, err := legacyReplacedTx(tx, e); err != nil {
		return nil, err
	} else if newID != "" && !inSnaps(newID) && !slices.Contains(order, newID) {
		order = append(order, newID)
		demote[newID] = oldID
	}
	for _, id := range order {
		for _, snap := range snaps {
			if snap.State != StateCurrent {
				continue
			}
			if cur, err := getTx(tx, snap.ID); err == nil && cur.State == StateSuperseded && cur.SupersededBy == id {
				demote[id] = snap.ID
			}
		}
	}
	for _, id := range order {
		m, err := getTx(tx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return nil, err
		}
		if m.State != StateCurrent && demote[id] == "" {
			continue // 이전 전 대체 줄의 새 기억이 이미 현재값이 아니다
		}
		if by := demote[id]; by != "" {
			m.State, m.SupersededBy, m.StaleReason = StateSuperseded, by, why
		} else {
			m.State, m.SupersededBy, m.StaleReason = StateRemoved, "", why
		}
		m.Pinned = false
		m.Version++
		m.UpdatedAt = max(now, m.UpdatedAt)
		if err := writeTx(tx, m, actionUndo, why, now); err != nil {
			return nil, err
		}
		changed = append(changed, id)
	}
	// 자리를 내놓는 기억을 먼저 쓴다. 현재값이 아닌 쪽으로 돌아가는 기억은 주제 자리와 핵심 한도를 비우고, pin 없이 돌아가는
	// 현재값(핵심 자리를 이었던 기억)은 핵심 한도를 비운다. 핵심이던 기억을 끝에 쓰므로 한도에 걸리지 않고, 이은 기억과 주제
	// 자리가 같아도(이전·들여오기의 조정) 나중에 쓴 옛 기억이 자리를 얻는다.
	undoRank := func(m Memory) int {
		switch {
		case m.State != StateCurrent:
			return 0
		case !m.Pinned:
			return 1
		}
		return 2
	}
	sorted := slices.Clone(snaps)
	slices.SortStableFunc(sorted, func(a, b Memory) int { return undoRank(a) - undoRank(b) })
	// 원장 before의 글도 밖에서 들어온 글로 보고, 제목이나 본문이 하나라도 입구 검사에 걸리면 아무것도 쓰지 않는다(검토 7).
	for i, snap := range sorted {
		if unchangedBy(e, snap) {
			continue // 쓰지 않는 판은 검사하지 않는다
		}
		var err error
		if sorted[i], err = screenSnapshot(snap); err != nil {
			return nil, fmt.Errorf("%w (%s %s)", err, snap.ID, e.ID)
		}
	}
	written := writtenMemories(e)
	// displaces checks the memories the undo put out of their topic seat, and keeps them for the answer: one changed since the
	// line may not go.
	displaces := func(displaced []Displaced) error {
		for _, d := range displaced {
			if slices.Contains(written, d.Before.ID) {
				continue // 그 줄의 기억끼리 자리를 되돌린다
			}
			since, err := changedSinceTx(tx, e, d.Before)
			if err != nil {
				return err
			}
			if since {
				later, err := laterLinesTx(tx, e.ID, d.Before.ID)
				if err != nil {
					return err
				}
				return &RevertConflict{Change: e.ID, Memory: d.Before.ID, Now: d.Before.Version, Later: later}
			}
			cs.displaced = append(cs.displaced, d.Before.ID)
		}
		return nil
	}
	for _, snap := range sorted {
		if unchangedBy(e, snap) {
			continue // 그 변경이 쓰지 않은 기억(대체의 대신하는 쪽 같은 것): 되돌릴 것이 없다
		}
		cur, err := getTx(tx, snap.ID)
		if err != nil {
			return nil, err
		}
		m := cur
		m.Kind, m.Scope, m.Project, m.State = snap.Kind, snap.Scope, snap.Project, snap.State
		m.Title, m.Body, m.Tags = snap.Title, snap.Body, snap.Tags
		m.SupersededBy, m.StaleReason = snap.SupersededBy, snap.StaleReason
		m.Topic, m.Pinned, m.Tools, m.Aliases = snap.Topic, snap.Pinned, snap.Tools, snap.Aliases
		m.Retention, m.ReviewDays, m.ExpiresAt, m.ReviewAt = snap.Retention, snap.ReviewDays, snap.ExpiresAt, snap.ReviewAt
		if m.Tags == nil {
			m.Tags = []string{}
		}
		if at, ok := freshExpiry(m, now); ok {
			m.ExpiresAt = at
			cs.expiryReset = append(cs.expiryReset, m.ID)
		}
		if m.hasShortPeriod() {
			// 이전 상태의 날을 준 저장을 그 사이에 되돌렸으면, 그 날을 되살리지 않는다.
			if m.ReviewAt, err = settledReviewTx(tx, m, e.ID); err != nil {
				return nil, err
			}
		}
		// 번호가 다른데 되돌리는 것은 그 뒤에 내용 아닌 것이 바뀐 것이다: 확인이면 지운 것이 되지 않게 둔다.
		if after, ok := e.Before.After[snap.ID]; s.late(tx) != nil || ok && after != cur.Version {
			if m.ReviewAt, err = undoneReviewTx(tx, e, cur, m); err != nil {
				return nil, err
			}
		}
		if cur.State == StateRemoved && m.State == StateCurrent { // 치움보다 먼저 한 대체가 늦게 와 있다
			if by, err := replacedByTx(tx, cur, []LedgerEntry{e}); err != nil {
				return nil, err
			} else if by != "" {
				heir, err := getTx(tx, by)
				if err != nil {
					return nil, err
				}
				m.State, m.SupersededBy, m.StaleReason, m.Pinned = StateSuperseded, by, seatReason+heir.Title, false
			}
		}
		m.Version++
		m.UpdatedAt = max(now, m.UpdatedAt)
		displaced, err := undoSeatTx(tx, m, why, now, left)
		if err != nil {
			return nil, err
		}
		if err := displaces(displaced); err != nil {
			return nil, err
		}
		if snap.Pinned && snap.State == StateCurrent && left[m.ID] == 0 {
			if got, err := getTx(tx, m.ID); err == nil && !got.Pinned {
				cs.dropped = append(cs.dropped, PinDrop{Memory: m.ID, Reason: PinReasonCoreFull})
			}
		}
		changed = append(changed, m.ID)
	}
	moved, err := undoMovesTx(tx, cs, e)
	if err != nil {
		return nil, err
	}
	changed = append(changed, moved...)
	if err := putSourcesBackTx(tx, cs, Change{Kind: ChangeRevert, RevertOf: e.ID, Before: LedgerBefore{App: s.Guarded}}, e.Before, took); err != nil {
		return nil, err
	}
	// 이 줄이 쓰지 않은 기억도 출처가 바뀌면 자리를 얻거나 놓는다.
	for _, id := range cs.sourceOwners() {
		if left[id] > 0 {
			continue // 세션 되돌리기가 이 기억을 또 쓴다
		}
		if moves, err := outOfStepTx(tx, id); err != nil {
			return nil, err
		} else if !moves {
			continue
		}
		displaced, err := settleSeatTx(tx, id, now)
		if err == nil {
			err = displaces(displaced)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := undoLinksTx(tx, e, why, now); err != nil {
		return nil, err
	}
	return changed, undoActivityTx(tx, e)
}

// undoActivityTx puts the activity rows right as line e is undone: the row of a moved journal goes with the memory, and one
// taken out comes back (S4-8).
func undoActivityTx(tx *sql.Tx, e LedgerEntry) error {
	if e.Before.Activity != "" {
		host, session, _ := strings.Cut(e.Before.Activity, "\x00")
		if _, err := tx.Exec(`DELETE FROM activity WHERE host=? AND session=?`, host, session); err != nil {
			return err
		}
	}
	if e.Before.ActivityGone != "" {
		for _, snap := range e.Before.Memories {
			if m, err := getTx(tx, snap.ID); err == nil && m.Kind == KindJournal && JournalHost+"\x00"+JournalSession(m.ID) == e.Before.ActivityGone {
				if err := insertJournalActivity(tx, m); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// undoMovesTx sets the review dates that the change line e undoes, or brings back, had moved without a version
// (NoteReviewMoved), and gives their memories. The move is kept in cs, for the states before of its line.
func undoMovesTx(tx *sql.Tx, cs *changeSet, e LedgerEntry) ([]string, error) {
	root := e
	for seen := map[string]bool{}; root.RevertOf != "" && !seen[root.ID]; { // seen: 손으로 고친 DB의 고리에서 멈춘다
		seen[root.ID] = true
		var err error
		if root, err = ledgerLineTx(tx, root.RevertOf); err != nil {
			return nil, err
		}
	}
	moves, err := movesOf(root.Notes)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, v := range moves {
		m, err := getTx(tx, v.Memory)
		if errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return nil, err
		}
		at, err := settledReviewTx(tx, m, e.ID)
		if err != nil {
			return nil, err
		}
		if at == m.ReviewAt {
			continue
		}
		cs.moves = append(cs.moves, reviewMove{Memory: m.ID, From: m.ReviewAt, To: at})
		if _, err := tx.Exec(`UPDATE memories SET review_at=? WHERE id=?`, at, m.ID); err != nil {
			return nil, err
		}
		if err := syncIndexTx(tx, m.ID); err != nil {
			return nil, err
		}
		out = append(out, m.ID)
	}
	return out, nil
}

// settledReviewTx is what the review date of m comes to with the changes that stand now: a date given by a change that
// is undone goes back to the one before it, and the newest standing change that left the text m has and moved its
// date still counts. A later date no change gave stays. So the order of undoing, the versions written in between and
// the undo of an undo do not matter, and nothing confirms a text but the one it left. undoing is the line being
// undone now.
func settledReviewTx(tx *sql.Tx, m Memory, undoing string) (int64, error) {
	id := `%"` + m.ID + `"%`
	lines, err := ledgerLinesTx(tx, `revert_of='' AND (before LIKE ? OR notes LIKE ?)`, id, id)
	if err != nil {
		return 0, err
	}
	undone := map[int64]int64{} // 되돌린 변경이 준 날 → 그 앞의 날
	var standing int64          // 지금 글을 남긴 살아 있는 변경 가운데 마지막 것이 준 날. 주기를 줄인 변경이면 앞의 것보다 이르다
	for _, l := range lines {
		v, left, ok, err := reviewMoveOfTx(tx, l, m.ID)
		if err != nil {
			return 0, err
		}
		if !ok {
			continue
		}
		n, err := revertsOfTx(tx, l.ID, undoing)
		if err != nil {
			return 0, err
		}
		if n%2 == 1 {
			undone[v.To] = v.From
		} else if standing == 0 && left.Title == m.Title && left.Body == m.Body {
			standing = v.To
		}
	}
	at := m.ReviewAt
	for range undone {
		from, ok := undone[at]
		if !ok {
			break
		}
		at = from
	}
	return max(at, standing), nil
}

// reviewMoveOfTx is how line e moved the review date of memory id, with a version of it or without one, and the
// version the line left; ok is false when it did not move it.
func reviewMoveOfTx(tx *sql.Tx, e LedgerEntry, id string) (v reviewMove, left Memory, ok bool, err error) {
	moves, err := movesOf(e.Notes)
	if err != nil {
		return v, left, false, err
	}
	if i := slices.IndexFunc(moves, func(v reviewMove) bool { return v.Memory == id }); i >= 0 {
		v = moves[i]
		left, ok, err = versionSnapshotTx(tx, id, v.Version)
		return v, left, ok, err
	}
	i := slices.IndexFunc(e.Before.Memories, func(m Memory) bool { return m.ID == id })
	if i < 0 {
		return v, left, false, nil
	}
	b := e.Before.Memories[i]
	after, ok := e.Before.After[id]
	if !ok {
		after = b.Version + 1 // 바꾼 뒤의 판을 적지 않은 옛 줄
	} else if after == b.Version {
		return v, left, false, nil
	}
	left, ok, err = versionSnapshotTx(tx, id, after)
	return reviewMove{Memory: id, From: b.ReviewAt, To: left.ReviewAt, Version: left.Version}, left, ok && left.ReviewAt != b.ReviewAt, err
}

// revertsOfTx counts the reverts that follow each other from ledger line id on, the one of undoing (being written
// now) included: odd means that the line is undone.
func revertsOfTx(tx *sql.Tx, id, undoing string) (int, error) {
	var n int
	err := tx.QueryRow(`WITH RECURSIVE chain(id) AS (VALUES(?) UNION SELECT l.reverted_by FROM ledger l JOIN chain c ON l.id=c.id WHERE l.reverted_by<>'')
		SELECT COUNT(*)-1+SUM(id=?) FROM chain`, id, undoing).Scan(&n)
	return n, err
}

// undoneBeforeTx says whether ledger line id was undone right before line until (is now, when that is empty).
func undoneBeforeTx(q querier, id, until string) (bool, error) {
	var n int
	err := q.QueryRow(`WITH RECURSIVE chain(id) AS (VALUES(?) UNION SELECT l.reverted_by FROM ledger l JOIN chain c ON l.id=c.id WHERE l.reverted_by<>'')
		SELECT COUNT(*)-1 FROM chain c JOIN ledger l ON l.id=c.id WHERE ?='' OR l.rowid < (SELECT rowid FROM ledger WHERE id=?)`, id, until, until).Scan(&n)
	return n%2 == 1, err
}

// takeSourcesTx takes off the sources b attached (keeping each whole in cs, for the undo of this undo) and puts back those b
// took off that are in no pair. It comes before the undo writes the memories, and putSourcesBackTx after: which one of a pair
// comes back depends on what the memory says then. took gives for each source b attached the place in cs.sourcesGone of what
// was taken off for it.
//
// 앱의 글이 되었거나 앱이 되살린 기억에서는 붙인 출처 대신 등급을 낮춘 사본이 서 있을 수 있다(lowerWordsTx). 둘은 한 출처의 두
// 모습이다. 그래서 떼는 것은 둘 가운데 서 있는 쪽이고, 도로 붙이는 것은 지금 글에 맞는 쪽이다. 하나를 다른 하나로 바꾼 줄을 되돌릴 때,
// 그 줄이 세운 것을 그 사이에 누가 거두었으면 도로 붙이지 않는다: 거둔 출처가 다른 변경을 되돌린다고 살아나면 안 된다.
func takeSourcesTx(tx *sql.Tx, cs *changeSet, b LedgerBefore) (took map[string]int, err error) {
	took = map[string]int{}
	for _, id := range b.SourceIDs {
		g, ok, err := standingTx(tx, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if g.Version, err = cs.versionBeforeTx(tx, g.MemoryID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM sources WHERE id=?`, g.ID); err != nil {
			return nil, err
		}
		took[id] = len(cs.sourcesGone)
		cs.sourcesGone = append(cs.sourcesGone, g)
	}
	for _, g := range b.SourcesGone {
		if pairs, err := loweredPairsTx(tx, g.ID); err != nil {
			return nil, err
		} else if len(pairs) > 0 {
			continue
		}
		if err := cs.putBackTx(tx, g); err != nil {
			return nil, err
		}
	}
	return took, nil
}

// putSourcesBackTx puts back the sources b took off that are still missing after takeSourcesTx. c is the undo being written.
func putSourcesBackTx(tx *sql.Tx, cs *changeSet, c Change, b LedgerBefore, took map[string]int) error {
	for _, g := range b.SourcesGone {
		m, err := getTx(tx, g.MemoryID)
		if err != nil {
			continue // 기억이 영구 삭제됐다
		}
		pairs, err := loweredPairsTx(tx, g.ID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(pairs, func(p GoneSource) bool { return slices.Contains(b.SourceIDs, p.other(g.ID)) }) {
			i := slices.IndexFunc(pairs, func(p GoneSource) bool { _, ok := took[p.other(g.ID)]; return ok })
			if i < 0 {
				continue
			}
			if p := pairs[i]; g.ID == p.Lowered {
				cs.sourcesGone[took[p.ID]].Lowered = g.ID
			}
		} else if g, err = cs.unloweredTx(tx, c, g, pairs, m); err != nil {
			return err
		}
		if err := cs.putBackTx(tx, g); err != nil {
			return err
		}
	}
	return nil
}

// putBackTx attaches the source g, which was taken off, to its memory again, unless it is there or the memory is gone.
func (cs *changeSet) putBackTx(tx *sql.Tx, g GoneSource) error {
	if _, err := getTx(tx, g.MemoryID); missing(err) {
		return nil
	}
	attached, err := reattachTx(tx, g)
	if attached {
		noteSource(tx, g.ID, g.MemoryID)
		cs.back[g.ID] = g
	}
	return err
}

// reattachTx writes the source g as it was, and says whether it was not there.
func reattachTx(tx *sql.Tx, g GoneSource) (bool, error) {
	rechecked := 0
	if g.Rechecked {
		rechecked = 1
	}
	res, err := tx.Exec(`INSERT OR IGNORE INTO sources(id,memory_id,kind,ref,excerpt,hash,at,trust,rechecked) VALUES(?,?,?,?,?,?,?,?,?)`,
		g.ID, g.MemoryID, g.Kind, g.Ref, g.Excerpt, g.Hash, g.At, g.Trust, rechecked)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// unloweredTx is what comes back to m for source g: the user's own that g is a copy of (pairs), when m says again what it
// said under that one and does not hold only by an app's word (claimedTx), else g.
func (cs *changeSet) unloweredTx(tx *sql.Tx, c Change, g GoneSource, pairs []GoneSource, m Memory) (GoneSource, error) {
	for _, p := range pairs {
		if p.Lowered != g.ID {
			continue
		}
		then, ok, err := versionSnapshotTx(tx, m.ID, p.Version)
		if err != nil {
			return g, err
		} else if !ok || !sameSaying(then, m) {
			continue
		}
		if claimed, err := cs.claimedTx(tx, c, m, p.Version); err != nil {
			return g, err
		} else if !claimed {
			return p, nil
		}
	}
	return g, nil
}

// other is the id of the other one of the pair g and its copy (Lowered) that source id is one of.
func (g GoneSource) other(id string) string {
	if id == g.ID {
		return g.Lowered
	}
	return g.ID
}

// standingTx is source id as it is, or the one that stands for it (loweredPairsTx); ok is false when neither is there.
func standingTx(tx *sql.Tx, id string) (g GoneSource, ok bool, err error) {
	read := func(id string) (bool, error) {
		err := tx.QueryRow(`SELECT id,memory_id,kind,ref,excerpt,hash,at,trust,rechecked FROM sources WHERE id=?`, id).
			Scan(&g.ID, &g.MemoryID, &g.Kind, &g.Ref, &g.Excerpt, &g.Hash, &g.At, &g.Trust, &g.Rechecked)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	}
	if ok, err = read(id); ok || err != nil {
		return g, ok, err
	}
	pairs, err := loweredPairsTx(tx, id)
	for i := 0; i < len(pairs) && !ok && err == nil; i++ {
		ok, err = read(pairs[i].other(id))
	}
	return g, ok, err
}

// loweredPairsTx are the sources of the user's own words that a copy with an AI's grade took the place of (Lowered), of
// the pairs that source id is one of, the newest first.
func loweredPairsTx(tx *sql.Tx, id string) ([]GoneSource, error) {
	lines, err := ledgerLinesTx(tx, `before LIKE '%"lowered":%' AND before LIKE ?`, `%"`+id+`"%`)
	if err != nil {
		return nil, err
	}
	var out []GoneSource
	for _, e := range lines {
		for _, g := range e.Before.SourcesGone {
			if g.Lowered != "" && (g.ID == id || g.Lowered == id) {
				out = append(out, g)
			}
		}
	}
	return out, nil
}

// versionBeforeTx is the version memory id had before the change of cs.
func (cs *changeSet) versionBeforeTx(tx *sql.Tx, id string) (int, error) {
	if b, ok := cs.before[id]; ok {
		return b.Version, nil
	}
	m, err := getTx(tx, id)
	if errors.Is(err, ErrNotFound) {
		return 0, nil
	}
	return m.Version, err
}

// undoSeatTx writes m, a version an undo puts back, as writeSeatTx does, but in a session revert no memory loses its
// topic seat to one that only passes through it. left (revertOneTx) says which memories the session revert will write
// again: when m or the memory in its seat is one of them, the seat is for the other, and the one to be written again
// has none until then. Two memories can meet so only on the way, not at the end: because the session had reverted one
// of its changes before, or because another session took a seat this one had left.
func undoSeatTx(tx *sql.Tx, m Memory, why string, now int64, left map[string]int) ([]Displaced, error) {
	seat, holder := seatOf(m, m.Trust), ""
	if seat != "" && len(left) > 0 {
		var err error
		if holder, err = seatHolderTx(tx, seat, m.ID); err != nil {
			return nil, err
		}
	}
	if holder == "" || left[m.ID]+left[holder] == 0 {
		return writeSeatTx(tx, m, actionUndo, why, now)
	}
	if err := setSeatTx(tx, holder, ""); err != nil {
		return nil, err
	}
	displaced, err := writeSeatTx(tx, m, actionUndo, why, now)
	if err != nil || left[m.ID] == 0 {
		return displaced, err
	}
	if err := setSeatTx(tx, m.ID, ""); err != nil {
		return nil, err
	}
	return displaced, setSeatTx(tx, holder, seat)
}

// linksMade are the links b made (the one of a line of before schema 8 too).
func linksMade(b LedgerBefore) []string {
	if b.Link != "" {
		return uniq(append(slices.Clone(b.Links), b.Link))
	}
	return b.Links
}

// undoLinksTx puts the links right that the change behind line e made or removed, as e is undone (the change is e, or
// the one a revert e goes back to): each pair of memories is linked as the changes still in effect leave it, one after
// another as if the undone ones had never been made (linkLeft). So the order of the undos does not matter, and what
// another writer linked or unlinked later stays.
func undoLinksTx(tx *sql.Tx, e LedgerEntry, why string, now int64) error {
	first := e
	for seen := map[string]bool{}; first.RevertOf != "" && !seen[first.ID]; { // seen: 손으로 고친 DB의 고리에서 멈춘다
		seen[first.ID] = true
		var err error
		if first, err = ledgerLineTx(tx, first.RevertOf); err != nil {
			return err
		}
	}
	settled := map[string]bool{}
	for _, id := range slices.Concat(linksMade(first.Before), first.Before.LinksGone) {
		if settled[id] {
			continue
		}
		var a, z, live string
		var on Link       // 지금 이어진 것
		var pair []string // 그 두 기억 사이에 있었던 연결 모두
		rows, err := tx.Query(`SELECT id, a, b, kind, removed_at=0 FROM memory_links WHERE (a,b,kind)=(SELECT a,b,kind FROM memory_links WHERE id=?)`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var l Link
			var linked bool
			if err := rows.Scan(&l.ID, &l.A, &l.B, &l.Kind, &linked); err != nil {
				rows.Close()
				return err
			}
			a, z = l.A, l.B
			if pair, settled[l.ID] = append(pair, l.ID), true; linked {
				on, live = l, l.ID
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(pair) == 0 {
			continue // 기억이 영구 삭제됐다
		}
		want, err := linkLeft(tx, e.ID, a, z, pair, live)
		if err != nil {
			return err
		}
		if want == live {
			continue
		}
		if live != "" {
			if removed, err := unlinkTx(tx, on, LinkOriginRetroRevert, why, now); err != nil {
				return err
			} else if !removed {
				continue
			}
		}
		if want != "" {
			if err := relivenTx(tx, want, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// linkLeft gives the one of pair, the links memories a and z ever had, that is live once line undone is undone, "" for
// none: the one the last change in effect left. A change and the revert of it cancel out. What was done outside the
// ledger (before schema 8, or by hand) stays: a link the first line to name it removed was there before that line, a
// link removed outside does not come back, and live, the live one now, stays when no line names it.
func linkLeft(tx *sql.Tx, undone, a, z string, pair []string, live string) (string, error) {
	// 연결을 잇거나 뗀 줄은 두 끝을 모두 대상으로 적는다(changeSet.linkEnds).
	lines, err := ledgerLinesTx(tx, `targets LIKE ? AND targets LIKE ?`, `%"`+a+`"%`, `%"`+z+`"%`)
	if err != nil {
		return "", err
	}
	left := ""
	named, removed := map[string]bool{}, map[string]bool{} // removed: 원장이 마지막으로 한 일이 떼기다
	for _, e := range slices.Backward(lines) {
		made, touched := "", false
		for _, id := range linksMade(e.Before) {
			if !slices.Contains(pair, id) {
				continue
			}
			named[id], removed[id], touched = true, false, true
			if !slices.Contains(e.Before.LinksGone, id) {
				made = id
			}
		}
		for _, id := range e.Before.LinksGone {
			if !slices.Contains(pair, id) {
				continue
			}
			if !named[id] {
				left = id
			}
			named[id], removed[id], touched = true, true, true
		}
		if e.RevertOf != "" || !touched {
			continue
		}
		reverts, err := revertsOfTx(tx, e.ID, undone)
		if err != nil {
			return "", err
		}
		if reverts%2 == 0 {
			left = made
		}
	}
	if live != "" && !named[live] {
		return live, nil
	}
	if left != live && !removed[left] {
		return "", nil
	}
	return left, nil
}

// legacyReplacedTx is, for a line of before schema 8 that kept a save's automatic replacement (a supersede
// proposal), the new memory (its payload) and the old one it replaced; "" for any other line.
func legacyReplacedTx(tx *sql.Tx, e LedgerEntry) (newID, oldID string, err error) {
	if e.ProposalID == "" {
		return "", "", nil
	}
	p, err := scanProposal(tx.QueryRow(`SELECT `+proposalCols+` FROM proposals WHERE id=?`, e.ProposalID))
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	} else if err != nil {
		return "", "", err
	}
	if p.Kind != ProposalSupersede || p.Payload.NewID == "" || len(p.MemoryIDs) == 0 {
		return "", "", nil
	}
	return p.Payload.NewID, p.MemoryIDs[0], nil
}

// ledgerLineTx reads ledger line id in tx.
func ledgerLineTx(tx *sql.Tx, id string) (LedgerEntry, error) {
	e, err := scanLedger(tx.QueryRow(`SELECT `+ledgerCols+` FROM ledger WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return e, i18n.Errorf("memory.err.not_in_ledger", ErrInvalid, id)
	}
	return e, err
}

// ledgerLinesTx reads the ledger lines where cond holds, newest first.
func ledgerLinesTx(tx querier, cond string, args ...any) ([]LedgerEntry, error) {
	rows, err := tx.Query(`SELECT `+ledgerCols+` FROM ledger WHERE `+cond+` ORDER BY rowid DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LedgerEntry
	for rows.Next() {
		e, err := scanLedger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// revertFacts is what a revert decision reads from the store: the version of each memory now (a memory not
// there was forgotten, or moved to another store when Moved says so), for each line and memory the later lines that changed it
// (bumped), and what there is to do to undo each line of the revert on each memory it wrote.
type revertFacts struct {
	Now   map[string]int
	Later map[string]map[string][]string // 줄 id → 기억 id → 뒤의 줄 id(오래된 것부터)
	Steps map[string]map[string]undoStep // 되돌릴 줄 id → 그 줄이 쓴 기억 id
	Said  map[string]map[string][]string // 되돌릴 줄 id → 기억 id → 그 줄이 남긴 글에 근거를 더한 다른 쪽의 줄 id(오래된 것부터)
	Same  map[string]bool                // Said의 줄이 어느 기억에서나 모두 제 세션의 것인 되돌릴 줄
	Moved map[string]bool                // Now에 없지만 지운 기록도 없는 것(MoveOut)
}

// undoStep is what undoing a line does to a memory it wrote. The content decides, not the version: a version may only keep a
// text that lost.
type undoStep int

const (
	stepUndo   undoStep = iota // 그 줄이 남긴 그대로다: 되돌린다
	stepBack                   // 그 줄 앞의 것이다: 되돌릴 것이 남지 않았다
	stepRefuse                 // 둘 다 아니거나 다른 세션도 말한 글이다: 되돌리면 뒤의 변경이나 남의 말을 지운다
)

// conflict is the refusal to undo line e for memory id. outside are the later lines to name, none for all of them.
func (f revertFacts) conflict(e LedgerEntry, id string, outside []string) *RevertConflict {
	if said := f.Said[e.ID][id]; len(said) > 0 {
		return &RevertConflict{Change: e.ID, Memory: id, Now: f.Now[id], Target: targetVersion(e, id), Later: said, Confirmed: true, SameSession: f.Same[e.ID]}
	}
	if len(outside) == 0 {
		outside = f.Later[e.ID][id]
	}
	return &RevertConflict{Change: e.ID, Memory: id, Now: f.Now[id], Target: targetVersion(e, id), Later: outside, Back: f.Steps[e.ID][id] == stepBack}
}

// outside are the later lines that changed memory id after line e and are not among read.
func (f revertFacts) outside(read []LedgerEntry, e LedgerEntry, id string) []string {
	return slices.DeleteFunc(slices.Clone(f.Later[e.ID][id]), func(l string) bool {
		return slices.ContainsFunc(read, func(r LedgerEntry) bool { return r.ID == l })
	})
}

// stepsTx fills Steps: the lines p undoes, newest first, each on what the ones before it left of its memories.
func (f *revertFacts) stepsTx(tx *sql.Tx, p undoPlan) error {
	same, err := standInsTx(tx, p.read)
	if err != nil {
		return err
	}
	held := map[string]Memory{}
	for _, e := range p.set {
		f.Steps[e.ID], f.Said[e.ID] = map[string]undoStep{}, map[string][]string{}
		for _, id := range writtenMemories(e) {
			m, ok := held[id]
			if !ok {
				var err error
				if m, err = getTx(tx, id); missing(err) {
					continue
				} else if err != nil {
					return err
				}
			}
			after, known := e.Before.After[id]
			version := same(id, m.Version)
			undo := known && version == after
			if !known { // 바꾼 뒤의 버전을 적지 않은 옛 줄이다
				undo = !p.several() || len(f.outside(p.read, e, id)) == 0
			} else if !undo {
				left, ok, err := versionSnapshotTx(tx, id, after)
				if err != nil {
					return err
				}
				undo = ok && SameHeld(left, m)
			}
			before := Memory{ID: id} // 그 줄이 만들었으면 앞의 내용이 없다
			i := slices.IndexFunc(e.Before.Memories, func(b Memory) bool { return b.ID == id })
			if i >= 0 {
				before = e.Before.Memories[i]
			}
			if undo { // 그 줄이 남긴 그대로여도, 남이 근거를 더했으면 그 줄만의 것이 아니다
				own := resavesTx(tx, e, id, p.set, math.MaxInt64)
				if !known {
					own = func(l LedgerEntry) (bool, error) { return sameSession(l, e), nil }
				}
				said, err := groundedSinceTx(tx, e, "", id, own)
				if err != nil {
					return err
				}
				// 되돌려도 기억이 그대로인 줄(확인만 한 것)은 남의 말을 거두지 않는다. 남을 대체한 줄은 그렇지 않다: 대체된 기억이 돌아오면 이
				// 기억이 밀려난다.
				changes := i < 0 || !SameHeld(before, m) || len(writtenMemories(e)) > 1
				if len(said) > 0 && changes {
					same, err := allOfSessionTx(tx, e, said)
					if err != nil {
						return err
					}
					f.Same[e.ID] = same && (len(f.Said[e.ID]) == 0 || f.Same[e.ID])
					f.Said[e.ID][id] = said
				} else if len(said) > 0 {
					undo = version == after
				}
			}
			switch {
			case len(f.Said[e.ID][id]) > 0:
				f.Steps[e.ID][id] = stepRefuse
			case undo:
				m = before
			case i >= 0 && (SameHeld(before, m) || version <= before.Version): // 뒤의 되돌리기가 그 줄 앞의 버전으로 돌려놓은 것도 같다
				f.Steps[e.ID][id] = stepBack
			default:
				f.Steps[e.ID][id] = stepRefuse
			}
			held[id] = m
		}
	}
	return nil
}

// standInsTx tells of a version of a memory which one it stands for, by the reverts among read (newest first): a revert is done
// only on what the line it undoes left, so what it wrote stands for the version before that line, though it may lack a core
// place or have a new end date, and nothing is left of what came in between. A late revert may have been merged with what
// others wrote: it counts when the memory still held then what the line it undoes left (heldSinceTx), whatever its version, and
// it left what was before that line.
func standInsTx(tx *sql.Tx, read []LedgerEntry) (func(id string, version int) int, error) {
	type version struct {
		id string
		n  int
	}
	stands := map[version]int{}
	same := func(id string, n int) int {
		for {
			was, ok := stands[version{id, n}]
			if !ok || was >= n {
				return n
			}
			n = was
		}
	}
	byID := map[string]LedgerEntry{}
	for _, r := range slices.Backward(read) {
		byID[r.ID] = r
		undone, ok := byID[r.RevertOf]
		if !ok {
			continue
		}
		found := slices.Clone(undone.Before.Memories)
		for _, id := range undone.Before.Created {
			found = append(found, Memory{ID: id}) // 버전 0이다: 아직 없었다
		}
		for _, was := range found {
			i := slices.IndexFunc(r.Before.Memories, func(b Memory) bool { return b.ID == was.ID })
			after, ok := r.Before.After[was.ID]
			if i < 0 || !ok {
				continue
			}
			if _, late := r.Notes[NoteMade]; late {
				now, ok, err := versionSnapshotTx(tx, was.ID, after)
				if err != nil {
					return nil, err
				}
				now.Pinned = was.Pinned
				left := sameWritten(ContentOf(now), ContentOf(was)) || was.Version == 0 && now.State != StateCurrent
				if !ok || !left {
					continue
				}
				if found := r.Before.Memories[i]; same(was.ID, found.Version) != undone.Before.After[was.ID] {
					said, ok, err := versionSnapshotTx(tx, was.ID, undone.Before.After[was.ID])
					if err != nil {
						return nil, err
					} else if !ok {
						continue
					}
					if held, err := heldSinceTx(tx, undone, r.ID, said, found, nil); err != nil {
						return nil, err
					} else if !held {
						continue
					}
				}
			}
			stands[version{was.ID, after}] = was.Version
		}
	}
	return same, nil
}

// heldSinceTx says whether m, memory m.ID right before line until (now, when that is empty), still holds what it did as left,
// right after line e: the same content, with no source more than it stood on then (groundedSinceTx), and so no higher grade
// (memoryTrustTx).
func heldSinceTx(tx *sql.Tx, e LedgerEntry, until string, left, m Memory, own ownLine) (bool, error) {
	if !SameHeld(left, m) {
		return false, nil
	}
	said, err := groundedSinceTx(tx, e, until, m.ID, own)
	return err == nil && len(said) == 0, err
}

// groundedSinceTx gives the lines after e, oldest first, whose sources memory id stood on right before line until (stands on
// now, when that is empty), or that saved its text again without one (NoteSaidAgain), but for those of own. What it says is then
// not e's alone: undone, a text others said too would go, or the text from before e would stand on a source that spoke of another.
func groundedSinceTx(tx *sql.Tx, e LedgerEntry, until, id string, own ownLine) ([]string, error) {
	lines, err := ledgerLinesTx(tx, `rowid > (SELECT rowid FROM ledger WHERE id=?) AND (?='' OR rowid < (SELECT rowid FROM ledger WHERE id=?)) AND targets LIKE ?`,
		e.ID, until, until, `%"`+id+`"%`)
	if err != nil {
		return nil, err
	}
	had, added := map[string]bool{}, map[string]string{} // e 때부터 있던 출처(그 사본도)와, 그 뒤에 붙은 출처 → 붙인 줄
	for _, l := range slices.Backward(lines) {
		for _, g := range l.Before.SourcesGone {
			if added[g.ID] == "" {
				had[g.ID], had[g.Lowered] = true, true
			}
			delete(added, g.ID) // until 뒤에 도로 붙었어도 그때는 없었다
		}
		if own != nil && len(l.Before.SourceIDs) > 0 {
			if is, err := own(l); err != nil {
				return nil, err
			} else if is {
				continue
			}
		}
		for _, src := range l.Before.SourceIDs {
			if added[src] == "" && !had[src] {
				added[src] = l.ID
			}
		}
	}
	by := map[string]bool{}
	for _, l := range lines {
		if !slices.Contains(l.noteIDs(NoteSaidAgain), id) {
			continue
		}
		if own != nil {
			if is, err := own(l); err != nil {
				return nil, err
			} else if is {
				continue
			}
		}
		if undone, err := undoneBeforeTx(tx, l.ID, until); err != nil {
			return nil, err
		} else if !undone {
			by[l.ID] = true
		}
	}
	for src, line := range added {
		if owners, err := sourceOwners(tx, []string{src}); err != nil {
			return nil, err
		} else if !slices.Contains(owners, id) {
			continue
		}
		if old, err := gaveByTx(tx, e, id, src); err != nil {
			return nil, err
		} else if !old { // e 전에 붙었다가 떼어진 것을 도로 붙인 줄은 e가 남긴 글을 두고 새로 말한 것이 아니다
			by[line] = true
		}
	}
	var out []string
	for _, l := range slices.Backward(lines) {
		if by[l.ID] {
			out = append(out, l.ID)
		}
	}
	return out, nil
}

// gaveByTx says whether memory id had source src, or the one src is a copy of, by line e or one before it.
func gaveByTx(tx *sql.Tx, e LedgerEntry, id, src string) (bool, error) {
	pairs, err := loweredPairsTx(tx, src)
	if err != nil {
		return false, err
	}
	same := []string{src}
	for _, p := range pairs {
		same = append(same, p.other(src))
	}
	lines, err := ledgerLinesTx(tx, `rowid <= (SELECT rowid FROM ledger WHERE id=?) AND targets LIKE ?`, e.ID, `%"`+id+`"%`)
	return slices.ContainsFunc(lines, func(l LedgerEntry) bool {
		return slices.ContainsFunc(l.Before.SourceIDs, func(s string) bool { return slices.Contains(same, s) }) ||
			slices.ContainsFunc(l.Before.SourcesGone, func(g GoneSource) bool { return slices.Contains(same, g.ID) })
	}), err
}

// ownLine says of a later line whether the sources it gave are not those of others (groundedSinceTx).
type ownLine func(LedgerEntry) (bool, error)

// sameSession says whether two lines were made in one session (SessionKey). Of two whose session is not known nobody can say
// that they were not.
func sameSession(a, b LedgerEntry) bool { return SessionKey(a.Session) == SessionKey(b.Session) }

// allOfSessionTx says whether the lines ids were all made in the session of e, which is known.
func allOfSessionTx(tx *sql.Tx, e LedgerEntry, ids []string) (bool, error) {
	for _, id := range ids {
		if l, err := ledgerLineTx(tx, id); err != nil || SessionKey(e.Session) == "" || !sameSession(l, e) {
			return false, err
		}
	}
	return true, nil
}

// resavesTx is the ownLine of an undo of line e, made at made: the lines undone, and those of the session of e that, before the
// undo, only said again what memory id said. The undo here and the one that comes late both go by it, so a memory another
// session confirmed stays in both.
func resavesTx(tx *sql.Tx, e LedgerEntry, id string, undone []LedgerEntry, made int64) ownLine {
	return func(l LedgerEntry) (bool, error) {
		if slices.ContainsFunc(undone, func(u LedgerEntry) bool { return u.ID == l.ID }) {
			return true, nil
		}
		if !sameSession(l, e) || l.madeAt() > made {
			return false, nil
		}
		if !bumped(l, id) {
			return true, nil
		}
		// 다시 저장이 자리를 얻으면 글이 같아도 버전이 오른다(sightTx). 그러면서 남을 대체했으면 그 줄이 먼저 되돌려져야 한다.
		i := slices.IndexFunc(l.Before.Memories, func(b Memory) bool { return b.ID == id })
		if l.ProposalKind != ChangeSave || i < 0 || len(writtenMemories(l)) > 1 {
			return false, nil
		}
		left, ok, err := versionSnapshotTx(tx, id, l.Before.After[id])
		return ok && SameHeld(l.Before.Memories[i], left), err
	}
}

// SameHeld says whether two versions of a memory hold the same: an undo that takes one for the other wipes nothing, and
// one of a change that left the other is refused. The review date is no part of it, as a confirmation is kept by itself
// (undoneReviewTx).
func SameHeld(a, b Memory) bool {
	return sameWritten(ContentOf(a), ContentOf(b)) && a.ExpiresAt == b.ExpiresAt
}

// lineMemories are the memories line e is about.
func lineMemories(e LedgerEntry) []string {
	var ids []string
	for _, m := range e.Before.Memories {
		ids = append(ids, m.ID)
	}
	ids = append(ids, e.Before.Created...)
	if e.TargetKind == TargetMemory || e.TargetKind == "" {
		ids = append(ids, e.Targets...)
	}
	for id := range e.Before.After {
		ids = append(ids, id)
	}
	return uniq(ids)
}

// revertFactsTx reads the facts about the lines of p.
func revertFactsTx(tx *sql.Tx, p undoPlan) (revertFacts, error) {
	f := revertFacts{Now: map[string]int{}, Later: map[string]map[string][]string{}, Steps: map[string]map[string]undoStep{}, Said: map[string]map[string][]string{}, Same: map[string]bool{}, Moved: map[string]bool{}}
	for _, e := range p.read {
		f.Later[e.ID] = map[string][]string{}
		for _, id := range lineMemories(e) {
			if _, ok := f.Now[id]; !ok {
				var v int
				err := tx.QueryRow(`SELECT version FROM memories WHERE id=?`, id).Scan(&v)
				if err == nil {
					f.Now[id] = v
				} else if !errors.Is(err, sql.ErrNoRows) {
					return f, err
				} else if forgotten, err := forgottenTx(tx, id, ""); err != nil {
					return f, err
				} else if !forgotten {
					f.Moved[id] = true
				}
			}
			rows, err := tx.Query(`SELECT `+ledgerCols+` FROM ledger WHERE rowid > (SELECT rowid FROM ledger WHERE id=?) AND targets LIKE ? ORDER BY rowid`,
				e.ID, `%"`+id+`"%`)
			if err != nil {
				return f, err
			}
			for rows.Next() {
				l, err := scanLedger(rows)
				if err != nil {
					rows.Close()
					return f, err
				}
				if bumped(l, id) { // 연결·출처만 건드린 줄은 그 기억을 바꾸지 않았다(검토 8)
					f.Later[e.ID][id] = append(f.Later[e.ID][id], l.ID)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return f, err
			}
		}
	}
	return f, f.stepsTx(tx, p)
}

// lineRefusal is why line e can never be undone here (a file line, a memory forgotten or moved away), or nil. It reads no store
// (계획 P-10).
func lineRefusal(e LedgerEntry, f revertFacts) error {
	if e.Before.File == nil && e.TargetKind != TargetMemory && e.TargetKind != "" {
		return fmt.Errorf("%w: %s", ErrNotRevertable, e.ID) // 파일 줄인데 바꾸기 전 내용이 없다
	}
	if err := revertableErr(e.Before); err != nil {
		return err
	}
	for _, id := range lineMemories(e) {
		if _, ok := f.Now[id]; !ok {
			why := ErrLedgerForgotten
			if f.Moved[id] {
				why = ErrLedgerMoved
			}
			return fmt.Errorf("%w: %s", why, id)
		}
	}
	return nil
}

// fileUndo is the file part of undoing a ledger line: write says the file still has the content the line left and
// gets its content before back; else it already has it (an earlier undo wrote it and stopped before its commit).
type fileUndo struct {
	f     FileBefore
	write bool
	now   FileBefore // 되돌리기 전 내용: 이 되돌리기를 되돌릴 때 쓴다
	// unknown says the content before this undo cannot be known (the file was back already and the line's proposal
	// does not hold the content the change wrote): the undo's line then keeps no file, and undoing it is refused
	// rather than guessing an empty or absent file over the person's.
	unknown bool
}

// fileUndoStep decides, from the file's hash now alone (계획 P-10), whether undoing f writes the file (it is as the
// change left it), has nothing to write (it is back to the content before already) or is refused (ErrFileChanged:
// someone changed it since, and writing would wipe that).
func fileUndoStep(f FileBefore, nowHash string) (write bool, err error) {
	old := "absent"
	if !f.Absent {
		old = hashBytes([]byte(f.Content))
	}
	switch nowHash {
	case f.AfterHash:
		return true, nil
	case old:
		return false, nil
	}
	return false, ErrFileChanged
}

// planFileUndo reads the file of line e and decides its undo (fileUndoStep), keeping the content it has now for
// the undo of this undo. When it is back to the old content already, the content the change wrote is read from
// the line's proposal (apply_file keeps it) only when that proposal is for the same path and its content has the
// hash the change left; else it is unknown (fileUndo.unknown).
func planFileUndo(tx *sql.Tx, e LedgerEntry) (*fileUndo, error) {
	f := *e.Before.File
	write, err := fileUndoStep(f, FileHash(f.Path))
	if err != nil {
		return nil, err
	}
	u := &fileUndo{f: f, write: write, now: FileBefore{Path: f.Path}}
	if write {
		b, err := os.ReadFile(f.Path)
		if errors.Is(err, os.ErrNotExist) {
			u.now.Absent = true
		} else if err != nil {
			return nil, err
		} else {
			u.now.Content = string(b)
		}
		return u, nil
	}
	u.unknown = true
	if e.ProposalID != "" {
		p, err := scanProposal(tx.QueryRow(`SELECT `+proposalCols+` FROM proposals WHERE id=?`, e.ProposalID))
		if err == nil && p.Kind == ProposalApplyFile && p.Payload.Path == f.Path && p.Payload.Content != "" &&
			hashBytes([]byte(p.Payload.Content)) == f.AfterHash {
			u.now.Content, u.unknown = p.Payload.Content, false
		}
	}
	return u, nil
}

// apply writes the file back when it has to and gives the file part of the undo's own ledger line.
func (u *fileUndo) apply() (*FileBefore, error) {
	if u.write {
		target, err := realTarget(u.f.Path)
		if err != nil {
			return nil, err
		}
		if u.f.Absent {
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
		} else if err := writeFileAtomic(target, []byte(u.f.Content)); err != nil {
			return nil, err
		}
	}
	if u.unknown {
		return nil, nil
	}
	now := u.now
	now.AfterHash = FileHash(u.f.Path)
	return &now, nil
}

// writtenMemories are the memories undoing line e writes: the ones it changed and the ones it made. One the line
// kept without changing it (the memory an approved replacement keeps) or that is only an end of a link or the
// owner of a source the line attached is not written by the undo, so its later changes do not stop it.
func writtenMemories(e LedgerEntry) []string {
	var ids []string
	for _, m := range e.Before.Memories {
		if !unchangedBy(e, m) {
			ids = append(ids, m.ID)
		}
	}
	return uniq(append(ids, e.Before.Created...))
}

// unchangedBy says whether line e kept m, one of its memories before, without changing it: it left the version it
// found. A line that does not say which version it left (an old one) changed it.
func unchangedBy(e LedgerEntry, m Memory) bool {
	v, ok := e.Before.After[m.ID]
	return ok && v == m.Version
}

// bumped says whether line l raised the version of memory id: it made it, or its version after l differs from the
// one before. A line that only linked it or attached a source to it did not. Pure (계획 P-10).
func bumped(l LedgerEntry, id string) bool {
	if slices.Contains(l.Before.Created, id) {
		return true
	}
	after, ok := l.Before.After[id]
	for _, m := range l.Before.Memories {
		if m.ID == id {
			return !ok || after != m.Version
		}
	}
	return false
}

// wroteVersion says whether line l raised memory id from an older version to v or a later one. A line that made the memory,
// or that lost what it held of it (Forgotten), did not. Pure.
func wroteVersion(l LedgerEntry, id string, v int) bool {
	after, ok := l.Before.After[id]
	for _, m := range l.Before.Memories {
		if m.ID == id {
			if !ok {
				after = m.Version + 1 // 바꾼 뒤의 버전을 적지 않은 옛 줄
			}
			return m.Version < v && v <= after
		}
	}
	return false
}

// changedSinceTx says whether memory m (as it was when an undo of line e put it out of its topic seat) was made or
// changed after e: then the undo would silently supersede a later value and is refused (검토 5). A late write that came
// after e is a later change however early it was made (NoteMade): its memory has the time it was made, not that of its line.
func changedSinceTx(tx *sql.Tx, e LedgerEntry, m Memory) (bool, error) {
	lines, err := ledgerLinesTx(tx, `rowid > (SELECT rowid FROM ledger WHERE id=?) AND targets LIKE ?`, e.ID, `%"`+m.ID+`"%`)
	if err != nil {
		return false, err
	}
	lines = slices.DeleteFunc(lines, func(l LedgerEntry) bool { return !bumped(l, m.ID) })
	if n := len(lines); n > 0 { // 그 뒤의 첫 변경 직전과 내용이 같으면 번호만 오른 것이다
		first := lines[n-1].Before.Memories
		if i := slices.IndexFunc(first, func(b Memory) bool { return b.ID == m.ID }); i >= 0 {
			if held, err := heldSinceTx(tx, e, "", first[i], m, nil); err != nil || held {
				return false, err
			}
		}
	}
	return m.CreatedAt > e.At || m.UpdatedAt > e.At || slices.ContainsFunc(lines, func(l LedgerEntry) bool { _, late := l.Notes[NoteMade]; return late }), nil
}

// laterLinesTx are the ledger lines after line id that touched memory mem, oldest first.
func laterLinesTx(tx *sql.Tx, id, mem string) ([]string, error) {
	rows, err := tx.Query(`SELECT id FROM ledger WHERE rowid > (SELECT rowid FROM ledger WHERE id=?) AND targets LIKE ? ORDER BY rowid`, id, `%"`+mem+`"%`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// screenSnapshot is version m as a revert or a restore may write it back: a version kept before the entry check
// (ScreenEntry) existed, or a ledger line written by hand, is outside text too. A tag or an alias the check refuses is
// left out (passing), as when another memory takes it over; a title or a body it refuses refuses the version.
func screenSnapshot(m Memory) (Memory, error) {
	m.Tags, m.Aliases = passing(m.Tags), passing(m.Aliases)
	return m, ScreenEntry(slices.Concat([]string{m.Title, m.Body}, m.Tags, m.Aliases), nil)
}

// freshExpiry is the new end date of volatile memory m brought back to current at now when its end date passed
// (검토 4: the next daily tidy would remove it again): now plus its lifespan as it was (end date minus creation,
// DefaultVolatileDays when that cannot be read, at most MaxVolatileDays). ok is false when m keeps its end date.
func freshExpiry(m Memory, now int64) (int64, bool) {
	if m.Retention != RetentionVolatile || m.State != StateCurrent || m.ExpiresAt == 0 || m.ExpiresAt > now {
		return 0, false
	}
	span := m.ExpiresAt - m.CreatedAt
	if span <= 0 {
		span = int64(DefaultVolatileDays) * dayMs
	}
	return now + min(span, int64(MaxVolatileDays)*dayMs), true
}

// targetVersion is the version undoing e would put memory id back to: its version before e, 0 for one e made.
func targetVersion(e LedgerEntry, id string) int {
	for _, m := range e.Before.Memories {
		if m.ID == id {
			return m.Version
		}
	}
	return 0
}

// revertRefusal decides whether line e may be undone now, from f alone (계획 P-10): nil, or why not.
func revertRefusal(e LedgerEntry, f revertFacts) error {
	if err := lineRefusal(e, f); err != nil {
		return err
	}
	if e.RevertedBy != "" {
		return i18n.Errorf("memory.err.already_reverted", ErrInvalid, e.RevertedBy)
	}
	for _, id := range writtenMemories(e) {
		// 한 줄만 되돌릴 때는 돌아온 기억이 하나라도 있으면 거절한다. 그것만 건너뛰고 되돌린 줄로 적으면, 그 기억을 돌려놓은 변경을 뒤에
		// 되돌릴 때 되돌린 줄의 글이 다시 선다.
		if f.Steps[e.ID][id] != stepUndo {
			return f.conflict(e, id, nil)
		}
	}
	return nil
}

// sessionChainsTx reads the lines of session and, whichever session made them, the reverts of them, the reverts of
// those and so on, newest first. A line is reverted at most once, so following RevertedBy finds them all.
func sessionChainsTx(q querier, session string) ([]LedgerEntry, error) {
	lines, err := ledgerLinesTx(q, `session=?`, session)
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, e := range lines {
		have[e.ID] = true
	}
	var others []string
	for _, e := range lines {
		for id := e.RevertedBy; id != "" && !have[id]; {
			have[id] = true
			others = append(others, id)
			if err := q.QueryRow(`SELECT reverted_by FROM ledger WHERE id=?`, id).Scan(&id); errors.Is(err, sql.ErrNoRows) {
				break
			} else if err != nil {
				return nil, err
			}
		}
	}
	if len(others) == 0 {
		return lines, nil
	}
	ids, err := json.Marshal(others)
	if err != nil {
		return nil, err
	}
	return ledgerLinesTx(q, `session=? OR id IN (SELECT value FROM json_each(?))`, session, string(ids))
}

// revivedLine is a change of a session that is in effect only because another session reverted the revert of it, by.
type revivedLine struct{ change, by LedgerEntry }

// sessionLines finds, in the lines of session and the reverts that follow from them (read, sessionChainsTx, newest
// first), the changes of the session that are in effect now. A change and the revert of it cancel out, so of a chain
// of reverts only the last line counts. set are the lines a session revert undoes; a change another session brought
// back is not among them but in revived.
func sessionLines(read []LedgerEntry, session string) (set []LedgerEntry, revived []revivedLine) {
	byID := map[string]LedgerEntry{}
	inEffect := map[string]bool{} // 그 줄 뒤에, 그 줄로 이어진 사슬의 첫 변경이 살아 있는가
	for _, e := range slices.Backward(read) {
		byID[e.ID] = e
		inEffect[e.ID] = !inEffect[e.RevertOf]
	}
	for _, e := range read {
		if e.RevertedBy != "" || !inEffect[e.ID] {
			continue
		}
		if e.Session == session {
			set = append(set, e)
			continue
		}
		r := revivedLine{change: e, by: e}
		// 사슬의 첫 줄은 이 세션의 것이라 거슬러 가면 만난다. 손으로 고친 DB에서 사슬이 끊겼으면 e 자신을 댄다.
		for c, ok := byID[e.RevertOf]; ok; c, ok = byID[c.RevertOf] {
			if c.Session == session && inEffect[c.ID] {
				r.change = c
				break
			}
		}
		revived = append(revived, r)
	}
	return set, revived
}

// withoutMemories is e without the versions of the memories there is nothing to undo on.
func (e LedgerEntry) withoutMemories(back func(id string) bool) LedgerEntry {
	e.Before.Memories = slices.DeleteFunc(slices.Clone(e.Before.Memories), func(m Memory) bool { return back(m.ID) })
	return e
}

// sessionLineRefusal is why line e of a session can never be undone here, or nil.
func sessionLineRefusal(e LedgerEntry, f revertFacts) error {
	if err := lineRefusal(e, f); err != nil {
		return err
	}
	if e.Before.File != nil || (e.TargetKind != TargetMemory && e.TargetKind != "") {
		// 파일은 DB 롤백으로 돌아오지 않아 「하나라도 못 하면 아무것도 안 함」을 지킬 수 없다: 줄마다 Revert로.
		return i18n.Errorf("memory.err.session_file", ErrNotRevertable, e.ID)
	}
	return nil
}

// sessionRefusal decides, from f alone (계획 P-10), whether the lines of a session p undoes may be undone together: no
// change of the session was brought back by another one (revived), and each memory they wrote holds what its line left, or
// what it held before it, once the later of them are undone (undoStep). A memory where every change of the session is
// reverted already is not written, so later changes to it do not matter.
func sessionRefusal(p undoPlan, f revertFacts) error {
	if len(p.revived) > 0 {
		r := p.revived[0]
		if err := sessionLineRefusal(r.change, f); err != nil {
			return err
		}
		c := &RevertConflict{Change: r.change.ID, Later: []string{r.by.ID}, Revived: true}
		// 연결이나 출처만 바꾼 줄은 쓰는 기억이 없다: 그 줄이 말하는 기억을 댄다.
		if ids := append(writtenMemories(r.change), lineMemories(r.change)...); len(ids) > 0 {
			c.Memory, c.Now, c.Target = ids[0], f.Now[ids[0]], targetVersion(r.change, ids[0])
		}
		return c
	}
	for _, e := range p.set {
		if err := sessionLineRefusal(e, f); err != nil {
			return err
		}
		for _, id := range writtenMemories(e) {
			if f.Steps[e.ID][id] == stepRefuse {
				return f.conflict(e, id, f.outside(p.read, e, id))
			}
		}
	}
	return nil
}

// undoable are the lines of set that Revert undoes one after the other, in the order of set. It undoes them in tx, passing by
// each that is refused, and leaves nothing of it there.
//
// 세션의 줄이 모두 되돌려진다고 보고 고르면, 남는 줄이 뒤에 바꾼 기억의 앞 줄까지 든다. 무엇이 남는지는 되돌려 봐야 안다.
func (s *Store) undoable(tx *sql.Tx, set []LedgerEntry, who Who, reason string) (out []string, err error) {
	if l := s.late(tx); l != nil {
		if !l.First {
			return nil, nil // 다른 컴퓨터가 되돌린 것을 적는 길이다: 거절은 읽을 사람이 없고, 줄마다 따로 적는다
		}
	}
	if _, err := tx.Exec(`SAVEPOINT rest`); err != nil {
		return nil, err
	}
	for _, e := range set {
		if e.Before.File != nil {
			continue // 파일은 되돌려 볼 수 없다
		}
		if l := s.late(tx); l != nil {
			l.run = newLateRun(tx)
			l.linePerRevert() // 줄 여럿이 op 하나의 id를 나눠 쓰지 못한다
		}
		if _, err := tx.Exec(`SAVEPOINT one`); err != nil {
			return nil, err
		}
		only := []LedgerEntry{e}
		if err := s.undoPlannedTx(tx, undoPlan{read: only, set: only, about: only}, who, reason, new(RevertResult)); err == nil {
			out = append(out, e.ID)
		} else if Fault(err) != nil {
			return nil, err
		} else if _, err := tx.Exec(`ROLLBACK TO one`); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`RELEASE one`); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(`ROLLBACK TO rest`); err != nil {
		return nil, err
	}
	_, err = tx.Exec(`RELEASE rest`)
	return out, err
}

// VersionRestore is what a restore did.
type VersionRestore struct {
	Memory   Memory `json:"memory"`
	ChangeID string `json:"changeId"`
	// Pinned says the memory is in the core after the restore. A restore of a pinned version that does not fit
	// the core limit now is done without the pin, and PinReason says why.
	Pinned    bool   `json:"pinned"`
	PinReason string `json:"pinReason,omitempty"`
	// Displaced are the memories that gave their topic seat to the restored one (the newest wins).
	Displaced []string `json:"displaced,omitempty"`
	// ExpiryReset says a volatile version past its end date was restored with its end date started again from now.
	ExpiryReset bool `json:"expiryReset,omitempty"`
}

// versionSnapshotTx is version of memory id as it was written; ok is false when there is no such version.
func versionSnapshotTx(tx querier, id string, version int) (m Memory, ok bool, err error) {
	var raw string
	err = tx.QueryRow(`SELECT snapshot FROM memory_versions WHERE memory_id=? AND version=?`, id, version).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return m, false, nil
	} else if err != nil {
		return m, false, err
	}
	m, err = decodeSnapshot([]byte(raw))
	return m, err == nil, err
}

// RestoreVersion puts version of memory id back as a new version on top of the one it has now: its kind, scope, title,
// body, tags, topic, tools, aliases and lifecycle, as current. A restore is always done when the version passes the
// entry check (screenSnapshot; one that does not is refused with the check it failed, *RejectError, and nothing is
// written), for a removed or superseded memory too (the memory holding its topic seat gives it up, the newest
// wins, and is listed in Displaced) and for a version saved before schema 8 (decodeSnapshot). It counts as one
// confirmation of the memory: its review date starts again from now by its cadence. A volatile version past its end
// date gets its end date started again from now (ExpiryReset, notes expiry_reset), so the daily tidy does not remove
// it at once. A pinned version gets its core place back when it fits (pinIfFits); else it is
// restored without the pin and the result and the ledger note say so. The write policy is that of a revert.
func (s *Store) RestoreVersion(id string, version int, who Who) (VersionRestore, error) {
	return s.restoreVersion(id, version, who, false, func(*sql.Tx) error { return nil })
}

// RestoreSeen is RestoreVersion for one who saw the memory at version seen: when it is at another one now it changes nothing
// (ErrVersionConflict), and when it was deleted for good or moved away it is ErrNotFound. No memory is at version 0, so a caller
// that does not say what it saw is refused. It is not for a late write (Store.Late), whose versions are not those here.
//
// A version whose text came from outside is refused (ErrUntrusted) unless the memory itself is from outside (OutsideVersions): a restore keeps the
// sources of the memory, so the text would be believed as much as they are.
//
// It leaves the core as it is, whether the version was in it or not: a memory that is in the core stays when it fits (else PinReason says
// why not), and one that is not is not put in, nor takes the core place of a memory it puts out of its topic seat.
func (s *Store) RestoreSeen(id string, version, seen int, who Who) (VersionRestore, error) {
	if s.Late != nil {
		return VersionRestore{}, ErrUnseen
	}
	return s.restoreVersion(id, version, who, true, func(tx *sql.Tx) error {
		if m, err := getTx(tx, id); err != nil {
			return err
		} else if m.Version != seen {
			return ErrVersionConflict
		}
		return refuseOutside(tx, id, version)
	})
}

// restoreVersion is RestoreVersion once asSeen, which reads the same transaction, passes. keepsCore leaves the core as it is (RestoreSeen)
// instead of going by the version.
func (s *Store) restoreVersion(id string, version int, who Who, keepsCore bool, asSeen func(tx *sql.Tx) error) (VersionRestore, error) {
	var res VersionRestore
	if _, err := checkWrite(who, OpRevert, ""); err != nil {
		return res, err
	}
	reason := fmt.Sprintf("판 %d 복원", version)
	err := s.changeThenTx(func(tx *sql.Tx) error {
		if err := s.late(tx).edits(id); err != nil {
			return err
		}
		if err := asSeen(tx); err != nil {
			return err
		}
		snap, ok, err := versionSnapshotTx(tx, id, version)
		if err != nil {
			return err
		}
		if !ok {
			return i18n.Errorf("memory.err.no_version", ErrInvalid, id, version)
		}
		if snap, err = screenSnapshot(snap); err != nil {
			return fmt.Errorf("%w (%s v%d)", err, id, version)
		}
		m, err := getTx(tx, id)
		if err != nil {
			return err
		}
		if s.late(tx).sawUnbelieved(id, m, ContentOf(snap)) {
			return ErrUnseen // 고침(update)과 같다
		}
		cs := beginChange(tx)
		defer cs.close(tx)
		now := s.nowMs()
		inCore := m.State == StateCurrent && m.Pinned
		confirmed, same := s.late(tx).confirmed(m, snap, now), SameText(ContentOf(m), ContentOf(snap))
		m.Kind, m.Scope, m.Project, m.Title, m.Body = snap.Kind, snap.Scope, snap.Project, snap.Title, snap.Body
		m.Tags, m.Topic, m.Tools, m.Aliases = snap.Tags, snap.Topic, snap.Tools, snap.Aliases
		m.Retention, m.ReviewDays, m.ExpiresAt = snap.Retention, snap.ReviewDays, snap.ExpiresAt
		if m.Tags == nil {
			m.Tags = []string{}
		}
		// 판을 pin 없이 먼저 쓰고(자리를 잡는다), 그 판이 pin이었으면 pinIfFits로 자리가 있을 때만 다시 올린다: 한도를 넘어도
		// 복원은 된다(명세 10절 「pin 한도를 넘으면 pin 없이 복원」). 핵심을 그대로 두는 복원은 고침처럼 쓴다: 맞지 않을 때만 쓰면서 빠진다.
		m.State, m.SupersededBy, m.StaleReason, m.Pinned = StateCurrent, "", "", keepsCore && inCore
		// 복원은 사람·AI가 그 판을 다시 보고 고른 것이라 한 번의 확인으로 센다: 재검토일은 지금부터 그 주기로(검토 3).
		reviewDays := m.ReviewDays
		if reviewDays <= 0 {
			reviewDays = DefaultReviewDays
		}
		m.ReviewAt = confirmed + int64(reviewDays)*dayMs
		if at, ok := freshExpiry(m, now); ok {
			m.ExpiresAt, res.ExpiryReset = at, true
			cs.expiryReset = append(cs.expiryReset, id)
		}
		m.Version++
		m.UpdatedAt = max(now, m.UpdatedAt)
		displaced, err := writeSeatTx(tx, m, actionRestore, reason, now)
		if err != nil {
			return err
		}
		if !same {
			if err := s.closeSeenSplitsTx(tx, id, splitEdited); err != nil {
				return err
			}
		}
		cs.noHeirs = keepsCore && !inCore
		for _, d := range displaced {
			res.Displaced = append(res.Displaced, d.Before.ID)
			if cs.noHeirs && d.Winner == id && d.Before.Pinned {
				cs.dropped = append(cs.dropped, PinDrop{Memory: d.Before.ID, Heir: id, Reason: PinReasonWeb})
			}
		}
		if keepsCore && inCore || !keepsCore && snap.Pinned {
			pinned, why, err := s.pinIfFits(tx, id, who)
			if err != nil {
				return err
			}
			if !pinned {
				res.PinReason = why
				cs.dropped = append(cs.dropped, PinDrop{Memory: id, Reason: why})
			}
		}
		res.ChangeID, err = s.finishChangeTx(tx, cs, Change{Kind: ChangeRestore, Basis: reason}, who)
		return err
	}, func(*sql.Tx) error { return nil }, func(tx *sql.Tx) error {
		// 같은 번호가 여기서는 다른 글일 수 있다: 번호로 다시 찾지 않고, 쓴 쪽이 되살린 내용으로 적는다.
		done, err := s.writeJudgedTx(tx, lateWrite{main: id, restores: true, change: Change{Kind: ChangeRestore, Basis: reason}, who: who,
			action: actionRestore, reason: reason})
		res = VersionRestore{ChangeID: done.change, Displaced: done.superseded}
		if err != nil {
			return err
		}
		notes := s.late(tx).run.notes
		if i := slices.IndexFunc(notes, func(n LateNote) bool { return n.Kind == noteCoreFull }); i >= 0 {
			m, err := getTx(tx, notes[i].Memory)
			if err != nil {
				return err
			}
			if res.PinReason = PinReasonCoreFull; pinnable(m) != nil {
				res.PinReason = PinReasonNotPinnable
			}
		}
		return nil
	})
	if err != nil {
		return VersionRestore{}, err
	}
	if r := s.Late.again(); r != nil {
		res.ChangeID = r.ChangeID
	}
	res.Memory, err = s.getWritten(id)
	res.Pinned = res.Memory.Pinned
	return res, err
}
