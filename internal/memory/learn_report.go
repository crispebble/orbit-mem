package memory

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// 배우는 정리의 결과 적용(계획 T6, D7). 항목 검증(사용자 말 보호·표 하나당 상한·멱등)은 이 파일의 LearnReport 한 곳에서만
// 한다. 기억을 바꾸는 항목(합침·낡음·주제·연결)은 보고 한 번이 변경 하나다: 한 트랜잭션에 항목마다 SAVEPOINT를 두고 원장 한
// 줄로 남아 Revert로 통째로 되돌린다(계획 P-9). 사용자 말을 담은 기억은 정리가 바꾸지 않는다(learnTargets, Store.Protected). 교정·판정은 기억을 바꾸지 않는
// 사건(correction·memory.used)이라 보호 대상이 아니다: 사용자 규칙을 따랐는지·어겼는지가 바로 그 판정이다.
// 정리가 사용자에게 무엇을 묻는 길은 없다.

// Kinds of a learning cleanup result item. D8: there is no conflict kind; conflicts come from the
// existing conflict marks only. Stale for long-unused candidates is the daily tidy's (L-17), not this.
const (
	LearnCorrection = "correction" // 사용자가 AI를 고친 말
	LearnJudgment   = "judgment"   // 세션에 넣은 기억의 따름 판정(followed·violated·irrelevant)
	LearnMerge      = "merge"      // 하나(MemoryID)를 남기고 나머지(Absorb)를 그것으로 대체
	LearnStale      = "stale"      // 내용이 낡은 기억
	LearnTopic      = "topic"      // 주제 없는 기억에 주제 달기
	LearnLink       = "link"       // 두 기억 잇기
)

// LearnKinds are the result item kinds in the order a reader lists them.
var LearnKinds = []string{LearnCorrection, LearnJudgment, LearnMerge, LearnStale, LearnTopic, LearnLink}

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

// Reasons a result item is not applied: machine codes; the caller words them.
const (
	LearnRejectInvalid     = "invalid"           // 종류를 모르거나 필요한 칸이 없다
	LearnRejectOverLimit   = "over_limit"        // 표 하나당 LearnMaxItems를 넘었다
	LearnRejectChangeLimit = "over_change_limit" // 적용하면 표 하나가 바꾸는 기억이 LearnMaxChangedMemories를 넘는다
	LearnRejectExpired     = "expired"           // 처리하는 사이 표가 만료됐다
	LearnRejectProtected   = "protected"         // 대상이 사용자 말을 담은 기억이다
	LearnRejectNotLive     = "not_live"          // 대상 기억이 없거나 살아 있지 않다(후보·확정이 아니다)
	LearnRejectNotInjected = "not_injected"      // 판정 대상이 그 세션에 넣은 기억이 아니다
	LearnRejectPinned      = "irrelevant_pinned" // 「무관」 판정은 상시 핵심에 내리지 않는다
	LearnRejectRepeat      = "already_counted"   // 같은 교정·판정을 이미 셌다(표가 달라도)
	LearnRejectHasTopic    = "has_topic"         // 이미 주제가 있다
	LearnRejectSkipped     = "skipped"           // 자동 변경 규칙이 건너뛰었다(이미 됨, 사람이 거절·되돌림)
	LearnRejectFailed      = "failed"            // 적용하다 오류가 났다
)

// LearnItem is one result of the cleanup agent. Which fields count depends on Kind:
//
//	correction: Host, Session, Quote (required); TargetKind (memory|skill|role) and Target; Note
//	judgment:   Host, Session, MemoryID, Verdict (followed|violated|irrelevant) (required); Verified; Note
//	merge:      MemoryID (kept), Absorb (1 to 10 others folded into it) (required); Note
//	stale:      MemoryID (required); Note
//	topic:      MemoryID, Topic (required)
//	link:       MemoryID, OtherID (required); Note
//
// A correction or a judgment changes no memory (it is an event), so it is taken even when its target holds
// the user's words; only the kinds that change a memory (merge, stale, topic, link) are rejected for that.
// A judgment is counted once per host, session and memory, whatever its verdict: the first one taken wins.
type LearnItem struct {
	Kind       string   `json:"kind"`
	Host       string   `json:"host,omitempty"`
	Session    string   `json:"session,omitempty"`
	Quote      string   `json:"quote,omitempty"`
	TargetKind string   `json:"targetKind,omitempty"`
	Target     string   `json:"target,omitempty"`
	MemoryID   string   `json:"memoryId,omitempty"`
	Verdict    string   `json:"verdict,omitempty"`
	Verified   bool     `json:"verified,omitempty"` // 판정: 그 세션의 일이 실행 검증(시험·빌드)을 통과했다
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

// LearnReport checks and applies the cleanup agent's result items for ticket. An item takes one of the run's
// LearnMaxItems places before it is checked, whatever comes of it, across all calls with the ticket (concurrent
// ones too). It is rejected when it is invalid, targets a memory holding the user's words (a merge's kept and
// absorbed memories, a link's two ends), judges a memory not injected into that session or judges a pinned memory
// irrelevant, was counted before (a correction or a judgment of the same session, kind, target and quote, under any
// ticket), was reverted before (the same memory change of an earlier report), or would take the run's memory changes
// past LearnMaxChangedMemories. A correction and a judgment are kept as events. The items that change memories
// (merge, stale, topic, link) are one change: one transaction with a SAVEPOINT per item, so an item that fails is
// rolled back alone (its reserved changes too) and the rest land as one ledger line of the cleanup's channel
// (ChannelLearnReport), which a revert undoes whole (명세 · orbit-mem 2판 AC-12, 계획 P-9). Each applied or rejected
// item adds to the run's counts. Only a live ticket's items are taken (ErrLearnTicket, ErrLearnExpired,
// ErrLearnFinished); the time running out midway rejects the rest as expired.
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
			_, res.Reason = s.learnApply(r.id, it, o)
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
	return out, nil
}

// learnChangesMemory says whether an item of kind changes memories (and so goes into the report's one change).
func learnChangesMemory(kind string) bool {
	return kind == LearnMerge || kind == LearnStale || kind == LearnTopic || kind == LearnLink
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

// learnApply checks and keeps one item that changes no memory (a correction, a judgment) and gives the reject
// reason ("" when kept). The items that change memories go through learnApplyChange.
func (s *Store) learnApply(runID string, it LearnItem, o LearnOptions) ([]string, string) {
	switch it.Kind {
	case LearnCorrection:
		return nil, s.learnCorrection(runID, it, o)
	case LearnJudgment:
		return nil, s.learnJudgment(runID, it, o)
	}
	return nil, LearnRejectInvalid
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
	err := s.inTx(func(tx *sql.Tx) error {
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
			got, err := s.learnApplyTx(tx, runID, items[i], who)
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
}

// learnApplyTx checks and applies one memory item in tx.
func (s *Store) learnApplyTx(tx *sql.Tx, runID string, it LearnItem, who Who) (learnApplied, error) {
	var out learnApplied
	reject := func(r string) (learnApplied, error) { out.reason = r; return out, nil }
	basis := learnBasis(runID, it.Note)
	switch it.Kind {
	case LearnMerge:
		if it.MemoryID == "" || len(it.Absorb) == 0 || len(it.Absorb) > learnMaxAbsorb || slices.Contains(it.Absorb, it.MemoryID) ||
			len(uniq(it.Absorb)) != len(it.Absorb) {
			return reject(LearnRejectInvalid)
		}
		if reason := learnTargetsTx(tx, append([]string{it.MemoryID}, it.Absorb...)...); reason != "" {
			return reject(reason)
		}
		for _, id := range it.Absorb {
			out.keys = append(out.keys, "merge|"+it.MemoryID+"|"+id)
		}
		if undone, err := learnUndoneTx(tx, out.keys); err != nil || undone {
			out.reason = LearnRejectSkipped
			return out, err
		}
		if reason := learnReserveChangesTx(tx, runID, len(it.Absorb)); reason != "" {
			return reject(reason)
		}
		for _, id := range it.Absorb {
			if err := s.supersedeInTx(tx, id, it.MemoryID, "배우는 정리 합침: "+basis, who); err != nil {
				return out, err
			}
		}
	case LearnStale:
		if it.MemoryID == "" {
			return reject(LearnRejectInvalid)
		}
		if reason := learnTargetsTx(tx, it.MemoryID); reason != "" {
			return reject(reason)
		}
		out.keys = []string{"stale|" + it.MemoryID}
		if undone, err := learnUndoneTx(tx, out.keys); err != nil || undone {
			out.reason = LearnRejectSkipped
			return out, err
		}
		if reason := learnReserveChangesTx(tx, runID, 1); reason != "" {
			return reject(reason)
		}
		removed := StateRemoved
		_, post, err := s.update(tx, UpdateInput{ID: it.MemoryID, State: &removed, Action: StateRemoved, ExpectState: StateCurrent,
			Reason: "배우는 정리 낡음: " + basis, Who: who})
		if err != nil {
			return out, err
		}
		if post != nil {
			out.posts = append(out.posts, *post)
		}
	case LearnTopic:
		topic := strings.TrimSpace(it.Topic)
		if it.MemoryID == "" || topic == "" {
			return reject(LearnRejectInvalid)
		}
		if m, err := getTx(tx, it.MemoryID); err == nil && m.Topic != "" {
			if p, _ := protectedTx(tx, it.MemoryID); !p { // 보호가 먼저다: 사용자 말 기억이면 아래에서 protected로 거절한다
				return reject(LearnRejectHasTopic)
			}
		}
		if reason := learnTargetsTx(tx, it.MemoryID); reason != "" {
			return reject(reason)
		}
		out.keys = []string{"topic|" + it.MemoryID + "|" + TopicKey(topic)}
		if undone, err := learnUndoneTx(tx, out.keys); err != nil || undone {
			out.reason = LearnRejectSkipped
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
			return reject(LearnRejectInvalid)
		}
		if reason := learnTargetsTx(tx, it.MemoryID, it.OtherID); reason != "" {
			return reject(reason)
		}
		a, b := pair(it.MemoryID, it.OtherID)
		out.keys = []string{"link|" + a + "|" + b}
		if undone, err := learnUndoneTx(tx, out.keys); err != nil || undone {
			out.reason = LearnRejectSkipped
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
	return out, nil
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

// learnTargetsTx checks the memories a change touches: each is current and none holds the user's words
// (protectedTx). It is the only check of that: the write policy lets the cleanup change the user's words too.
func learnTargetsTx(tx *sql.Tx, ids ...string) string {
	for _, id := range ids {
		m, err := getTx(tx, id)
		if err != nil || m.State != StateCurrent {
			return LearnRejectNotLive
		}
	}
	for _, id := range ids {
		if p, err := protectedTx(tx, id); err != nil {
			return LearnRejectFailed
		} else if p {
			return LearnRejectProtected
		}
	}
	return ""
}

func learnApplyReason(err error) string {
	switch {
	case errors.Is(err, ErrProtected):
		return LearnRejectProtected
	case errors.Is(err, ErrAutoSkip), errors.Is(err, ErrDuplicateProposal):
		return LearnRejectSkipped
	case errors.Is(err, ErrNotFound):
		return LearnRejectNotLive
	}
	return LearnRejectFailed
}

// learnBasis is the proposal body of a cleanup change: the run it came from and the agent's note.
func learnBasis(runID, note string) string {
	return strings.TrimSpace("배우는 정리 " + runID + "\n" + ClipRunes(MaskSecrets(note), 300))
}

// learnCorrection keeps a correction once. Its quote is the cleanup agent's reading of the session; the user's
// utterances are no longer recorded to match it against.
func (s *Store) learnCorrection(runID string, it LearnItem, o LearnOptions) string {
	quote := strings.Join(strings.Fields(it.Quote), " ")
	if it.Host == "" || it.Session == "" || quote == "" || it.Target != "" && !slices.Contains(TargetKinds, it.TargetKind) {
		return LearnRejectInvalid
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

// learnJudgment keeps the use verdict of a memory injected into that session, once per session and memory.
func (s *Store) learnJudgment(runID string, it LearnItem, o LearnOptions) string {
	if it.Host == "" || it.Session == "" || it.MemoryID == "" || !slices.Contains(UsageVerdicts, it.Verdict) {
		return LearnRejectInvalid
	}
	m, err := s.Get(it.MemoryID)
	if err != nil {
		return LearnRejectNotLive
	}
	has, err := learnInjectedHas(s.db, it.Host, it.Session, it.MemoryID, o.SkipAgent)
	if err != nil {
		return LearnRejectFailed
	}
	if !has {
		return LearnRejectNotInjected
	}
	if it.Verdict == UsageIrrelevant && m.Pinned {
		return LearnRejectPinned
	}
	return s.learnOnce(runID, it.Host, it.Session, LearnJudgment, it.MemoryID, "", func() error {
		return s.RecordUsage(UsageInput{MemoryID: it.MemoryID, Verdict: it.Verdict, Verified: it.Verified, Note: it.Note,
			Host: it.Host, Session: it.Session})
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
