package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/place"
)

// 자동 변경(A2 「자동화가 고칠 수 있다」): 자동화의 확정·합치기·낡음·대체·연결·retag·고치기·재분류는 승인 없이
// 적용하고, 제안 표에 상태 auto로, 효과 원장에 한 줄로 남겨 되돌릴 수 있게 한다.

// StatusAuto is a change an automation applied without approval (kept for the audit list).
const StatusAuto = "auto"

// AutoKinds are the changes an automation applies without approval.
// Edit and reclassify change one memory's content like a merge does, and the
// ledger keeps the version before.
var AutoKinds = []string{ProposalConfirm, ProposalMerge, ProposalStale, ProposalSupersede, ProposalLink, ProposalRetag, ProposalEdit, ProposalReclassify}

// EventAutoReverted is an automatic change the ledger judged harmful and the store undid. Nothing writes it since
// the judging was removed; the events of before stay and the audit still reads them.
const EventAutoReverted = "audit.auto_reverted"

// AutoInput is one automatic change.
type AutoInput struct {
	Kind      string
	Title     string
	Body      string
	MemoryIDs []string
	Payload   Payload
	RetroID   string
	Who       Who    // 비우면 사람 명령이 부른 자동화(아래 AutoApply)
	Evidence  string // 확정의 까닭. 원장의 제안에 남는다
	// MapMove is a move by the product map (S3-R5): an edit that only takes one product:? memory to
	// product:<name>. The map the person wrote is its ground, so it moves a memory holding the user's
	// words too; its content does not change.
	MapMove bool
	// PlanMove is a change of a migration plan (S4, planapply.go): an edit of one memory's applies-to and
	// topic, or a supersession by the newer memory that source precedence allows. Its content does not
	// change, so it moves a memory holding the user's words too.
	PlanMove bool
}

// AutoApply applies one automatic change: it checks that the change still has something to do and was not
// turned down before, keeps a proposal row with status auto, applies it and writes the ledger line. It changes
// the user's words too; words in.Who carries stay on the changed memories. The
// result's LedgerID undoes it.
//
// AutoApply is reached only from commands the person runs (the pending queue drain, plan apply): an empty Who is
// an automation's change applied by the person's command, so the write policy reads the command line channel.
// A writer whose channel may not edit (the web page) gets ErrNotAllowed and nothing is written.
func (s *Store) AutoApply(in AutoInput) (DecideResult, error) {
	if in.Who.Actor == "" {
		in.Who.Actor = ActorAutomation
		if in.Who.Channel == "" {
			in.Who.Channel = ChannelCLI
		}
	}
	// 채운 뒤에 본다: 빈 Who의 자동화는 터미널 통로다. 제안 행과 사용자 말이 적용보다 먼저 쓰여 여기서 막는다.
	if _, err := checkWrite(in.Who, OpEdit, ""); err != nil {
		return DecideResult{}, err
	}
	if !slices.Contains(AutoKinds, in.Kind) {
		return DecideResult{}, i18n.Errorf("memory.err.auto_kind", ErrInvalid, in.Kind, strings.Join(AutoKinds, "|"))
	}
	pi := ProposalInput{Kind: in.Kind, Title: in.Title, Body: in.Body, MemoryIDs: in.MemoryIDs, Payload: in.Payload, RetroID: in.RetroID}
	if err := s.prepare(&pi); err != nil {
		return DecideResult{}, err
	}
	// 사람이 거절한 제안이나 되돌린 자동 변경은 자동화가 다시 하지 않는다.
	if err := s.notAgain(pi); err != nil {
		return DecideResult{}, err
	}
	targets := pi.MemoryIDs
	if in.Kind == ProposalSupersede {
		targets = pi.MemoryIDs[:1] // 대신하는 기억은 바뀌지 않는다
	}
	if in.MapMove {
		if err := s.mapMoveOnly(in); err != nil {
			return DecideResult{}, err
		}
		targets = nil // 범위만 옮긴다: 사용자 말 출처를 붙이지 않는다
	}
	if in.PlanMove {
		if err := s.planMoveOnly(in); err != nil {
			return DecideResult{}, err
		}
		targets = nil // 자리·주제만 옮기거나 출처 우선순위가 허락한 대체다: 사용자 말 출처를 붙이지 않는다
	}
	tx, err := s.db.Begin()
	if err != nil {
		return DecideResult{}, err
	}
	err = attachQuoteTx(tx, in.Who, s.nowMs(), targets...)
	if err == nil {
		err = tx.Commit()
	} else {
		tx.Rollback()
	}
	if err != nil {
		return DecideResult{}, err
	}
	if err := s.autoReady(in, pi); err != nil {
		return DecideResult{}, err
	}
	pi.Payload.Actor, pi.Payload.Evidence = in.Who.actor(), in.Evidence
	p, err := s.insertProposal(pi, StatusAuto)
	if err != nil {
		return DecideResult{}, err
	}
	res, err := s.applyRecorded(&p, DecideInput{ID: p.ID, Decision: "approve", Who: in.Who})
	if err != nil {
		return res, err
	}
	_ = s.RecordEvent(Event{Kind: EventProposalDecided}, map[string]any{"proposalId": p.ID, "proposalKind": p.Kind, "decision": "auto", "evidence": in.Evidence})
	return res, nil
}

// notAgain stops an automatic change the person already turned down: the
// same proposal was rejected, or the same automatic change was reverted.
func (s *Store) notAgain(pi ProposalInput) error {
	fp := fingerprint(pi)
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM proposals WHERE fingerprint=? AND status='rejected'`, fp).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w (rejected)", ErrDuplicateProposal)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM proposals p JOIN ledger l ON l.proposal_id=p.id WHERE p.fingerprint=? AND p.status=? AND l.reverted_by<>''`,
		fp, StatusAuto).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: %s", ErrAutoSkip, "reverted before")
	}
	return nil
}

// autoReady checks that an automatic change still has something to do: a confirmation needs candidates, the
// other changes live memories.
func (s *Store) autoReady(in AutoInput, pi ProposalInput) error {
	switch in.Kind {
	case ProposalConfirm:
		// 스키마 8에는 후보가 없다: 확정할 기억이 없으니 늘 건너뛴다.
		for _, id := range pi.MemoryIDs {
			if _, err := getTx(s.db, id); err != nil {
				return err
			}
		}
		return fmt.Errorf("%w: %v", ErrAutoSkip, pi.MemoryIDs)
	case ProposalStale, ProposalSupersede, ProposalEdit, ProposalReclassify:
		ids := pi.MemoryIDs
		if in.Kind == ProposalSupersede {
			ids = ids[:1]
		}
		for _, id := range ids {
			m, err := getTx(s.db, id)
			if err != nil {
				return err
			}
			if m.State != StateCurrent {
				return fmt.Errorf("%w: %s", ErrAutoSkip, id)
			}
		}
	}
	return nil
}

// applyRecorded applies a stored proposal and writes its ledger line. A change
// another way already made closes the proposal as settled.
func (s *Store) applyRecorded(p *Proposal, in DecideInput) (DecideResult, error) {
	res := DecideResult{}
	before, err := s.snapshotFor(*p)
	if err != nil {
		return res, err
	}
	if err := s.apply(*p, in, &res); errors.Is(err, errAlreadyLinked) || errors.Is(err, errAlreadyRetagged) || errors.Is(err, errMergeGone) || errors.Is(err, ErrAutoSkip) {
		_ = s.finish(p, StatusSettled, err.Error())
		res.Proposal = *p
		return res, fmt.Errorf("%w: %v", ErrAutoSkip, err)
	} else if err != nil {
		_ = s.finish(p, StatusSettled, "적용 실패: "+err.Error())
		return res, err
	}
	if p.Kind == ProposalRetag {
		before.Memories = slices.DeleteFunc(before.Memories, func(m Memory) bool { return !slices.Contains(res.Changed, m.ID) })
	}
	if p.Kind != ProposalRevert { // 되돌리기는 제 원장 줄을 이미 남겼다
		if res.LedgerID, err = s.recordLedger(*p, before, res, in.Who); err != nil {
			return res, i18n.Errorf("memory.err.ledger_write", err)
		}
	}
	res.Proposal = *p
	return res, nil
}

// insertProposal stores a prepared proposal with a status (decided at once unless pending).
func (s *Store) insertProposal(in ProposalInput, status string) (Proposal, error) {
	return s.insertProposalTx(s.db, in, status)
}

// insertProposalTx stores a prepared proposal within q.
func (s *Store) insertProposalTx(q dbtx, in ProposalInput, status string) (Proposal, error) {
	now := s.nowMs()
	p := Proposal{ID: NewID("p-"), Kind: in.Kind, Title: in.Title, Body: in.Body, MemoryIDs: in.MemoryIDs, Payload: in.Payload,
		Status: status, CreatedAt: now, RetroID: in.RetroID}
	if status != StatusPending {
		p.DecidedAt = now
	}
	ids, _ := json.Marshal(nonNil(p.MemoryIDs))
	payload, _ := json.Marshal(p.Payload)
	_, err := q.Exec(`INSERT INTO proposals(id,kind,title,body,memory_ids,payload,fingerprint,status,created_at,decided_at,retro_id) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		p.ID, p.Kind, p.Title, p.Body, string(ids), string(payload), fingerprint(in), p.Status, p.CreatedAt, p.DecidedAt, p.RetroID)
	return p, err
}

// ledgerFor finds a ledger line by its id or by the proposal it came from.
func (s *Store) ledgerFor(ref string) (LedgerEntry, error) {
	if e, err := s.LedgerEntry(ref); err == nil {
		return e, nil
	}
	var id string
	if err := s.db.QueryRow(`SELECT id FROM ledger WHERE proposal_id=? ORDER BY at DESC LIMIT 1`, ref).Scan(&id); err != nil {
		return LedgerEntry{}, i18n.Errorf("memory.err.not_in_ledger", ErrInvalid, ref)
	}
	return s.LedgerEntry(id)
}

// isAuto says whether a ledger line was an automatic change (a proposal kept with status auto). Lines written by
// recordChangeTx have no proposal and are not.
func (s *Store) isAuto(e LedgerEntry) bool {
	var status string
	_ = s.db.QueryRow(`SELECT status FROM proposals WHERE id=?`, e.ProposalID).Scan(&status)
	return status == StatusAuto
}

// RevertChange undoes one ledger line, by its id or by the id of the proposal it came from, with Revert: the
// undo is a change of its own, for any writer the write policy lets revert (the restriction of an automation to
// automatic changes and of the person's changes to the person is gone). reason goes into
// the undo's ledger line. The result carries the undo's line (LedgerID) and the memories it wrote.
func (s *Store) RevertChange(ref string, w Who, reason string) (DecideResult, error) {
	e, err := s.ledgerFor(ref)
	if err != nil {
		return DecideResult{}, err
	}
	r, err := s.revertChange(e.ID, w, reason)
	if err != nil {
		return DecideResult{}, err
	}
	_ = s.RecordEvent(Event{Kind: EventProposalDecided}, map[string]any{"ledgerId": e.ID, "revertId": r.ChangeID, "decision": "revert", "actor": w.actor()})
	return DecideResult{LedgerID: r.ChangeID, Changed: r.Changed, Unchanged: r.Unchanged}, nil
}

// ChangeOutcome says what happened to a change an automation submitted. A
// change is applied (and kept in the ledger) or not applied with the reason;
// nothing waits for the person.
type ChangeOutcome struct {
	Applied  bool     `json:"applied"`
	LedgerID string   `json:"ledgerId,omitempty"`
	Proposal Proposal `json:"proposal,omitzero"`
	Reason   string   `json:"reason,omitempty"`  // 적용하지 않은 까닭
	AskUser  bool     `json:"askUser,omitempty"` // 사용자 말·지침 파일에 닿는다: 일하는 중에 사용자에게 묻고 그 말(userQuote)과 함께 다시
	Changed  []string `json:"changed,omitempty"`
}

// SubmitChange is how an automation hands in a change. An instruction file and
// the undo of a change the person made are not applied: the caller asks the
// user. A direction is the retrospective's report, not a memory change.
// Everything else, the user's words included, is applied at once and kept in
// the ledger, where the person undoes what is wrong. No pending proposal is made.
func (s *Store) SubmitChange(in ProposalInput, w Who) (ChangeOutcome, error) {
	if w.Actor == "" {
		w.Actor = ActorAutomation
	}
	switch in.Kind {
	case ProposalDirection:
		return ChangeOutcome{Reason: i18n.T("memory.reason.direction")}, nil
	case ProposalRevert:
		res, err := s.RevertChange(in.Payload.LedgerID, w, in.Body)
		switch {
		case err == nil:
			return ChangeOutcome{Applied: true, LedgerID: res.LedgerID, Changed: res.Changed}, nil
		case errors.Is(err, ErrNotAllowed): // 쓰기 정책 표가 이 통로의 되돌리기를 허락하지 않는다
			return ChangeOutcome{Reason: err.Error()}, nil
		}
		return ChangeOutcome{}, err
	case ProposalApplyFile:
		if FileTarget(in.Payload.Path) == TargetHarness {
			return ChangeOutcome{AskUser: true, Reason: i18n.T("memory.reason.harness_no_lab", in.Payload.Path)}, nil
		}
		return ChangeOutcome{AskUser: true, Reason: i18n.T("memory.reason.instruction_file", in.Payload.Path)}, nil
	}
	if !slices.Contains(AutoKinds, in.Kind) {
		return ChangeOutcome{}, i18n.Errorf("memory.err.proposal_kind_title", ErrInvalid, strings.Join(ProposalKinds, "|"))
	}
	res, err := s.AutoApply(AutoInput{Kind: in.Kind, Title: in.Title, Body: in.Body, MemoryIDs: in.MemoryIDs, Payload: in.Payload, RetroID: in.RetroID, Who: w})
	if err == nil {
		return ChangeOutcome{Applied: true, LedgerID: res.LedgerID, Proposal: res.Proposal, Changed: res.Changed}, nil
	}
	return ChangeOutcome{Reason: errText(err)}, err
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// mapMoveOnly checks that a map move only takes one product:? memory to a product.
func (s *Store) mapMoveOnly(in AutoInput) error {
	pl := in.Payload
	if in.Kind != ProposalEdit || len(in.MemoryIDs) != 1 || pl.Title != "" || pl.Body != "" || pl.Tags != nil || pl.Project != "" || place.ProductOf(pl.Scope) == "" {
		return fmt.Errorf("%w: map move is an edit of one product:? memory's scope to product:<name>", ErrInvalid)
	}
	if in.Who.actor() != ActorAutomation {
		return fmt.Errorf("%w: map move is the automation's", ErrInvalid)
	}
	m, err := getTx(s.db, in.MemoryIDs[0])
	if err != nil {
		return err
	}
	if m.Scope != place.ScopeUnknown {
		return fmt.Errorf("%w: map move takes product:? only, not %s", ErrInvalid, m.Scope)
	}
	return nil
}
