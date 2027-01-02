package memory

import (
	"cmp"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/place"
)

// 배우는 정리의 결과 적용. 항목 검증(입구 검사·표 하나당 상한·상시 핵심 한도·멱등)은 이 파일에서만 한다. 표가 있는 일(자리, 한도,
// 교정)은 LearnReport가, 기억을 바꾸는 일은 ApplyLearn이 한다. ApplyLearn은 정리의 표를 읽지 않는다: 기억만 있고 정리의 실행이 없는
// DB에도 같은 규칙으로 적용한다.
//
// 기억을 바꾸는 항목(더하기·대체·고침·치움·pin·합침·주제·연결·갈라짐 정리)은 승인 없이 바로 적용되고, 보고 한 번이
// 변경 하나다: 한 트랜잭션에 항목마다 SAVEPOINT를 두고 원장 한 줄로 남아 Revert로 통째로 되돌린다. 표시를 닫는 일처럼
// 딸린 일도 그 트랜잭션에서 한다. 바뀐 것은 다음 사람 세션 시작의 「바뀐 것」으로 알리고 사람·대화 AI가 되돌린다. 교정은
// 기억을 바꾸지 않는 사건(correction)이다. 정리가 사용자에게 무엇을 묻는 길은 없다.
//
// 정리의 재료는 몇 분 전, 근거가 된 대화는 며칠 전의 것일 수 있다. 그 뒤에 남이 바꾼 기억은 건드리지 않고 그 항목만 버린다
// (learnBundle.outdated).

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
	LearnResolve    = "resolve"    // 갈라진 두 글을 합치거나 지금 글을 그대로 두고 표시를 닫기
	LearnCorrection = "correction" // 사용자가 AI를 고친 말
)

// LearnKinds are the result item kinds in the order a reader lists them.
var LearnKinds = []string{LearnAdd, LearnSupersede, LearnEdit, LearnRemove, LearnPin, LearnUnpin, LearnMerge, LearnTopic, LearnLink, LearnResolve, LearnCorrection}

// LearnCountPending is the counts key of the items given to the server whose result is not known (LearnItemResult.State).
const LearnCountPending = "pending"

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
	LearnRejectTopicTaken  = "topic_taken"       // 같은 적용 대상에 그 주제의 다른 기억이 있다
	LearnRejectSkipped     = "skipped"           // 할 일이 없다(이미 됨)거나 사람·대화 AI가 되돌린 같은 변경이다
	LearnRejectFailed      = "failed"            // 적용하다 오류가 났다

	LearnRejectStale          = "stale"            // 재료를 읽은 뒤에 남이 바꾼 기억이다
	LearnRejectNewer          = "newer"            // 근거로 댄 대화보다 나중에 쓴 글이 있다
	LearnRejectKeepNotAllowed = "keep_not_allowed" // 다른 기억에 밀린 글이 지금 글보다 나중이라 그대로 닫지 못한다
	LearnRejectMergeCheck     = "merge_check"      // 합친 글에 있어야 할 값이 빠졌거나 넣을 수 없는 값이 있다(MergeKeeps, MergeFollows)
	LearnRejectTooLong        = "too_long"         // 합친 규칙이나 결정이 MaxClaimRunes를 넘는다
	LearnRejectNoRoom         = "no_room"          // 이 항목을 적을 자리가 없다(Store.Room)

	// 기억이 이 DB와 서버에 나뉘어 있는 컴퓨터에서만 나온다(learn_space.go)
	LearnRejectOtherSpace = "other_space" // 합치거나 이을 기억이 서로 다른 곳에 있다
	LearnRejectReadOnly   = "read_only"   // 서버의 기억인데 이 컴퓨터는 서버에 쓸 수 없다
	LearnRejectTooLarge   = "too_large"   // 한 번에 보낼 수 있는 크기를 넘었다(LearnOptions.SendMax)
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
//	topic:      MemoryID, Topic (required). It takes no seat another memory holds (LearnRejectTopicTaken)
//	link:       MemoryID, OtherID (required); Note
//	resolve:    MemoryID, Split (its open mark, OpenSplits) (required), and either Title, Body or both (the current text with what
//	            the losing one adds, MergeKeeps; what it brought holds when LearnSplit.LostLater, MergeFollows; one not given stays) or
//	            Keep (the current text as it is; not with LostLater); Note. Only Keep, LostLater or not, when the losing text is not to be believed, or
//	            cannot be told to be (OtherText.Trust), and the current one is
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
	Split      string   `json:"split,omitempty"`
	Keep       bool     `json:"keep,omitempty"`
}

// LearnItemResult is what happened to one item. Detail says Reason in plain words, for the reasons an agent can act on: with
// LearnRejectMergeCheck it names the values. State is set instead of Applied and Reason for an item given to the server whose
// result is not known: LearnUnsent or LearnTaken. It is neither applied nor rejected, and must not be reported again.
type LearnItemResult struct {
	Index     int      `json:"index"`
	Kind      string   `json:"kind"`
	Applied   bool     `json:"applied"`
	Reason    string   `json:"reason,omitempty"`
	State     string   `json:"state,omitempty"`
	Detail    string   `json:"detail,omitempty"`
	LedgerIDs []string `json:"ledgerIds,omitempty"`
}

// LearnReportResult is the result of every item of one call, in order. Already says that the same late write (Store.Late) was
// applied before: then nothing was done now, there are no items, and ChangeID is its ledger line, "" when it had left none.
// Notice says in plain words what the State of the items that have one means.
type LearnReportResult struct {
	Items    []LearnItemResult `json:"items"`
	Already  bool              `json:"already,omitempty"`
	ChangeID string            `json:"changeId,omitempty"`
	Notice   string            `json:"notice,omitempty"`
}

// LearnReport checks and applies the cleanup agent's result items for ticket, at once and without a person's
// approval. An item takes one of the run's LearnMaxItems places before it is checked,
// whatever comes of it, across all calls with the ticket (concurrent ones too). It is rejected when it is invalid, fails
// the entry check or the write policy as any write does, targets a memory that is not current, was counted before (a
// correction of the same session, target and quote, under any ticket), quotes words the user did not say in
// the session, was reverted before (the same memory change of an earlier report: the cleanup does not do again what a person
// or the conversation AI undid), takes the core place of a sixth memory in this call (LearnMaxCoreDown), or would take
// the run's memory changes past LearnMaxChangedMemories. A correction is kept as an event. The items that change
// memories are one change, made by ApplyLearn with the share of the run's limits this call holds: a concurrent call
// does not get what this one has not given back yet. A memory changed since the run's first page was made, or whose text is
// newer than what the run read of the session the item names (LearnOptions.SpokeAt), is not touched.
//
// On a computer that is connected to a server each item goes to where its memory is (learnSpaceBatch), as a change of its own
// there; the limits of the run hold for both together.
//
// Each applied or rejected item adds to the run's counts. Only a live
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
	var batch, away []int // 기억을 바꾸는 항목: 이 DB의 것과 서버의 것. 저마다 한 트랜잭션에서 한 변경으로
	for i, it := range items {
		res := LearnItemResult{Index: i, Kind: it.Kind}
		if reason, err := s.learnTakePlace(r.id); err != nil {
			return out, err
		} else if reason != "" {
			res.Reason = reason
		} else if learnChangesMemory(it.Kind) {
			switch there, reason := s.learnWhere(it, o); {
			case reason != "":
				res.Reason, res.Detail = reason, learnReasonText(reason)
			case there:
				away = append(away, i)
			default:
				batch = append(batch, i)
			}
		} else {
			res.Reason = s.learnApply(r.id, it, o)
			res.Applied = res.Reason == ""
		}
		out.Items = append(out.Items, res)
	}
	if err := s.learnApplyBatch(r, items, batch, o, out.Items); err != nil {
		return out, err
	}
	if out.Notice, err = s.learnSpaceBatch(r, items, away, o, out.Items); err != nil {
		return out, err
	}
	for i, res := range out.Items {
		key := LearnCountRejected
		switch {
		case res.Applied:
			key = items[i].Kind
		case res.State != "":
			key = LearnCountPending
		}
		if _, err := s.db.Exec(`UPDATE learn_runs SET counts=json_set(counts, '$.'||?, COALESCE(json_extract(counts, '$.'||?),0)+1) WHERE id=?`,
			key, key, r.id); err != nil {
			return out, err
		}
	}
	s.recordLearnMetric(r.id, items, out.Items, away)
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
// kept). The items that change memories go through ApplyLearn.
func (s *Store) learnApply(runID string, it LearnItem, o LearnOptions) string {
	if it.Kind == LearnCorrection {
		return s.learnCorrection(runID, it, o)
	}
	return LearnRejectInvalid
}

// learnApplyBatch applies the memory items idx of items by ApplyLearn, with a share of the run's limits that it reserves
// before and gives back, as far as it was not used, after; results[i] gets each item's outcome.
//
// 몫은 적용과 다른 트랜잭션에서 잡는다. 그 사이에 꺼지면 몫이 쓰인 채로 남는다: 한도를 넘는 일은 없고 그 정리가 덜 바꿀 뿐이다.
func (s *Store) learnApplyBatch(r learnRun, items []LearnItem, idx []int, o LearnOptions, results []LearnItemResult) error {
	if len(idx) == 0 {
		return nil
	}
	batch := make([]LearnItem, len(idx))
	for k, i := range idx {
		batch[k] = items[i]
	}
	share, err := s.learnReserve(r.id, LearnUsed{Changes: learnMostChanges(batch...), CoreDown: LearnMaxCoreDown})
	if err != nil {
		return err
	}
	res, used, err := s.ApplyLearn(batch, LearnApply{Run: r.id, Since: learnReadAt(r.counts).Local, Changes: share.Changes, CoreDown: share.CoreDown,
		Evidence: s.lastWordAt(r, o)})
	back := s.learnGiveBack(r.id, LearnUsed{Changes: share.Changes - used.Changes, CoreDown: share.CoreDown - used.CoreDown})
	for k, i := range idx {
		one := res.Items[k]
		one.Index = i
		results[i] = one
	}
	return cmp.Or(err, back)
}

// lastWordAt is LearnApply.Evidence for the items of run: when the last of the words it was given of the session was said
// (learnGivenUntil). Words after those did not ground its items. 0 when it cannot be told.
func (s *Store) lastWordAt(run learnRun, o LearnOptions) func(host, session string) int64 {
	return func(host, session string) int64 {
		if o.SpokeAt == nil {
			return 0
		}
		until, err := learnGivenUntil(s.db, run, host, session)
		if err != nil {
			return 0
		}
		at, err := o.SpokeAt(host, session, until)
		if err != nil {
			return 0
		}
		return at
	}
}

// learnGivenUntil is up to when the material of run held the words of session: a session too long for one run is given in part.
// It is the cutoff of run for a session it gave nothing of.
func learnGivenUntil(q querier, run learnRun, host, session string) (int64, error) {
	var at, read int64
	err := q.QueryRow(`SELECT given_at, read_at FROM learn_reads WHERE host=? AND session=? AND run_id=?`, host, session, run.id).Scan(&at, &read)
	// 실었지만 읽지 못한 세션과 다시 청한 쪽에서 잃은 세션은 앞의 실행이 읽은 데(read_at, 없으면 0)가 적혀 있다.
	if errors.Is(err, sql.ErrNoRows) || err == nil && at <= read {
		return run.cutoffAt, nil
	}
	return at, err
}

// LearnApply is what ApplyLearn is told beside the items.
type LearnApply struct {
	// Run is the id of the cleanup run. The basis of the ledger line names it, and that tells the lines of one run.
	Run string
	// Connection is the connection the report came by (Who.Connection), "" for a report of this computer.
	Connection string
	// Since is where this DB was (Clock) before the material was read. An item is not applied to a memory that something else
	// than Run changed after it, nor, when the epoch is another, to any memory there was. Without an epoch nothing is held
	// against it.
	Since Position
	// Changes and CoreDown are how many memories the items may change and how many of them they may take out of the core.
	Changes, CoreDown int
	// Evidence is when the last words of a session were said (Unix ms), 0 when that is not known. An item that names a session
	// is not applied to a memory whose text is newer. It is called before the transaction; nil knows no session.
	Evidence func(host, session string) int64
	// Memories are the ids of the memories the items make, one for each item ("" where the item makes none, or one of its own).
	// An id that is taken, or was forgotten, makes none. They are for a late write (Store.Late): without one they are ErrInvalid.
	Memories []string
}

func (o LearnApply) who() Who {
	return Who{Actor: ActorAutomation, Channel: ChannelLearnReport, Connection: o.Connection}
}

// LearnUsed is how much of the limits of LearnApply the applied items took.
type LearnUsed struct {
	Changes  int `json:"changes"`
	CoreDown int `json:"coreDown"`
}

// ApplyLearn applies the items of a cleanup that change memories as one change: one transaction with a SAVEPOINT for each
// item, so one that is rejected or fails is undone alone, and one ledger line of the cleanup's channel (ChannelLearnReport) for
// the rest, which a revert undoes whole. The marks the items settle are closed in that transaction too. It
// reads no table of the cleanup: the caller says which run it is and what the run may still change. An error means that nothing
// was applied.
//
// With Store.Late the items are applied once however often they come, also when none of them could be: a second call does
// nothing and says so (LearnReportResult.Already), without saying what was used. The id of the ledger line is then Late.Op.
//
// A store with a Room asks it for each item, and RemovalRoom, where there is one, for a removal: an item that does not fit
// is rejected (LearnRejectNoRoom) and the others go on. What ends the bundle asks no Room (learnLineRoom).
func (s *Store) ApplyLearn(items []LearnItem, o LearnApply) (LearnReportResult, LearnUsed, error) {
	out := LearnReportResult{Items: make([]LearnItemResult, len(items))}
	for i, it := range items {
		out.Items[i] = LearnItemResult{Index: i, Kind: it.Kind, Reason: LearnRejectFailed}
	}
	if strings.TrimSpace(o.Run) == "" { // 이름 없는 실행의 줄은 서로 가를 수 없다
		return out, LearnUsed{}, fmt.Errorf("%w: a cleanup without a run id", ErrInvalid)
	}
	if len(o.Memories) > 0 && (s.Late == nil || len(o.Memories) != len(items)) {
		return out, LearnUsed{}, fmt.Errorf("%w: %d memory ids for %d items", ErrInvalid, len(o.Memories), len(items))
	}
	if len(items) == 0 && s.Late == nil {
		return out, LearnUsed{}, nil
	}
	if l := s.Late; l != nil {
		defer func(id string) { l.Memory = id }(l.Memory)
	}
	said := o.saidAt(items)
	var b *learnBundle
	err := s.onceTx(func(tx *sql.Tx) (err error) {
		if b, err = s.newLearnBundle(tx, items, said, o); err != nil {
			return err
		}
		defer b.cs.close(tx)
		for i := range items {
			if err := b.item(i); err != nil {
				return err
			}
		}
		return b.finish()
	}, s.learnLineRoom)
	if err != nil {
		if b != nil { // 이미 거절된 항목은 제 까닭을 지닌다
			for i, r := range b.results {
				if !r.Applied && r.Reason != "" {
					out.Items[i] = r
				}
			}
		}
		return out, LearnUsed{}, err
	}
	if was := s.Late.again(); was != nil {
		return LearnReportResult{Items: []LearnItemResult{}, Already: true, ChangeID: was.ChangeID}, LearnUsed{}, nil
	}
	s.recordLinked(b.links)
	out.Items = b.results
	return out, b.used, nil
}

// saidAt is when the last words of the session each item names were said, 0 where that is not known.
func (o LearnApply) saidAt(items []LearnItem) []int64 {
	out := make([]int64, len(items))
	if o.Evidence == nil {
		return out
	}
	known := map[[2]string]int64{}
	for i, it := range items {
		if it.Host == "" || it.Session == "" {
			continue
		}
		key := [2]string{it.Host, it.Session}
		if _, ok := known[key]; !ok {
			known[key] = o.Evidence(it.Host, it.Session)
		}
		out[i] = known[key]
	}
	return out
}

// learnLineRoom is Room for the end of a bundle: the ledger line, the marks it closes and the record of a late write. It asks for
// the disk's last reserve only (RemovalRoom), and for nothing where there is none.
//
// 항목은 저마다 물었고, 한 묶음의 항목 수가 묶여 있어 끝에서 넘는 양도 정해져 있다. 여기서 다시 물으면 다 들어간 묶음이 통째로 거절되고,
// 늦은 쓰기면 다시 올 때마다 그렇다. 표시의 여유(markSlack)로는 모자란다: 원장 줄은 고치기 전의 글을 모두 담는다.
func (s *Store) learnLineRoom(used int64) error {
	if s.RemovalRoom == nil {
		return nil
	}
	return s.RemovalRoom(used)
}

// learnBundle is one ApplyLearn in its transaction.
type learnBundle struct {
	s       *Store
	tx      *sql.Tx
	cs      *changeSet
	who     Who
	items   []LearnItem
	said    []int64
	o       LearnApply
	results []LearnItemResult
	used    LearnUsed

	// moved are the memories something else than this run changed, or brought in, after o.Since; anew says that the numbers since then are lost
	// (another epoch), so that any of them may have been.
	moved map[string]bool
	anew  bool
	// timed says that an item asks when a text was written. texts are those times, of memories as they were before this run
	// changed them; ours has the version each memory had before the earlier reports of this run (0: they made it).
	timed bool
	texts map[string]int64
	ours  map[string]int

	applied []int
	keys    []string
	settled []string
	posts   []updatePost
	links   []Link
	closed  []string
}

func (s *Store) newLearnBundle(tx *sql.Tx, items []LearnItem, said []int64, o LearnApply) (*learnBundle, error) {
	b := &learnBundle{s: s, tx: tx, cs: beginChange(tx), who: o.who(), items: items, said: said, o: o,
		results: make([]LearnItemResult, len(items)), moved: map[string]bool{}, texts: map[string]int64{}}
	for i, it := range items {
		b.timed = b.timed || said[i] > 0 || it.Kind == LearnResolve
	}
	if o.Since.Epoch == "" {
		return b, nil
	}
	var epoch string
	if err := tx.QueryRow(`SELECT epoch FROM space_clock WHERE id=1`).Scan(&epoch); err != nil {
		return nil, err
	}
	if b.anew = epoch != o.Since.Epoch; b.anew {
		return b, nil
	}
	lines, err := ledgerLinesTx(tx, `id IN (SELECT id FROM changed WHERE kind=? AND seq>?) AND NOT (proposal_kind=? AND basis=?)`,
		ChangedLedger, o.Since.Seq, ChangeLearnReport, learnBasis(o.Run, ""))
	if err != nil {
		return nil, err
	}
	for _, e := range lines {
		for _, id := range e.Targets {
			b.moved[id] = true
		}
	}
	came, err := importedSinceTx(tx, o.Since)
	if err != nil {
		return nil, err
	}
	for _, id := range came {
		b.moved[id] = true
	}
	return b, nil
}

// item applies item i under a SAVEPOINT of its own. One that is rejected or fails leaves nothing behind.
func (b *learnBundle) item(i int) error {
	it, l := b.items[i], b.s.late(b.tx)
	if l != nil {
		if l.Memory = ""; len(b.o.Memories) > 0 {
			l.Memory = b.o.Memories[i]
		}
	}
	answer := "" // 버린 항목의 기억이 op의 답으로 남지 않게 한다. 원장 줄은 묶음 끝에 하나뿐이라 물릴 것이 없다
	if l != nil {
		answer = l.run.main
	}
	if _, err := b.tx.Exec(`SAVEPOINT learn_item`); err != nil {
		return err
	}
	mark := b.cs.mark()
	got, err := b.applyWatched(it, b.said[i])
	if err != nil {
		got.reason = learnApplyReason(err)
	}
	b.results[i] = LearnItemResult{Index: i, Kind: it.Kind, Applied: got.reason == "", Reason: got.reason, Detail: got.detail}
	if got.reason != "" {
		if b.results[i].Detail == "" {
			b.results[i].Detail = learnReasonText(got.reason)
		}
		if _, err := b.tx.Exec(`ROLLBACK TO learn_item`); err != nil {
			return err
		}
		b.cs.rollbackTo(mark)
		if l != nil {
			l.run.main = answer
		}
	} else {
		b.applied = append(b.applied, i)
		b.used.Changes += got.changes
		b.used.CoreDown += got.coreDown
		b.closed = append(b.closed, got.closed...)
		b.keys = append(b.keys, got.keys...)
		b.posts = append(b.posts, got.posts...)
		b.links = append(b.links, got.links...)
		if got.settled != "" {
			b.settled = append(b.settled, got.settled)
		}
	}
	_, err = b.tx.Exec(`RELEASE learn_item`)
	return err
}

// applyWatched is apply with what can be told only once the item is written: whether there is room for it, and whether it
// touched a memory it may not that it had not named, such as the one it put out of its topic seat.
func (b *learnBundle) applyWatched(it LearnItem, said int64) (learnApplied, error) {
	room := b.s.Room
	switch {
	case it.Kind == LearnRemove && b.s.RemovalRoom != nil:
		room = b.s.RemovalRoom
	case it.Kind == LearnResolve && it.Keep:
		room = b.s.markRoom
	}
	fits, err := b.s.watchTx(b.tx, func(used int64) error {
		if err := room(used); err != nil {
			return noRoom{err}
		}
		return nil
	})
	if err != nil {
		return learnApplied{}, err
	}
	var from int64
	if err := b.tx.QueryRow(`SELECT COALESCE(MAX(rowid),0) FROM memory_versions`).Scan(&from); err != nil {
		return learnApplied{}, err
	}
	got, err := b.apply(it, said)
	if err != nil || got.reason != "" {
		return got, err
	}
	wrote, err := memoriesWrittenTx(b.tx, from)
	if err != nil {
		return got, err
	}
	if got.reason, err = b.outdated(said, wrote...); err != nil || got.reason != "" {
		return got, err
	}
	return got, fits()
}

// memoriesWrittenTx are the memories with a version whose row came after row. The numbers of the changes (schema9.go) say too much
// here: closing a mark or a link gives the memory at its other end one too, though nothing of it changed.
func memoriesWrittenTx(tx *sql.Tx, row int64) (ids []string, err error) {
	rows, err := tx.Query(`SELECT DISTINCT memory_id FROM memory_versions WHERE rowid>?`, row)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// outdated says why an item that stands on words last said at said (0: not known) may not touch the memories ids: one was
// changed by something else since the material was read (LearnRejectStale), or its text is newer than those words
// (LearnRejectNewer). "" when it may. What this run changed itself is in the way of neither.
func (b *learnBundle) outdated(said int64, ids ...string) (string, error) {
	for _, id := range ids {
		if id == "" || slices.Contains(b.cs.created, id) {
			continue
		}
		if b.anew || b.moved[id] {
			return LearnRejectStale, nil
		}
		if !b.timed {
			continue
		}
		// 근거가 없는 항목이라도 그 글의 때를 적어 둔다: 이 항목이 글을 고치고 나면 뒤의 항목이 앞의 때를 알 길이 없다.
		if at, err := b.textAt(id); err != nil {
			return "", err
		} else if said > 0 && at > said {
			return LearnRejectNewer, nil
		}
	}
	return "", nil
}

// textAt is when the text of memory id was written, as it was before this run changed it: 0 for a memory the run made.
//
// 이 실행의 앞 보고가 글을 고쳤으면 그 앞의 버전이 처음 적힌 때다. 그 버전을 같은 글로 다시 저장한 때까지는 보지 않는다.
func (b *learnBundle) textAt(id string) (int64, error) {
	if at, ok := b.texts[id]; ok {
		return at, nil
	}
	if b.ours == nil {
		b.ours = map[string]int{}
		lines, err := ledgerLinesTx(b.tx, `proposal_kind=? AND basis=?`, ChangeLearnReport, learnBasis(b.o.Run, ""))
		if err != nil {
			return 0, err
		}
		for _, e := range lines { // 새것부터다: 가장 먼저 남긴 줄의 것이 남는다
			for _, m := range e.Before.Memories {
				b.ours[m.ID] = m.Version
			}
			for _, made := range e.Before.Created {
				b.ours[made] = 0
			}
		}
	}
	m, err := getTx(b.tx, id)
	if err != nil {
		return 0, err
	}
	at := int64(0)
	version, changed := b.ours[id]
	if changed && version > 0 {
		old, err := otherTextTx(b.tx, id, version)
		if err != nil {
			return 0, err
		}
		at = old.At
		changed = !SameText(Content{Title: old.Title, Body: old.Body}, ContentOf(m))
	}
	if !changed {
		times, err := bundleTimesTx(b.tx, m)
		if err != nil {
			return 0, err
		}
		at = times.TextAt
	}
	b.texts[id] = at
	return at, nil
}

// finish writes the one ledger line of the applied items and does what they do beside it.
func (b *learnBundle) finish() error {
	if len(b.applied) == 0 {
		return nil
	}
	id, err := b.s.finishChangeTx(b.tx, b.cs, Change{Kind: ChangeLearnReport, Basis: learnBasis(b.o.Run, ""), Summary: strings.Join(b.settled, "\n"),
		Notes: map[string]any{learnNoteItems: b.keys}}, b.who)
	if err != nil {
		return err
	}
	b.cs.close(b.tx) // 아래의 일은 이 변경의 것이 아니다
	for _, i := range b.applied {
		b.results[i].LedgerIDs = []string{id}
	}
	for _, p := range b.posts {
		if err := b.s.settleUpdateTx(b.tx, p); err != nil {
			return err
		}
	}
	for _, id := range b.closed {
		if err := b.s.closeFlagsTx(b.tx, id, StateSuperseded); err != nil {
			return err
		}
	}
	if l := b.s.late(b.tx); l != nil {
		return l.run.collect()
	}
	return nil
}

// How a cleanup settled a mark of split texts (audit_flags.resolution).
const (
	splitMerged = "merged" // 밀린 글의 새 내용을 지금 글에 더했다
	splitKept   = "kept"   // 더할 것이 없어 지금 글을 그대로 두었다
)

// learnDetailRunes is the most characters of LearnItemResult.Detail that come out of the texts of memories.
const learnDetailRunes = 1000

// learnNoteItems is the notes key of a report's ledger line listing what each applied item changed (learnItemKeys):
// an item a person reverted is not applied again (learnUndoneTx).
const learnNoteItems = "items"

// learnApplied is what one memory item did in the report's transaction, or why it did not (reason).
type learnApplied struct {
	reason string
	detail string // reason을 말한 것. 비면 learnReasonText
	keys   []string
	posts  []updatePost
	links  []Link
	// closed are the memories the item superseded: their conflict marks close once the ledger line is written (closeFlagsTx).
	closed []string
	// settled says, for the ledger line, how the item settled a mark of split texts: a line about a text that stays has no diff.
	settled string
	// changes is how many memories the item changed (LearnMaxChangedMemories), and coreDown how many pinned ones it took out
	// of the core (LearnMaxCoreDown).
	changes, coreDown int
}

// apply checks and applies one memory item, which stands on words last said at said (0: not known).
func (b *learnBundle) apply(it LearnItem, said int64) (learnApplied, error) {
	s, tx, who := b.s, b.tx, b.who
	var out learnApplied
	reject := func(r string) (learnApplied, error) { out.reason = r; return out, nil }
	basis := learnBasis(b.o.Run, it.Note)
	// barred says whether an earlier report's change of one of out.keys, or of the keys also, was reverted: then this item is
	// not done again. The ledger holds the keys hashed (learnKeyHash). It then says whether the item may touch the
	// memories it names (outdated).
	barred := func(names []string, also ...string) (bool, error) {
		var look []string
		for _, k := range slices.Concat(out.keys, also) {
			look = append(look, learnKeyHash(k))
			if strings.HasPrefix(k, "stale|") { // 0.22의 낡음 줄은 해시 없이 남았다
				look = append(look, k)
			}
		}
		undone, err := learnUndoneTx(tx, look)
		if undone {
			out.reason = LearnRejectSkipped
		} else if err == nil {
			out.reason, err = b.outdated(said, names...)
		}
		return out.reason != "", err
	}
	// takeCore holds n of the places of memories leaving the core. It says whether there were as many left; the reason is
	// set when not.
	takeCore := func(n int) bool {
		if n > 0 && b.used.CoreDown+out.coreDown+n > b.o.CoreDown {
			out.reason = LearnRejectCoreLimit
			return false
		}
		out.coreDown += max(n, 0)
		return true
	}
	// takeOutOfCore holds the places of the pinned memories among ids.
	takeOutOfCore := func(ids ...string) bool { return takeCore(pinnedCountTx(tx, ids...)) }
	// takeChanges holds n of the memory changes left, as takeCore does.
	takeChanges := func(n int) bool {
		if b.used.Changes+out.changes+n > b.o.Changes {
			out.reason = LearnRejectChangeLimit
			return false
		}
		out.changes += n
		return true
	}
	// stands says whether memory id is still current after what the item wrote. It is not when a later memory held the topic
	// seat it came to.
	stands := func(id string) (Memory, bool, error) {
		m, err := getTx(tx, id)
		if err == nil && m.State != StateCurrent {
			out.reason = LearnRejectStale
		}
		return m, out.reason == "", err
	}
	if !learnSound(it) {
		return reject(LearnRejectInvalid)
	}
	switch it.Kind {
	case LearnAdd, LearnSupersede:
		in, _ := learnSaveInput(it, who)
		changes := 1
		if it.Kind == LearnSupersede {
			if reason := learnLiveTx(tx, it.MemoryID); reason != "" {
				return reject(reason)
			}
			out.keys = []string{"supersede|" + it.MemoryID}
			in.Supersedes = []string{it.MemoryID}
		} else {
			out.keys = []string{"add|" + in.Scope + "|" + TitleKey(in.Title)}
		}
		if no, err := barred(in.Supersedes); err != nil || no {
			return out, err
		}
		given, err := learnPrepare(&in)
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
			if out.reason, err = b.outdated(said, at); err != nil || out.reason != "" {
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
		if !takeChanges(changes) {
			return out, nil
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
		if _, ok, err := stands(id); err != nil || !ok {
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
		upd, _ := learnEditInput(it, who, basis)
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
		if no, err := barred([]string{it.MemoryID}); err != nil || no {
			return out, err
		}
		if !takeChanges(1) {
			return out, nil
		}
		if upd.onlyLabels(before) { // 주제나 태그만 바꾼 것은 글을 확인한 것도, 그 글을 함께 말한 것도 아니다(topic 항목과 같다)
			upd.labels, upd.Sources = true, nil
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
		if after, ok, err := stands(it.MemoryID); err != nil || !ok {
			return out, err
		} else if before.Pinned && !after.Pinned && !takeCore(1) { // 범위·종류·본문을 바꿔 핵심에서 빠졌다
			return out, nil
		}
		out.posts = append(out.posts, *post)
	case LearnRemove:
		if reason := learnLiveTx(tx, it.MemoryID); reason != "" {
			return reject(reason)
		}
		out.keys = []string{"remove|" + it.MemoryID}
		if no, err := barred([]string{it.MemoryID}, "stale|"+it.MemoryID); err != nil || no { // 0.22의 낡음(stale) 줄도 같은 변경이다
			return out, err
		}
		if !takeOutOfCore(it.MemoryID) {
			return out, nil
		}
		if !takeChanges(1) {
			return out, nil
		}
		removed := StateRemoved
		_, post, err := s.update(tx, UpdateInput{ID: it.MemoryID, State: &removed, Action: StateRemoved, ExpectState: StateCurrent,
			Reason: learnRemoveHead + basis, Who: who})
		if err != nil {
			return out, err
		}
		if post != nil {
			out.posts = append(out.posts, *post)
		}
	case LearnPin, LearnUnpin:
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
		if no, err := barred([]string{it.MemoryID}); err != nil || no {
			return out, err
		}
		if !on && !takeOutOfCore(it.MemoryID) {
			return out, nil
		}
		if _, err := checkWrite(who, OpPin, m.Trust); err != nil {
			return out, err
		}
		if !takeChanges(1) {
			return out, nil
		}
		if err := pinTx(tx, &m, on, who, s.nowMs()); err != nil {
			return out, err
		}
	case LearnMerge:
		if reason := learnLiveTx(tx, append([]string{it.MemoryID}, it.Absorb...)...); reason != "" {
			return reject(reason)
		}
		for _, id := range it.Absorb {
			out.keys = append(out.keys, "merge|"+it.MemoryID+"|"+id)
		}
		if no, err := barred(append([]string{it.MemoryID}, it.Absorb...)); err != nil || no {
			return out, err
		}
		if !takeOutOfCore(it.Absorb...) {
			return out, nil
		}
		if !takeChanges(len(it.Absorb)) {
			return out, nil
		}
		for _, id := range it.Absorb {
			if err := s.supersedeInTx(tx, id, it.MemoryID, "배우는 정리 합침: "+basis, who); err != nil {
				return out, err
			}
		}
		out.closed = slices.Clone(it.Absorb)
	case LearnTopic:
		topic := strings.TrimSpace(it.Topic)
		if reason := learnLiveTx(tx, it.MemoryID); reason != "" {
			return reject(reason)
		}
		m, err := getTx(tx, it.MemoryID)
		if err != nil {
			return out, err
		}
		if m.Topic != "" {
			return reject(LearnRejectHasTopic)
		}
		out.keys = []string{"topic|" + it.MemoryID + "|" + TopicKey(topic)}
		if no, err := barred([]string{it.MemoryID}); err != nil || no {
			return out, err
		}
		// 주제를 다는 일이 다른 기억을 대체하면 안 된다: 항목은 어느 기억이 밀려나는지 말하지 않는다.
		m.Topic = TopicKey(topic)
		if taken, err := seatTakenTx(tx, m); err != nil {
			return out, err
		} else if taken {
			return reject(LearnRejectTopicTaken)
		}
		if !takeChanges(1) {
			return out, nil
		}
		_, post, err := s.update(tx, UpdateInput{ID: it.MemoryID, Topic: &topic, Action: "edit", ExpectState: StateCurrent,
			Reason: "배우는 정리 주제: " + basis, Who: who, labels: true})
		if err != nil {
			return out, err
		}
		if post != nil {
			out.posts = append(out.posts, *post)
		}
	case LearnLink:
		if ScreenEntry([]string{it.Note}, nil) != nil { // 쪽지는 기억과 함께 보이는 글이다(Link와 같은 입구 검사)
			return reject(LearnRejectScreened)
		}
		if reason := learnLiveTx(tx, it.MemoryID, it.OtherID); reason != "" {
			return reject(reason)
		}
		a, z := pair(it.MemoryID, it.OtherID)
		out.keys = []string{"link|" + a + "|" + z}
		if no, err := barred([]string{it.MemoryID, it.OtherID}); err != nil || no {
			return out, err
		}
		l, created, err := linkTx(tx, LinkInput{From: it.MemoryID, To: it.OtherID, Note: it.Note, Origin: LinkOriginRetro, OriginRef: b.o.Run}, s.nowMs())
		if err != nil {
			return out, err
		}
		if !created { // 이미 이어져 있다: 할 일이 없으니 실패가 아니라 건너뜀이다
			return reject(LearnRejectSkipped)
		}
		out.links = append(out.links, l)
	case LearnResolve:
		title, body := strings.TrimSpace(it.Title), it.Body
		if reason := learnLiveTx(tx, it.MemoryID); reason != "" {
			return reject(reason)
		}
		// 되돌린 것인지는 표시보다 먼저 본다: 되돌리면 표시가 다시 열려도 정리는 그것을 또 닫지 않는다.
		out.keys = []string{resolveKey(it.Split)}
		if no, err := barred([]string{it.MemoryID}); err != nil || no {
			return out, err
		}
		marks, err := openSplitsTx(tx, ` AND id=? AND memory_id=?`, it.Split, it.MemoryID)
		if err != nil {
			return out, err
		}
		if len(marks) == 0 {
			return reject(LearnRejectNotLive)
		}
		if !takeChanges(1) {
			return out, nil
		}
		mark := marks[0]
		before, err := getTx(tx, it.MemoryID)
		if err != nil {
			return out, err
		}
		lost, base, no, err := mergeSides(tx, mark, before)
		if err != nil {
			return out, err
		}
		at, err := b.textAt(it.MemoryID)
		if err != nil {
			return out, err
		}
		later := lostIsLater(mark, lost, at)
		if it.Keep {
			if _, err := checkWrite(who, OpEdit, before.Trust); err != nil {
				return out, err
			}
			if later && no != LearnRejectUntrusted { // 믿을 수 없는 글은 나중에 썼어도 지금 글을 이기지 못한다
				return reject(LearnRejectKeepNotAllowed)
			}
			// 바뀌는 글이 없어도 원장 줄은 남는다.
			if err := noteBeforeTx(tx, it.MemoryID); err != nil {
				return out, err
			}
			out.settled = "갈라짐 표시 " + mark.ID + " 닫음: 지금 글을 그대로 둠"
			if _, err := s.settleSplitTx(tx, mark.ID, splitKept); err != nil {
				return out, err
			}
			break
		}
		if no != "" {
			if no == LearnRejectUntrusted {
				out.detail = i18n.T("learn.reject.untrusted_split")
			}
			return reject(no)
		}
		if title == "" {
			title = before.Title
		}
		if strings.TrimSpace(body) == "" {
			body = before.Body
		}
		if CheckClaim(before.Kind, body) != nil {
			return reject(LearnRejectTooLong)
		}
		if err := cmp.Or(ScreenShape(title, body, false), ScreenEntry([]string{title, body}, nil)); err != nil {
			return out, err
		}
		now, other, merged := before.Title+"\n"+before.Body, lost.Title+"\n"+lost.Body, title+"\n"+body
		if later {
			err = MergeFollows(base.Title+"\n"+base.Body, now, other, merged)
		} else {
			err = MergeKeeps(base.Title+"\n"+base.Body, now, other, merged)
		}
		if err != nil {
			out.detail = ClipRunes(err.Error(), learnDetailRunes)
			return reject(LearnRejectMergeCheck)
		}
		_, post, err := s.update(tx, UpdateInput{ID: it.MemoryID, Title: &title, Body: &body, Action: "edit", ExpectState: StateCurrent,
			Reason: "배우는 정리 갈라진 글 합침: " + basis, Who: who, merges: true})
		if err != nil {
			return out, err
		}
		if post == nil { // 지금 글과 같다: 그대로 두고 닫는 것은 Keep이다
			return reject(LearnRejectSkipped)
		}
		out.posts = append(out.posts, *post)
		if after, ok, err := stands(it.MemoryID); err != nil || !ok {
			return out, err
		} else if before.Pinned && !after.Pinned && !takeCore(1) { // 글이 길어져 핵심에서 빠졌다
			return out, nil
		}
		out.settled = "갈라짐 표시 " + mark.ID + " 닫음: 두 글을 합침"
		if _, err := s.settleSplitTx(tx, mark.ID, splitMerged); err != nil {
			return out, err
		}
	default:
		return reject(LearnRejectInvalid)
	}
	for i, k := range out.keys {
		out.keys[i] = learnKeyHash(k)
	}
	return out, nil
}

// learnSound says whether the item has the fields its kind needs (LearnItem), as far as that is told without a memory.
func learnSound(it LearnItem) bool {
	if it.Kind != LearnAdd && it.MemoryID == "" {
		return false
	}
	switch it.Kind {
	case LearnAdd, LearnSupersede:
		_, ok := learnSaveInput(it, Who{})
		return ok
	case LearnEdit:
		_, ok := learnEditInput(it, Who{}, "")
		return ok
	case LearnRemove, LearnPin, LearnUnpin:
		return true
	case LearnMerge:
		return len(it.Absorb) > 0 && len(it.Absorb) <= learnMaxAbsorb && !slices.Contains(it.Absorb, it.MemoryID) && len(uniq(it.Absorb)) == len(it.Absorb)
	case LearnTopic:
		return strings.TrimSpace(it.Topic) != ""
	case LearnLink:
		return it.OtherID != "" && it.MemoryID != it.OtherID
	case LearnResolve:
		return it.Split != "" && it.Keep == (strings.TrimSpace(it.Title) == "" && strings.TrimSpace(it.Body) == "")
	}
	return false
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
func learnSaveInput(it LearnItem, who Who) (SaveInput, bool) {
	scope, ok := place.ScopeOf(strings.TrimSpace(it.AppliesTo))
	title := strings.TrimSpace(it.Title)
	if !ok || scope == place.ScopeUnknown || it.Host == "" || it.Session == "" || it.MemoryKind == "" || title == "" || strings.TrimSpace(it.Body) == "" {
		return SaveInput{}, false
	}
	return SaveInput{Kind: it.MemoryKind, Title: title, Body: it.Body, Tags: it.Tags, Aliases: it.Aliases, Scope: scope, Topic: it.Topic,
		Source: Source{Kind: SourceSession, Ref: it.Host + ":" + it.Session, Excerpt: ClipRunes(MaskSecrets(learnQuote(it.Quote)), 300)},
		Who:    who, Session: it.Session}, true
}

// learnPrepare is the entry check and the write policy for the save in of an add or a supersede item.
func learnPrepare(in *SaveInput) (givenLifecycle, error) {
	if err := cmp.Or(CheckClaim(in.Kind, in.Body), ScreenShape(in.Title, in.Body, false)); err != nil {
		return givenLifecycle{}, err
	}
	return in.prepare()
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
func learnEditInput(it LearnItem, who Who, basis string) (UpdateInput, bool) {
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

// onlyLabels says whether the update of an edit item leaves m's text, kind and place as they are: at most its topic and its
// tags change.
func (in UpdateInput) onlyLabels(m Memory) bool {
	same := func(given *string, now string) bool { return given == nil || BodyKey(*given) == BodyKey(now) }
	return same(in.Title, m.Title) && same(in.Body, m.Body) && same(in.Kind, m.Kind) && same(in.Scope, m.Scope)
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
func learnUndoneTx(tx querier, keys []string) (bool, error) {
	if l, ok := tx.(*splitLedger); ok {
		return slices.ContainsFunc(keys, func(k string) bool { return l.undone[k] }), nil
	}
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

// learnMostChanges is the most memories items can change (LearnMaxChangedMemories): a link changes the version of none.
func learnMostChanges(items ...LearnItem) (n int) {
	for _, it := range items {
		switch it.Kind {
		case LearnMerge:
			n += min(len(it.Absorb), learnMaxAbsorb)
		case LearnSupersede:
			n += 2
		case LearnLink:
		default:
			n++
		}
	}
	return n
}

// learnReserve takes want of the run's limits, or as much as is left. It counts it as used at once, so reports that run
// together never have more than the limits between them.
//
// 이 DB에 적용하는 묶음은 핵심의 남은 몫을 통째로 잡는다. 어느 항목이 핵심을 내릴지는 적용해 봐야 알고, 쓰지 않은 것은 바로 돌려준다.
func (s *Store) learnReserve(runID string, want LearnUsed) (share LearnUsed, err error) {
	err = s.learnShare(runID, func(held LearnUsed) LearnUsed {
		share = LearnUsed{Changes: min(want.Changes, max(0, LearnMaxChangedMemories-held.Changes)), CoreDown: min(want.CoreDown, max(0, LearnMaxCoreDown-held.CoreDown))}
		return LearnUsed{Changes: held.Changes + share.Changes, CoreDown: held.CoreDown + share.CoreDown}
	})
	return share, err
}

// learnGiveBack gives back what was reserved (learnReserve) and not used.
func (s *Store) learnGiveBack(runID string, unused LearnUsed) error {
	if unused == (LearnUsed{}) {
		return nil
	}
	return s.learnShare(runID, func(held LearnUsed) LearnUsed {
		return LearnUsed{Changes: held.Changes - unused.Changes, CoreDown: held.CoreDown - unused.CoreDown}
	})
}

// learnShare sets what the run holds of its limits to what next makes of it. The transaction takes the write lock before it
// reads (inCheckedTx), so no other comes between.
func (s *Store) learnShare(runID string, next func(held LearnUsed) LearnUsed) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw string
	if err := tx.QueryRow(`SELECT counts FROM learn_runs WHERE id=?`, runID).Scan(&raw); err != nil {
		return err
	}
	counts := learnCounts(raw)
	want := next(LearnUsed{Changes: counts[LearnCountChanged], CoreDown: counts[LearnCountCoreDown]})
	for key, n := range map[string]int{LearnCountChanged: want.Changes, LearnCountCoreDown: want.CoreDown} {
		q, args := `UPDATE learn_runs SET counts=json_set(counts, '$.'||?, ?) WHERE id=?`, []any{key, n, runID}
		if n <= 0 { // 0은 적지 않는다: 이 수는 정리의 요약에 그대로 보인다
			q, args = `UPDATE learn_runs SET counts=json_remove(counts, '$.'||?) WHERE id=?`, []any{key, runID}
		}
		if _, err := tx.Exec(q, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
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

// learnReasonText is reason in plain words, "" for a reason whose code says enough.
func learnReasonText(reason string) string {
	switch reason {
	case LearnRejectStale:
		return i18n.T("learn.reject.stale")
	case LearnRejectNewer:
		return i18n.T("learn.reject.newer")
	case LearnRejectKeepNotAllowed:
		return i18n.T("learn.reject.keep_not_allowed")
	case LearnRejectTooLong:
		return i18n.T("learn.reject.too_long")
	case LearnRejectNoRoom:
		return i18n.T("learn.reject.no_room")
	case LearnRejectOtherSpace:
		return i18n.T("learn.reject.other_space")
	case LearnRejectReadOnly:
		return i18n.T("learn.reject.read_only")
	case LearnRejectTooLarge:
		return i18n.T("learn.reject.too_large")
	case LearnRejectTopicTaken:
		return i18n.T("learn.reject.topic_taken")
	}
	return "" // LearnRejectMergeCheck는 MergeKeeps와 MergeFollows의 오류가 값까지 말한다
}

func learnApplyReason(err error) string {
	if _, ok := errors.AsType[noRoom](err); ok {
		return LearnRejectNoRoom
	}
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

// learnBasisHead는 learnBasis의 첫 줄(실행 id)의 머리이고, learnRemoveHead는 정리가 치운 기억의 까닭 앞에 붙는 말이다.
const (
	learnBasisHead  = "배우는 정리 "
	learnRemoveHead = "배우는 정리 치움: "
)

// learnBasis is the proposal body of a cleanup change: the run it came from and the agent's note.
func learnBasis(runID, note string) string {
	return strings.TrimSpace(learnBasisHead + runID + "\n" + ClipRunes(MaskSecrets(note), 300))
}

// LearnRemoveNote is what a screen shows of the reason of a removal: for one a learning cleanup wrote, the agent's note
// alone, without the words before it and the run it names; any other reason as it is.
func LearnRemoveNote(reason string) string {
	basis, ok := strings.CutPrefix(reason, learnRemoveHead)
	if !ok {
		return reason
	}
	if strings.HasPrefix(basis, learnBasisHead) {
		_, note, _ := strings.Cut(basis, "\n")
		return note
	}
	return basis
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
		if _, err := s.Get(it.Target); err != nil && (o.InSpace == nil || !o.InSpace(it.Target)) {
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
