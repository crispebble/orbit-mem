package memory

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/place"
)

// 배우는 정리의 결과 적용. 항목 검증(입구 검사·표 하나당 상한·상시 핵심 한도·멱등)은 이 파일의
// LearnReport 한 곳에서만 한다. 기억을 바꾸는 항목(더하기·대체·고침·치움·pin·합침·주제·연결)은 승인 없이 바로 적용되고, 보고 한 번이
// 변경 하나다: 한 트랜잭션에 항목마다 SAVEPOINT를 두고 원장 한 줄로 남아 Revert로 통째로 되돌린다(계획 P-9). 바뀐 것은 다음 사람 세션
// 시작의 「바뀐 것」으로 알리고 사람·대화 AI가 되돌린다(명세 F-3). 교정은 기억을 바꾸지 않는 사건(correction)이다.
// 정리가 사용자에게 무엇을 묻는 길은 없다.

// Kinds of a learning cleanup result item. D8: there is no conflict kind; conflicts come from the existing conflict
// marks only. A use verdict (judgment) is not one: evidence confirmation is gone.
const (
	LearnAdd        = "add"        // 새 기억 더하기
	LearnSupersede  = "supersede"  // 새 기억으로 다른 기억(MemoryID)을 대체
	LearnEdit       = "edit"       // 기억 고치기
	LearnRemove     = "remove"     // 기억 치우기(되살릴 수 있음)
	LearnPin        = "pin"        // 상시 핵심에 올리기
	LearnUnpin      = "unpin"      // 상시 핵심에서 내리기
	LearnMerge      = "merge"      // 하나(MemoryID)를 남기고 나머지(Absorb)를 그것으로 대체
	LearnTopic      = "topic"      // 주제 없는 기억에 주제 달기
	LearnLink       = "link"       // 두 기억 잇기
	LearnCorrection = "correction" // 사용자가 AI를 고친 말
)

// LearnKinds are the result item kinds in the order a reader lists them.
var LearnKinds = []string{LearnAdd, LearnSupersede, LearnEdit, LearnRemove, LearnPin, LearnUnpin, LearnMerge, LearnTopic, LearnLink, LearnCorrection}

// LearnCountRejected is the counts key of rejected items (the others are the item kinds and LearnCountChanged).
const LearnCountRejected = "rejected"

// LearnCountChanged is the counts key of the memory changes the run holds against LearnMaxChangedMemories.
const LearnCountChanged = "changed"

// LearnMaxChangedMemories is how many memory changes one ticket makes in all its LearnReport calls (concurrent ones
// too): a merge counts each memory it folds in, a stale and a topic one each, a link none (it changes no memory's
// version). It is LearnMaxItems' size, so a run changes no more memories than a run of one-memory items could. The
// item limit alone did not bound the memories: with merges of learnMaxAbsorb each, 50 items changed 500 (통합 검토
// 지적 M1). A wrong or misled agent's damage per run is bounded by this, and every change stays revertible in the ledger.
const LearnMaxChangedMemories = 50

// learnMaxAbsorb is how many memories one merge item may fold into the one it keeps.
const learnMaxAbsorb = 10

// LearnMaxCoreDown is how many memories one cleanup (a ticket, over all its reports and each call too) may take out of the core (unpin, remove, a merge's
// absorbed ones, a supersede's old one, when they are pinned): the sixth and later items are rejected (AC-29,
// Hermes #105921: a cleanup once removed four standing rules in one run).
const LearnMaxCoreDown = 5

// Reasons a result item is not applied: machine codes; the caller words them.
const (
	LearnRejectInvalid     = "invalid"           // 종류를 모르거나 필요한 칸이 없다
	LearnRejectOverLimit   = "over_limit"        // 표 하나당 LearnMaxItems를 넘었다
	LearnRejectChangeLimit = "over_change_limit" // 적용하면 표 하나가 바꾸는 기억이 LearnMaxChangedMemories를 넘는다
	LearnRejectCoreLimit   = "over_core_limit"   // 이 보고에서 상시 핵심을 내리거나 치운 기억이 LearnMaxCoreDown를 넘는다
	LearnRejectCoreFull    = "core_full"         // pin이 그 층의 상시 핵심 한도를 넘는다
	LearnRejectScreened    = "screened"          // 입구 검사가 거절했다(비밀값·위협 문구·보이지 않는 글자·진행 상태 따위)
	LearnRejectUntrusted   = "untrusted"         // 쓰기 규칙: 믿을 수 없는 출처가 믿을 수 있는 기억을 바꾸거나 pin하려 했다
	LearnRejectNotAllowed  = "not_allowed"       // 쓰기 규칙이 정리 보고에 허락하지 않는 동작이다
	LearnRejectExpired     = "expired"           // 처리하는 사이 표가 만료됐다
	LearnRejectNotLive     = "not_live"          // 대상 기억이 없거나 살아 있지 않다(현재값이 아니다)
	LearnRejectQuote       = "quote_mismatch"    // 교정 인용이 그 세션의 대화 요지에 없다(요지를 읽지 못한 때도)
	LearnRejectRepeat      = "already_counted"   // 같은 교정을 이미 셌다(표가 달라도)
	LearnRejectHasTopic    = "has_topic"         // 이미 주제가 있다
	LearnRejectSkipped     = "skipped"           // 할 일이 없다(이미 됨)거나 사람·대화 AI가 되돌린 같은 변경이다
	LearnRejectFailed      = "failed"            // 적용하다 오류가 났다
)

// LearnItem is one result of the cleanup agent. Which fields count depends on Kind:
//
//	add:        MemoryKind, Title, Body, AppliesTo, Host, Session (required); Topic, Tags, Aliases, Quote (the session's words that
//	            ground it), Note
//	supersede:  MemoryID (the old one it replaces) and the fields of add (required)
//	edit:       MemoryID and at least one of Title, Body, Topic, MemoryKind, AppliesTo, Tags (required); Host, Session, Note
//	remove:     MemoryID (required); Note
//	pin, unpin: MemoryID (required); Note
//	merge:      MemoryID (kept), Absorb (1 to 10 others folded into it) (required); Note
//	topic:      MemoryID, Topic (required)
//	link:       MemoryID, OtherID (required); Note
//	correction: Host, Session, Quote (required, and said by the user in that session); TargetKind (memory|skill|role) and Target; Note
//
// Every item that writes goes through the entry check and the write policy of the cleanup report channel as any write
// does; a correction changes no memory (it is an event).
type LearnItem struct {
	Kind       string   `json:"kind"`
	Host       string   `json:"host,omitempty"`
	Session    string   `json:"session,omitempty"`
	Quote      string   `json:"quote,omitempty"`
	TargetKind string   `json:"targetKind,omitempty"`
	Target     string   `json:"target,omitempty"`
	MemoryID   string   `json:"memoryId,omitempty"`
	MemoryKind string   `json:"memoryKind,omitempty"` // add·supersede·edit: fact|rule|decision|lesson …(memory.Kinds)
	AppliesTo  string   `json:"appliesTo,omitempty"`  // add·supersede·edit: user | product:<이름> | repo:<키>
	Title      string   `json:"title,omitempty"`
	Body       string   `json:"body,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Aliases    []string `json:"aliases,omitempty"` // add·supersede: 새 기억의 별칭(SaveInput.Aliases)
	Absorb     []string `json:"absorb,omitempty"`
	OtherID    string   `json:"otherId,omitempty"`
	Topic      string   `json:"topic,omitempty"`
	Note       string   `json:"note,omitempty"`
}

// LearnItemResult is what happened to one item. A merge stops at its first failing absorb: Applied with
// the ledger lines of those done, and Reason of the one that failed.
type LearnItemResult struct {
	Index     int      `json:"index"`
	Kind      string   `json:"kind"`
	Applied   bool     `json:"applied"`
	Reason    string   `json:"reason,omitempty"`
	LedgerIDs []string `json:"ledgerIds,omitempty"`
}

// LearnReportResult is the result of every item of one call, in order.
type LearnReportResult struct {
	Items []LearnItemResult `json:"items"`
}

// LearnReport checks and applies the cleanup agent's result items for ticket, at once and without a person's
// approval. An item takes one of the run's LearnMaxItems places before it is checked,
// whatever comes of it, across all calls with the ticket (concurrent ones too). It is rejected when it is invalid, fails
// the entry check or the write policy as any write does, targets a memory that is not current, was counted before (a
// correction of the same session, target and quote, under any ticket), quotes words the user did not say in
// the session, was reverted before (the same memory change of an earlier report: the cleanup does not do again what a person
// or the conversation AI undid), takes the core place of a sixth memory in this call (LearnMaxCoreDown), or would take
// the run's memory changes past LearnMaxChangedMemories. A correction is kept as an event. The items that change
// memories are one change: one transaction with a SAVEPOINT per item, so an item that fails is rolled back alone (its
// reserved changes too) and the rest land as one ledger line of the cleanup's channel (ChannelLearnReport), which a
// revert undoes whole (AC-12, 계획 P-9). Each applied or rejected item adds to the run's counts. Only a live
// ticket's items are taken (ErrLearnTicket, ErrLearnExpired, ErrLearnFinished); the time running out midway rejects
// the rest as expired.
func (s *Store) LearnReport(ticket string, items []LearnItem, o LearnOptions) (LearnReportResult, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return LearnReportResult{}, err
	}
	r, err := liveRunTx(tx, ticket, s.nowMs())
	if err != nil {
		if errors.Is(err, ErrLearnExpired) {
			_ = tx.Commit()
		} else {
			tx.Rollback()
		}
		return LearnReportResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return LearnReportResult{}, err
	}
	out := LearnReportResult{Items: make([]LearnItemResult, 0, len(items))}
	var batch []int // 기억을 바꾸는 항목: 한 트랜잭션에서 한 변경으로
	for i, it := range items {
		res := LearnItemResult{Index: i, Kind: it.Kind}
		if reason, err := s.learnTakePlace(r.id); err != nil {
			return out, err
		} else if reason != "" {
			res.Reason = reason
		} else if learnChangesMemory(it.Kind) {
			batch = append(batch, i)
		} else {
			res.Reason = s.learnApply(r.id, it, o)
			res.Applied = res.Reason == ""
		}
		out.Items = append(out.Items, res)
	}
	if err := s.learnApplyChange(r.id, items, batch, out.Items); err != nil {
		return out, err
	}
	for i, res := range out.Items {
		key := LearnCountRejected
		if res.Applied {
			key = items[i].Kind
		}
		if _, err := s.db.Exec(`UPDATE learn_runs SET counts=json_set(counts, '$.'||?, COALESCE(json_extract(counts, '$.'||?),0)+1) WHERE id=?`,
			key, key, r.id); err != nil {
			return out, err
		}
	}
	s.recordLearnMetric(r.id, items, out.Items)
	return out, nil
}

// learnChangesMemory says whether an item of kind changes memories (and so goes into the report's one change).
func learnChangesMemory(kind string) bool {
	return slices.Contains(LearnKinds, kind) && kind != LearnCorrection
}

// learnTakePlace takes one of the run's item places in one statement, so concurrent callers never take more
// than LearnMaxItems. It gives the reject reason when there is none left or the run stopped being live.
func (s *Store) learnTakePlace(runID string) (string, error) {
	res, err := s.db.Exec(`UPDATE learn_runs SET items=items+1 WHERE id=? AND items<? AND `+learnLiveSQL+` AND expires_at>?`,
		runID, LearnMaxItems, s.nowMs())
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return "", nil
	}
	var items int
	if err := s.db.QueryRow(`SELECT items FROM learn_runs WHERE id=?`, runID).Scan(&items); err != nil {
		return "", err
	}
	if items >= LearnMaxItems {
		return LearnRejectOverLimit, nil
	}
	return LearnRejectExpired, nil
}

// learnApply checks and keeps one item that changes no memory (a correction) and gives the reject reason ("" when
// kept). The items that change memories go through learnApplyChange.
func (s *Store) learnApply(runID string, it LearnItem, o LearnOptions) string {
	if it.Kind == LearnCorrection {
		return s.learnCorrection(runID, it, o)
	}
	return LearnRejectInvalid
}

// learnApplyChange applies the memory items idx of items in one transaction, each under its own SAVEPOINT, and
// writes the one ledger line of those applied; results[i] gets each item's outcome. An item rejected or failing
// midway is rolled back to its SAVEPOINT, with the changes it reserved of the run's limit. The cleanup agent's
// writes go by its own channel (ChannelLearnReport), so the write policy table holds for them.
func (s *Store) learnApplyChange(runID string, items []LearnItem, idx []int, results []LearnItemResult) error {
	if len(idx) == 0 {
		return nil
	}
	who := Who{Actor: ActorAutomation, Channel: ChannelLearnReport}
	var posts []updatePost
	var links []Link
	var closed []string
	err := s.inTx(func(tx *sql.Tx) error {
		posts, links, closed = nil, nil, nil // 트랜잭션을 다시 돌리면 처음부터
		coreLeft := LearnMaxCoreDown
		cs := beginChange(tx)
		defer cs.close(tx)
		var applied []int
		var keys []string
		for _, i := range idx {
			sp := fmt.Sprintf("learn_item_%d", i)
			if _, err := tx.Exec(`SAVEPOINT ` + sp); err != nil {
				return err
			}
			mark := cs.mark()
			got, err := s.learnApplyTx(tx, runID, items[i], who, coreLeft)
			if err != nil {
				got.reason = learnApplyReason(err)
			}
			if got.reason != "" {
				if _, err := tx.Exec(`ROLLBACK TO ` + sp); err != nil {
					return err
				}
				cs.rollbackTo(mark)
				results[i].Reason = got.reason
			} else {
				applied = append(applied, i)
				coreLeft -= got.coreDown
				closed = append(closed, got.closed...)
				keys = append(keys, got.keys...)
				posts = append(posts, got.posts...)
				links = append(links, got.links...)
			}
			if _, err := tx.Exec(`RELEASE ` + sp); err != nil {
				return err
			}
		}
		if len(applied) == 0 {
			return nil
		}
		id, err := s.finishChangeTx(tx, cs, Change{Kind: ChangeLearnReport, Basis: learnBasis(runID, ""),
			Notes: map[string]any{learnNoteItems: keys}}, who)
		if err != nil {
			return err
		}
		for _, i := range applied {
			results[i].Applied, results[i].Reason, results[i].LedgerIDs = true, "", []string{id}
		}
		return nil
	})
	if err != nil {
		for _, i := range idx { // 트랜잭션 전체가 되돌아갔다
			results[i].Applied, results[i].LedgerIDs = false, nil
			if results[i].Reason == "" {
				results[i].Reason = LearnRejectFailed
			}
		}
		return err
	}
	for _, p := range posts {
		s.afterUpdate(p)
	}
	for _, id := range closed {
		s.closeFlagsOf(id, StateSuperseded)
	}
	for _, l := range links {
		_ = s.RecordEvent(Event{Kind: EventMemoryLinked}, map[string]any{"linkId": l.ID, "a": l.A, "b": l.B, "origin": l.Origin})
	}
	return nil
}

// learnNoteItems is the notes key of a report's ledger line listing what each applied item changed (learnItemKeys):
// an item a person reverted is not applied again (learnUndoneTx).
const learnNoteItems = "items"

// learnApplied is what one memory item did in the report's transaction, or why it did not (reason).
type learnApplied struct {
	reason string
	keys   []string
	posts  []updatePost
	links  []Link
	// closed are the memories the item superseded: their conflict marks close after the commit (closeFlagsOf).
	closed []string
	// coreDown is how many pinned memories the item took out of the core (LearnMaxCoreDown).
	coreDown int
}

// learnApplyTx checks and applies one memory item in tx. coreLeft is how many more pinned memories this call may take
// out of the core (LearnMaxCoreDown less what its earlier items took).
func (s *Store) learnApplyTx(tx *sql.Tx, runID string, it LearnItem, who Who, coreLeft int) (learnApplied, error) {
	var out learnApplied
	reject := func(r string) (learnApplied, error) { out.reason = r; return out, nil }
	basis := learnBasis(runID, it.Note)
	// skip says whether an earlier report's change of one of keys (raw item keys) was reverted: then this item is not
	// done again. The ledger holds the keys hashed (learnKeyHash).
	skip := func(keys ...string) (bool, error) {
		var look []string
		for _, k := range keys {
			look = append(look, learnKeyHash(k))
			if strings.HasPrefix(k, "stale|") { // 0.22의 낡음 줄은 해시 없이 남았다
				look = append(look, k)
			}
		}
		undone, err := learnUndoneTx(tx, look)
		if err != nil || undone {
			out.reason = LearnRejectSkipped
		}
		return undone, err
	}
	// takeCore holds n of the places of memories leaving the core: this call's (coreLeft) and the run's
	// (LearnMaxCoreDown over all its reports). It says whether they were held; the reason is set when not.
	takeCore := func(n int) bool {
		if n <= 0 {
			return true
		}
		if n > coreLeft {
			out.reason = LearnRejectCoreLimit
			return false
		}
		if reason := learnReserveCoreTx(tx, runID, n); reason != "" {
			out.reason = reason
			return false
		}
		out.coreDown += n
		return true
	}
	// takeOutOfCore holds the places of the pinned memories among ids.
	takeOutOfCore := func(ids ...string) bool { return takeCore(pinnedCountTx(tx, ids...)) }
	switch it.Kind {
	case LearnAdd, LearnSupersede:
		in, ok := learnSaveInput(runID, it, who)
		if !ok {
			return reject(LearnRejectInvalid)
		}
		changes := 1
		if it.Kind == LearnSupersede {
			if it.MemoryID == "" {
				return reject(LearnRejectInvalid)
			}
			if reason := learnLiveTx(tx, it.MemoryID); reason != "" {
				return reject(reason)
			}
			out.keys = []string{"supersede|" + it.MemoryID}
			in.Supersedes = []string{it.MemoryID}
		} else {
			out.keys = []string{"add|" + in.Scope + "|" + TitleKey(in.Title)}
		}
		if undone, err := skip(out.keys...); err != nil || undone {
			return out, err
		}
		if err := CheckClaim(in.Kind, in.Body); err != nil {
			return out, err
		}
		if err := ScreenShape(in.Title, in.Body, false); err != nil {
			return out, err
		}
		given, err := in.prepare()
		if err != nil {
			return out, err
		}
		// 종류·범위·제목이 같은 현재 기억이 있으면 saveTx가 그 기억의 새 판으로 쓴다(sameTitleTx): 핵심에서 빠지는지는
		// 고침(LearnEdit)처럼 쓴 뒤에 본다. 그 기억이 supersede의 대상이면 대체되는 기억이 없으니 변경은 하나다.
		var over Memory
		if at, err := sameTitleTx(tx, in, TitleKey(in.Title)); err != nil {
			return out, err
		} else if at != "" {
			if over, err = getTx(tx, at); err != nil {
				return out, err
			}
		}
		inPlace := it.Kind == LearnSupersede && over.ID == it.MemoryID
		if it.Kind == LearnSupersede && !inPlace {
			changes = 2
			if !takeOutOfCore(it.MemoryID) {
				return out, nil
			}
		}
		if reason := learnReserveChangesTx(tx, runID, changes); reason != "" {
			return reject(reason)
		}
		// 확인 전까지 넣지 않는 기억은 정리가 본문을 그대로 두면 재검토일도 그대로다: 같은 제목의 저장과 다른 칸의
		// 고침은 확인이 아니다. 아래 저장과 고침이 옮긴 날을 되돌린다.
		heldAt := int64(0)
		if over.HeldForReview(s.Now()) && BodyKey(over.Body) == BodyKey(in.Body) {
			heldAt = over.ReviewAt
		}
		id, rep, err := s.saveTx(tx, in, given)
		if err != nil {
			return out, err
		}
		// 새 기억으로 대체했다면 들어갔을 칸을 제자리에서도 넣는다. 저장은 있던 기억의 본문만 바꾼다.
		fieldsChanged := false
		if inPlace {
			displacedBefore := pinnedSupersededByTx(tx, id)
			_, post, err := s.update(tx, learnInPlaceFields(over, in, basis))
			if err != nil {
				return out, err
			}
			if post != nil {
				fieldsChanged = true
				out.posts = append(out.posts, *post)
			}
			if !takeCore(pinnedSupersededByTx(tx, id) - displacedBefore) { // 주제를 옮겨 핵심 기억의 자리를 얻었다
				return out, nil
			}
		}
		if over.Pinned {
			if after, err := getTx(tx, over.ID); err != nil {
				return out, err
			} else if !after.Pinned && !takeCore(1) { // 새 본문이 길어 핵심 한도를 넘었다
				return out, nil
			}
		}
		if heldAt > 0 {
			if _, err := tx.Exec(`UPDATE memories SET review_at=? WHERE id=?`, heldAt, over.ID); err != nil {
				return out, err
			}
			// 이 정리가 쓴 판들의 스냅숏에도 같이 쓴다: 되돌리기가 판의 날을 읽어 이 변경을 확인으로 세지 않게 한다.
			if _, err := tx.Exec(`UPDATE memory_versions SET snapshot=json_set(snapshot, '$.reviewAt', ?) WHERE memory_id=? AND version>?`,
				heldAt, over.ID, over.Version); err != nil {
				return out, err
			}
		}
		if !slices.Contains(changeOf(tx).created, id) && !rep.BodyChanged && !fieldsChanged && len(rep.Superseded) == 0 { // 출처만 붙었다
			return reject(LearnRejectSkipped)
		}
		// 같은 자리의 핵심 규칙을 대체하면 그 핵심 기억이 핵심에서 빠진다(새 기억이 pin을 이어도 센다). 지목한 것은 위에서 셌다.
		if !takeOutOfCore(slices.DeleteFunc(slices.Clone(rep.Superseded), func(x string) bool { return x == it.MemoryID })...) {
			return out, nil
		}
		out.closed = rep.Superseded
	case LearnEdit:
		upd, ok := learnEditInput(runID, it, who, basis)
		if !ok {
			return reject(LearnRejectInvalid)
		}
		if reason := learnLiveTx(tx, it.MemoryID); reason != "" {
			return reject(reason)
		}
		before, err := getTx(tx, it.MemoryID)
		if err != nil {
			return out, err
		}
		kind, body := before.Kind, before.Body
		if it.MemoryKind != "" {
			kind = it.MemoryKind
		}
		if it.Body != "" {
			body = it.Body
		}
		if it.Body != "" || it.MemoryKind != "" { // 고친 뒤의 종류와 본문이 상한을 지킨다
			if err := CheckClaim(kind, body); err != nil {
				return out, err
			}
		}
		if it.Title != "" || it.Body != "" {
			if err := ScreenShape(strings.TrimSpace(it.Title), it.Body, false); err != nil {
				return out, err
			}
		}
		sum := sha256.Sum256([]byte(strings.Join([]string{it.Title, it.Body, it.Topic, it.MemoryKind, it.AppliesTo, strings.Join(it.Tags, "\x00")}, "\x01")))
		out.keys = []string{"edit|" + it.MemoryID + "|" + hex.EncodeToString(sum[:6])}
		if undone, err := skip(out.keys...); err != nil || undone {
			return out, err
		}
		if reason := learnReserveChangesTx(tx, runID, 1); reason != "" {
			return reject(reason)
		}
		displacedBefore := pinnedSupersededByTx(tx, it.MemoryID)
		_, post, err := s.update(tx, upd)
		if err != nil {
			return out, err
		}
		if post == nil { // 바뀐 것이 없다
			return reject(LearnRejectSkipped)
		}
		// 주제를 핵심 기억의 자리로 옮기면 그 핵심 기억이 대체된다(update가 알려 주지 않아 이 항목 앞뒤로 센다).
		if !takeCore(pinnedSupersededByTx(tx, it.MemoryID) - displacedBefore) {
			return out, nil
		}
		if after, err := getTx(tx, it.MemoryID); err != nil {
			return out, err
		} else if before.Pinned && !after.Pinned && !takeCore(1) { // 범위·종류·본문을 바꿔 핵심에서 빠졌다
			return out, nil
		}
		out.posts = append(out.posts, *post)
	case LearnRemove:
		if it.MemoryID == "" {
			return reject(LearnRejectInvalid)
		}
		if reason := learnLiveTx(tx, it.MemoryID); reason != "" {
			return reject(reason)
		}
		out.keys = []string{"remove|" + it.MemoryID}
		if undone, err := skip("remove|"+it.MemoryID, "stale|"+it.MemoryID); err != nil || undone { // 0.22의 낡음(stale) 줄도 같은 변경이다
			return out, err
		}
		if !takeOutOfCore(it.MemoryID) {
			return out, nil
		}
		if reason := learnReserveChangesTx(tx, runID, 1); reason != "" {
			return reject(reason)
		}
		removed := StateRemoved
		_, post, err := s.update(tx, UpdateInput{ID: it.MemoryID, State: &removed, Action: StateRemoved, ExpectState: StateCurrent,
			Reason: "배우는 정리 치움: " + basis, Who: who})
		if err != nil {
			return out, err
		}
		if post != nil {
			out.posts = append(out.posts, *post)
		}
	case LearnPin, LearnUnpin:
		if it.MemoryID == "" {
			return reject(LearnRejectInvalid)
		}
		if reason := learnLiveTx(tx, it.MemoryID); reason != "" {
			return reject(reason)
		}
		m, err := getTx(tx, it.MemoryID)
		if err != nil {
			return out, err
		}
		on := it.Kind == LearnPin
		if m.Pinned == on { // 이미 그 상태다
			return reject(LearnRejectSkipped)
		}
		out.keys = []string{it.Kind + "|" + it.MemoryID}
		if undone, err := skip(out.keys...); err != nil || undone {
			return out, err
		}
		if !on && !takeOutOfCore(it.MemoryID) {
			return out, nil
		}
		if _, err := checkWrite(who, OpPin, m.Trust); err != nil {
			return out, err
		}
		if reason := learnReserveChangesTx(tx, runID, 1); reason != "" {
			return reject(reason)
		}
		if err := pinTx(tx, &m, on, who, s.nowMs()); err != nil {
			return out, err
		}
	case LearnMerge:
		if it.MemoryID == "" || len(it.Absorb) == 0 || len(it.Absorb) > learnMaxAbsorb || slices.Contains(it.Absorb, it.MemoryID) ||
			len(uniq(it.Absorb)) != len(it.Absorb) {
			return reject(LearnRejectInvalid)
		}
		if reason := learnLiveTx(tx, append([]string{it.MemoryID}, it.Absorb...)...); reason != "" {
			return reject(reason)
		}
		for _, id := range it.Absorb {
			out.keys = append(out.keys, "merge|"+it.MemoryID+"|"+id)
		}
		if undone, err := skip(out.keys...); err != nil || undone {
			return out, err
		}
		if !takeOutOfCore(it.Absorb...) {
			return out, nil
		}
		if reason := learnReserveChangesTx(tx, runID, len(it.Absorb)); reason != "" {
			return reject(reason)
		}
		for _, id := range it.Absorb {
			if err := s.supersedeInTx(tx, id, it.MemoryID, "배우는 정리 합침: "+basis, who); err != nil {
				return out, err
			}
		}
		out.closed = slices.Clone(it.Absorb)
	case LearnTopic:
		topic := strings.TrimSpace(it.Topic)
		if it.MemoryID == "" || topic == "" {
			return reject(LearnRejectInvalid)
		}
		if reason := learnLiveTx(tx, it.MemoryID); reason != "" {
			return reject(reason)
		}
		if m, err := getTx(tx, it.MemoryID); err == nil && m.Topic != "" {
			return reject(LearnRejectHasTopic)
		}
		out.keys = []string{"topic|" + it.MemoryID + "|" + TopicKey(topic)}
		if undone, err := skip(out.keys...); err != nil || undone {
			return out, err
		}
		if reason := learnReserveChangesTx(tx, runID, 1); reason != "" {
			return reject(reason)
		}
		_, post, err := s.update(tx, UpdateInput{ID: it.MemoryID, Topic: &topic, Action: "edit", ExpectState: StateCurrent,
			Reason: "배우는 정리 주제: " + basis, Who: who})
		if err != nil {
			return out, err
		}
		if post != nil {
			out.posts = append(out.posts, *post)
		}
	case LearnLink:
		if it.MemoryID == "" || it.OtherID == "" || it.MemoryID == it.OtherID {
			return reject(LearnRejectInvalid)
		}
		if ScreenEntry([]string{it.Note}, nil) != nil { // 쪽지는 기억과 함께 보이는 글이다(Link와 같은 입구 검사)
			return reject(LearnRejectScreened)
		}
		if reason := learnLiveTx(tx, it.MemoryID, it.OtherID); reason != "" {
			return reject(reason)
		}
		a, b := pair(it.MemoryID, it.OtherID)
		out.keys = []string{"link|" + a + "|" + b}
		if undone, err := skip(out.keys...); err != nil || undone {
			return out, err
		}
		l, created, err := linkTx(tx, LinkInput{From: it.MemoryID, To: it.OtherID, Note: it.Note, Origin: LinkOriginRetro, OriginRef: runID}, s.nowMs())
		if err != nil {
			return out, err
		}
		if !created { // 이미 이어져 있다: 할 일이 없으니 실패가 아니라 건너뜀이다
			return reject(LearnRejectSkipped)
		}
		out.links = append(out.links, l)
	default:
		return reject(LearnRejectInvalid)
	}
	for i, k := range out.keys {
		out.keys[i] = learnKeyHash(k)
	}
	return out, nil
}

// learnKeyHash is the key an item leaves in the ledger line's notes: the first 16 hex digits of the SHA-256 of its
// raw key, so a title's _, %, " or \ cannot make the later LIKE lookup (learnUndoneTx) miss or match wrongly.
func learnKeyHash(raw string) string {
	h := sha256.Sum256([]byte(raw))
	return "k1|" + hex.EncodeToString(h[:8])
}

// learnSaveInput is the save an add or a supersede item asks for, grounded in the session the agent read (host and
// session are required, as the words it stands on when it gives them). ok is false for a missing or unknown field.
// The entry check and the write policy are the save's own (SaveInput.prepare).
func learnSaveInput(runID string, it LearnItem, who Who) (SaveInput, bool) {
	scope, ok := place.ScopeOf(strings.TrimSpace(it.AppliesTo))
	title := strings.TrimSpace(it.Title)
	if !ok || scope == place.ScopeUnknown || it.Host == "" || it.Session == "" || it.MemoryKind == "" || title == "" || strings.TrimSpace(it.Body) == "" {
		return SaveInput{}, false
	}
	return SaveInput{Kind: it.MemoryKind, Title: title, Body: it.Body, Tags: it.Tags, Aliases: it.Aliases, Scope: scope, Topic: it.Topic,
		Source: Source{Kind: SourceSession, Ref: it.Host + ":" + it.Session, Excerpt: ClipRunes(MaskSecrets(learnQuote(it.Quote)), 300)},
		Who:    who, Session: it.Session}, true
}

// learnInPlaceFields is the update that gives cur, the memory a supersede item names and also writes over (it has the
// item's title), the fields besides the body the item gives (in, checked): the tags and the topic in place of
// its own, and new aliases before its own (as far as MaxAliases), as a new memory is found by the aliases of the
// one it replaced too. A field the item does not give stays, and an update that changes nothing makes no version.
func learnInPlaceFields(cur Memory, in SaveInput, basis string) UpdateInput {
	upd := UpdateInput{ID: cur.ID, Action: "edit", ExpectState: StateCurrent, Reason: "배우는 정리 대체: " + basis, Who: in.Who}
	if len(in.Tags) > 0 {
		upd.Tags = &in.Tags
	}
	if TopicKey(in.Topic) != "" {
		upd.Topic = &in.Topic
	}
	has := func(a string) bool {
		return slices.ContainsFunc(cur.Aliases, func(b string) bool { return Normalize(a) == Normalize(b) })
	}
	if slices.ContainsFunc(in.Aliases, func(a string) bool { return !has(a) }) {
		both, _ := NormalizeAliases(slices.Concat(in.Aliases, passing(cur.Aliases)))
		upd.Aliases = &both
	}
	return upd
}

// learnEditInput is the update an edit item asks for: only the fields given change. ok is false when it names
// none, or when the applies-to or the memory kind is not one the store knows.
func learnEditInput(runID string, it LearnItem, who Who, basis string) (UpdateInput, bool) {
	in := UpdateInput{ID: it.MemoryID, Action: "edit", ExpectState: StateCurrent, Reason: "배우는 정리 고침: " + basis, Who: who}
	any := false
	if it.MemoryID == "" {
		return in, false
	}
	if t := strings.TrimSpace(it.Title); t != "" {
		in.Title, any = &t, true
	}
	if it.Body != "" {
		b := it.Body
		in.Body, any = &b, true
	}
	if t := strings.TrimSpace(it.Topic); t != "" {
		in.Topic, any = &t, true
	}
	if it.MemoryKind != "" {
		if !validKind(it.MemoryKind) {
			return in, false
		}
		k := it.MemoryKind
		in.Kind, any = &k, true
	}
	if it.AppliesTo != "" {
		scope, ok := place.ScopeOf(strings.TrimSpace(it.AppliesTo))
		if !ok || scope == place.ScopeUnknown {
			return in, false
		}
		in.Scope, any = &scope, true
	}
	if len(it.Tags) > 0 {
		tags := it.Tags
		in.Tags, any = &tags, true
	}
	if it.Host != "" && it.Session != "" {
		in.Sources = []Source{{Kind: SourceSession, Ref: it.Host + ":" + it.Session}}
	}
	return in, any
}

// pinnedSupersededByTx is how many pinned memories were superseded by memory id.
func pinnedSupersededByTx(tx *sql.Tx, id string) int {
	var n int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM memories WHERE superseded_by=? AND state=? AND pinned=1`, id, StateSuperseded).Scan(&n)
	return n
}

// pinnedCountTx is how many of the memories ids are pinned now.
func pinnedCountTx(tx *sql.Tx, ids ...string) int {
	n := 0
	for _, id := range ids {
		if m, err := getTx(tx, id); err == nil && m.Pinned {
			n++
		}
	}
	return n
}

// learnUndoneTx says whether one of the item keys was applied by an earlier report whose change was reverted: the
// cleanup does not do again what a person or the conversation AI undid.
func learnUndoneTx(tx *sql.Tx, keys []string) (bool, error) {
	for _, k := range keys {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM ledger WHERE proposal_kind=? AND reverted_by<>'' AND notes LIKE ?`,
			ChangeLearnReport, `%"`+k+`"%`).Scan(&n); err != nil {
			return false, err
		}
		if n > 0 {
			return true, nil
		}
	}
	return false, nil
}

// LearnCountCoreDown is the counts key of the memories the run took out of the core, held against LearnMaxCoreDown.
const LearnCountCoreDown = "coredown"

const learnCoreDownSQL = `COALESCE(json_extract(counts, '$.` + LearnCountCoreDown + `'), 0)`

// learnReserveCoreTx holds n of the run's LearnMaxCoreDown core places in tx, so the limit holds over all the
// reports of one cleanup, not each call alone. An item rolled back to its SAVEPOINT gives them back. It gives
// LearnRejectCoreLimit when n do not fit, "" when held.
func learnReserveCoreTx(tx *sql.Tx, runID string, n int) string {
	res, err := tx.Exec(`UPDATE learn_runs SET counts=json_set(counts, '$.`+LearnCountCoreDown+`', `+learnCoreDownSQL+`+?)
		WHERE id=? AND `+learnCoreDownSQL+`+?<=?`, n, runID, n, LearnMaxCoreDown)
	if err != nil {
		return LearnRejectFailed
	}
	if k, _ := res.RowsAffected(); k != 1 {
		return LearnRejectCoreLimit
	}
	return ""
}

// learnChangedSQL is the run's held memory changes (counts LearnCountChanged), 0 before the first.
const learnChangedSQL = `COALESCE(json_extract(counts, '$.` + LearnCountChanged + `'), 0)`

// learnReserveChangesTx holds n of the run's LearnMaxChangedMemories memory changes in tx before they are made, so
// concurrent callers never hold more than the limit together (their transactions run one after the other). It
// gives LearnRejectChangeLimit when n do not fit, "" when they are held. An item rolled back to its SAVEPOINT gives
// them back with it.
func learnReserveChangesTx(tx *sql.Tx, runID string, n int) string {
	if n <= 0 {
		return ""
	}
	res, err := tx.Exec(`UPDATE learn_runs SET counts=json_set(counts, '$.`+LearnCountChanged+`', `+learnChangedSQL+`+?)
		WHERE id=? AND `+learnChangedSQL+`+?<=?`, n, runID, n, LearnMaxChangedMemories)
	if err != nil {
		return LearnRejectFailed
	}
	if k, _ := res.RowsAffected(); k != 1 {
		return LearnRejectChangeLimit
	}
	return ""
}

// learnLiveTx checks the memories a change touches: each is a current memory. It gives the reject reason or "". A
// memory holding the user's words is changed like any other: the change is told to the
// person at the next session start and reverted at a word.
func learnLiveTx(q querier, ids ...string) string {
	for _, id := range ids {
		m, err := getTx(q, id)
		if err != nil || m.State != StateCurrent {
			return LearnRejectNotLive
		}
	}
	return ""
}

func learnApplyReason(err error) string {
	switch {
	case errors.Is(err, ErrAutoSkip), errors.Is(err, ErrDuplicateProposal):
		return LearnRejectSkipped
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrForgotten):
		return LearnRejectNotLive
	case errors.Is(err, ErrRejected):
		return LearnRejectScreened
	case errors.Is(err, ErrCoreFull):
		return LearnRejectCoreFull
	case errors.Is(err, ErrUntrusted):
		return LearnRejectUntrusted
	case errors.Is(err, ErrNotAllowed), errors.Is(err, ErrProtected):
		return LearnRejectNotAllowed
	case errors.Is(err, ErrInvalid):
		return LearnRejectInvalid
	}
	return LearnRejectFailed
}

// learnBasis is the proposal body of a cleanup change: the run it came from and the agent's note.
func learnBasis(runID, note string) string {
	return strings.TrimSpace("배우는 정리 " + runID + "\n" + ClipRunes(MaskSecrets(note), 300))
}

// learnCorrection keeps a correction once. Its quote is the cleanup agent's reading of the session, so it is matched
// against the user's words in that session (userSaid, 명세 F-2): an item whose quote is not among them is rejected, as one
// whose session's record could not be read.
func (s *Store) learnCorrection(runID string, it LearnItem, o LearnOptions) string {
	quote := learnQuote(it.Quote)
	if it.Host == "" || it.Session == "" || quote == "" || it.Target != "" && !slices.Contains(TargetKinds, it.TargetKind) {
		return LearnRejectInvalid
	}
	if !userSaid(o, it.Host, it.Session, quote) {
		return LearnRejectQuote
	}
	injected := ""
	if it.Target != "" && it.TargetKind == TargetKindMemory {
		if _, err := s.Get(it.Target); err != nil {
			return LearnRejectNotLive
		}
		has, err := learnInjectedHas(s.db, it.Host, it.Session, it.Target, o.SkipAgent)
		if err != nil {
			return LearnRejectFailed
		}
		injected = "no"
		if has {
			injected = "yes"
		}
	}
	target := ""
	if it.Target != "" {
		target = it.TargetKind + ":" + it.Target
	}
	return s.learnOnce(runID, it.Host, it.Session, LearnCorrection, target, quote, func() error {
		return s.RecordCorrection(CorrectionInput{Quote: quote, Note: it.Note, Host: it.Host, Session: it.Session,
			TargetKind: it.TargetKind, Target: it.Target, Injected: injected})
	})
}

// learnOnce claims the key of the item (learnItemKey) in learn_applied and runs record; a key claimed before (any
// run) is already counted. When record fails the claim is given back so a later run may count it. A crash between
// the claim and the record loses that one count rather than counting it twice. A row an earlier version left under
// the old unsalted key (legacyLearnItemKey) counts as claimed too, so a re-sent item is not counted twice.
func (s *Store) learnOnce(runID, host, session, kind, target, quote string, record func() error) string {
	key, err := s.learnItemKey(host, session, kind, target, quote)
	if err != nil {
		return LearnRejectFailed
	}
	var old int
	if err := s.db.QueryRow(`SELECT count(*) FROM learn_applied WHERE item_key=?`, legacyLearnItemKey(host, session, kind, target, quote)).Scan(&old); err != nil {
		return LearnRejectFailed
	} else if old > 0 {
		return LearnRejectRepeat
	}
	res, err := s.db.Exec(`INSERT INTO learn_applied(item_key, run_id, applied_at) VALUES(?,?,?) ON CONFLICT(item_key) DO NOTHING`, key, runID, s.nowMs())
	if err != nil {
		return LearnRejectFailed
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return LearnRejectRepeat
	}
	if err := record(); err != nil {
		_, _ = s.db.Exec(`DELETE FROM learn_applied WHERE item_key=? AND run_id=?`, key, runID)
		return LearnRejectFailed
	}
	return ""
}

// learnItemKey is the idempotency key of a counted item: an HMAC with this DB's salt (utteranceSaltTx) of host, session, kind, target and quote, so the key keeps none of the user's words and a short
// quote cannot be guessed back from it by trying texts.
func (s *Store) learnItemKey(host, session, kind, target, quote string) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	salt, err := utteranceSaltTx(tx, true)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return kind + ":" + pieceHash(salt, "learn\x00"+strings.Join([]string{host, session, kind, target, quote}, "\x00")), nil
}

// legacyLearnItemKey is the key earlier versions kept: a plain SHA-256 of the same parts. Only looked up, never written.
func legacyLearnItemKey(host, session, kind, target, quote string) string {
	h := sha256.Sum256([]byte(strings.Join([]string{host, session, kind, target, quote}, "\x00")))
	return kind + ":" + hex.EncodeToString(h[:])
}

// learnQuote is an item's quote with its white space folded, less the mark the material puts before the user's words when
// the agent copied it too.
func learnQuote(quote string) string {
	return strings.TrimPrefix(strings.Join(strings.Fields(quote), " "), LearnTurnUser)
}

// userSaid says whether the person said quote (white space folded) in the session, whenever that was and whether or not
// it was in the material (o.Said). A record that cannot be read, or none, holds nothing.
func userSaid(o LearnOptions, host, session, quote string) bool {
	if o.Said == nil || quote == "" {
		return false
	}
	said, err := o.Said(host, session, quote)
	return err == nil && said
}
