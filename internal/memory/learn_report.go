package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
)

// 배우는 정리의 결과 적용(계획 T6, D7). 항목 검증(사용자 말 보호·표 하나당 상한·멱등)은 이 파일의 LearnReport 한 곳에서만
// 한다. 기억을 바꾸는 항목(합침·낡음·주제·연결)은 AutoApply를 거쳐 자동 변경으로 원장에 남고 `audit revert`(RevertChange)로
// 되돌린다. 보호 검사는 AutoApply의 「사용자 말은 남는다」가 쓰는 protectedTx(Store.Protected)를 그대로 부른다: 여기서 먼저
// 거절하는 것은 제안 줄을 남기지 않기 위해서이고, AutoApply의 guardTx가 한 번 더 막는다. 교정·판정은 기억을 바꾸지 않는
// 사건(correction·memory.used)이라 보호 대상이 아니다: 사용자 규칙을 따랐는지·어겼는지가 바로 그 판정이다.
// 정리가 사용자에게 무엇을 묻는 길은 없다.

// Kinds of a learning cleanup result item. D8: there is no conflict kind; conflicts come from the
// existing conflict marks only. Stale for long-unused candidates is the daily tidy's (L-17), not this.
const (
	LearnCorrection = "correction" // 사용자가 AI를 고친 말: 그 세션 발언 기록에 있는 인용만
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
	LearnRejectInvalid        = "invalid"           // 종류를 모르거나 필요한 칸이 없다
	LearnRejectOverLimit      = "over_limit"        // 표 하나당 LearnMaxItems를 넘었다
	LearnRejectChangeLimit    = "over_change_limit" // 적용하면 표 하나가 바꾸는 기억이 LearnMaxChangedMemories를 넘는다
	LearnRejectExpired        = "expired"           // 처리하는 사이 표가 만료됐다
	LearnRejectProtected      = "protected"         // 대상이 사용자 말을 담은 기억이다
	LearnRejectNotLive        = "not_live"          // 대상 기억이 없거나 살아 있지 않다(후보·확정이 아니다)
	LearnRejectQuote          = "quote_not_found"   // 교정 인용이 그 세션 발언 기록에 없다
	LearnRejectQuoteUnchecked = "quote_unchecked"   // 그 세션의 발언 기록이 없어 인용을 맞춰 볼 수 없다
	LearnRejectNotInjected    = "not_injected"      // 판정 대상이 그 세션에 넣은 기억이 아니다
	LearnRejectPinned         = "irrelevant_pinned" // 「무관」 판정은 상시 핵심에 내리지 않는다
	LearnRejectRepeat         = "already_counted"   // 같은 교정·판정을 이미 셌다(표가 달라도)
	LearnRejectHasTopic       = "has_topic"         // 이미 주제가 있다
	LearnRejectSkipped        = "skipped"           // 자동 변경 규칙이 건너뛰었다(이미 됨, 사람이 거절·되돌림)
	LearnRejectFailed         = "failed"            // 적용하다 오류가 났다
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

// LearnReport checks and applies the cleanup agent's result items for ticket, each on its own. An item takes
// one of the run's LearnMaxItems places before it is checked, whatever comes of it, across all calls with the
// ticket (concurrent ones too). It is rejected when it is invalid, targets a memory holding the user's words
// (a merge's kept and absorbed memories, a link's two ends), quotes words not in that session's utterance
// record, judges a memory not injected into that session or judges a pinned memory irrelevant, was counted
// before (a correction or a judgment of the same session, kind, target and quote, under any ticket), or would take
// the run's memory changes past LearnMaxChangedMemories (the whole item; the items applied before it stay). A
// correction and a judgment are kept as events; a merge (one memory kept, the others superseded by it), stale,
// topic and link are automatic changes in the ledger. Each applied or rejected item adds to the run's counts.
// Only a live ticket's items are taken (ErrLearnTicket, ErrLearnExpired, ErrLearnFinished); the time running
// out midway rejects the rest as expired.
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
	for i, it := range items {
		res := LearnItemResult{Index: i, Kind: it.Kind}
		if reason, err := s.learnTakePlace(r.id); err != nil {
			return out, err
		} else if reason != "" {
			res.Reason = reason
		} else {
			res.LedgerIDs, res.Reason = s.learnApply(r.id, it, o)
			res.Applied = len(res.LedgerIDs) > 0 || res.Reason == ""
		}
		key := LearnCountRejected
		if res.Applied {
			key = it.Kind
		}
		if _, err := s.db.Exec(`UPDATE learn_runs SET counts=json_set(counts, '$.'||?, COALESCE(json_extract(counts, '$.'||?),0)+1) WHERE id=?`,
			key, key, r.id); err != nil {
			return out, err
		}
		out.Items = append(out.Items, res)
	}
	return out, nil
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

// learnApply checks and applies one item that holds a place. It gives the ledger lines of a memory change
// and the reject reason ("" when applied).
func (s *Store) learnApply(runID string, it LearnItem, o LearnOptions) ([]string, string) {
	switch it.Kind {
	case LearnCorrection:
		return nil, s.learnCorrection(runID, it, o)
	case LearnJudgment:
		return nil, s.learnJudgment(runID, it, o)
	case LearnMerge:
		if it.MemoryID == "" || len(it.Absorb) == 0 || len(it.Absorb) > learnMaxAbsorb || slices.Contains(it.Absorb, it.MemoryID) ||
			len(uniq(it.Absorb)) != len(it.Absorb) {
			return nil, LearnRejectInvalid
		}
		if reason := s.learnTargets(append([]string{it.MemoryID}, it.Absorb...)...); reason != "" {
			return nil, reason
		}
		if reason := s.learnReserveChanges(runID, len(it.Absorb)); reason != "" {
			return nil, reason
		}
		var ledger []string
		for _, id := range it.Absorb {
			m, _ := s.Get(id)
			res, err := s.AutoApply(AutoInput{Kind: ProposalSupersede, Title: "배우는 정리 합침: " + ClipRunes(m.Title, 80),
				Body: learnBasis(runID, it.Note), MemoryIDs: []string{id, it.MemoryID}, Who: Who{Actor: ActorAutomation}})
			if err != nil {
				s.learnReleaseChanges(runID, len(it.Absorb)-len(ledger))
				return ledger, learnApplyReason(err)
			}
			ledger = append(ledger, res.LedgerID)
		}
		return ledger, ""
	case LearnStale:
		if it.MemoryID == "" {
			return nil, LearnRejectInvalid
		}
		return s.learnAuto(runID, it, ProposalStale, "배우는 정리 낡음: ", []string{it.MemoryID}, 1, Payload{})
	case LearnTopic:
		topic := strings.TrimSpace(it.Topic)
		if it.MemoryID == "" || topic == "" {
			return nil, LearnRejectInvalid
		}
		if m, err := s.Get(it.MemoryID); err == nil && m.Topic != "" {
			if p, _ := s.Protected(it.MemoryID); !p { // 보호가 먼저다: 사용자 말 기억이면 아래에서 protected로 거절한다
				return nil, LearnRejectHasTopic
			}
		}
		return s.learnAuto(runID, it, ProposalEdit, "배우는 정리 주제: ", []string{it.MemoryID}, 1, Payload{Topic: topic})
	case LearnLink:
		if it.MemoryID == "" || it.OtherID == "" || it.MemoryID == it.OtherID {
			return nil, LearnRejectInvalid
		}
		if reason := s.learnTargets(it.MemoryID, it.OtherID); reason != "" {
			return nil, reason
		}
		if linked, err := s.linked(it.MemoryID, it.OtherID); err != nil {
			return nil, LearnRejectFailed
		} else if linked { // 이미 이어져 있다: 할 일이 없으니 실패가 아니라 건너뜀이다
			return nil, LearnRejectSkipped
		}
		return s.learnAuto(runID, it, ProposalLink, "배우는 정리 연결: ", []string{it.MemoryID, it.OtherID}, 0, Payload{Note: it.Note})
	}
	return nil, LearnRejectInvalid
}

// learnAuto applies one memory change as an automatic change after the target check, holding changes of the run's
// LearnMaxChangedMemories while it does (given back when it fails).
func (s *Store) learnAuto(runID string, it LearnItem, kind, title string, ids []string, changes int, pl Payload) ([]string, string) {
	if reason := s.learnTargets(ids...); reason != "" {
		return nil, reason
	}
	if reason := s.learnReserveChanges(runID, changes); reason != "" {
		return nil, reason
	}
	m, _ := s.Get(ids[0])
	res, err := s.AutoApply(AutoInput{Kind: kind, Title: title + ClipRunes(m.Title, 80), Body: learnBasis(runID, it.Note),
		MemoryIDs: ids, Payload: pl, Who: Who{Actor: ActorAutomation}})
	if err != nil {
		s.learnReleaseChanges(runID, changes)
		return nil, learnApplyReason(err)
	}
	return []string{res.LedgerID}, ""
}

// learnChangedSQL is the run's held memory changes (counts LearnCountChanged), 0 before the first.
const learnChangedSQL = `COALESCE(json_extract(counts, '$.` + LearnCountChanged + `'), 0)`

// learnReserveChanges holds n of the run's LearnMaxChangedMemories memory changes before they are made, in one
// statement, so concurrent callers (other connections too) never hold more than the limit together. It gives
// LearnRejectChangeLimit when n do not fit, LearnRejectFailed when the write fails, "" when they are held. Holding
// before the change, not counting the ledger after it, is what keeps two concurrent merges from both fitting.
func (s *Store) learnReserveChanges(runID string, n int) string {
	if n <= 0 {
		return ""
	}
	res, err := s.db.Exec(`UPDATE learn_runs SET counts=json_set(counts, '$.`+LearnCountChanged+`', `+learnChangedSQL+`+?)
		WHERE id=? AND `+learnChangedSQL+`+?<=?`, n, runID, n, LearnMaxChangedMemories)
	if err != nil {
		return LearnRejectFailed
	}
	if k, _ := res.RowsAffected(); k != 1 {
		return LearnRejectChangeLimit
	}
	return ""
}

// learnReleaseChanges gives back n held changes that were not made. A write that fails keeps them held: the run
// may then change fewer memories than the limit, never more.
func (s *Store) learnReleaseChanges(runID string, n int) {
	if n <= 0 {
		return
	}
	_, _ = s.db.Exec(`UPDATE learn_runs SET counts=json_set(counts, '$.`+LearnCountChanged+`', MAX(`+learnChangedSQL+`-?, 0)) WHERE id=?`, n, runID)
}

// learnTargets checks the memories a change touches: each is live (candidate or confirmed) and none holds the
// user's words (protectedTx, the check AutoApply's guard makes). It is the only guard of a merge's kept memory:
// AutoApply guards only the superseded side of a supersede (D7 counts both sides as targets).
func (s *Store) learnTargets(ids ...string) string {
	for _, id := range ids {
		m, err := s.Get(id)
		if err != nil || m.State != StateCandidate && m.State != StateConfirmed {
			return LearnRejectNotLive
		}
	}
	for _, id := range ids {
		if p, err := s.Protected(id); err != nil {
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

// learnCorrection keeps a correction whose quote is in that session's utterance record, once.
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
	match, _, err := s.MatchQuote(it.Host, it.Session, quote)
	switch {
	case err != nil:
		return LearnRejectFailed
	case match == QuoteUnchecked:
		return LearnRejectQuoteUnchecked
	case match != QuoteMatched:
		return LearnRejectQuote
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

// learnItemKey is the idempotency key of a counted item: an HMAC with this DB's salt (the one the utterance
// record uses) of host, session, kind, target and quote, so the key keeps none of the user's words and a short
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
