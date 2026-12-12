package memory

// 제안 승인(Decide)도 사용자 말 규칙·결정을 바꾸려면 대화 확인을 거친다(명세 U-1·U-8, 계획 T4). 사람이 저장한 사용자 말을 대상으로 한
// 대기 제안(대체·낡음·고침·합침·방향·재분류)을 사람이 아닌 쪽이 승인해도 확인 없이는 적용되지 않고, 확인을 청하며 제안은 대기로 남는다.

import (
	"errors"
	"testing"
)

// decideCase makes a pending proposal of one kind against a user's rule saved by the person.
type decideCase struct {
	name string
	kind string
	// make returns the rule the proposal touches and the proposal.
	make func(t *testing.T, s *Store) (Memory, Proposal)
	// applied says whether the proposal has taken effect on rule.
	applied func(t *testing.T, s *Store, rule Memory) bool
}

func decideCases() []decideCase {
	rule := func(t *testing.T, s *Store) Memory {
		in := personSays(KindRule, "답 말투는 반말", "답 말투")
		in.Body, in.HostSession = "모든 답은 반말로 쓴다", confirmSession
		m, _ := mustSave(t, s, in)
		return m
	}
	return []decideCase{
		{"대체", ProposalSupersede, func(t *testing.T, s *Store) (Memory, Proposal) {
			r := rule(t, s)
			b, _ := mustSave(t, s, aiLearns(KindRule, "답 말투는 존댓말", "다른 주제"))
			p, err := s.Propose(ProposalInput{Kind: ProposalSupersede, Title: "후보로 대체", MemoryIDs: []string{r.ID, b.ID}})
			if err != nil {
				t.Fatal(err)
			}
			return r, p
		}, func(t *testing.T, s *Store, r Memory) bool { return stateOf(t, s, r.ID).State == StateStale }},
		{"낡음", ProposalStale, func(t *testing.T, s *Store) (Memory, Proposal) {
			r := rule(t, s)
			p, err := s.Propose(ProposalInput{Kind: ProposalStale, Title: "낡음 정리", MemoryIDs: []string{r.ID}})
			if err != nil {
				t.Fatal(err)
			}
			return r, p
		}, func(t *testing.T, s *Store, r Memory) bool { return stateOf(t, s, r.ID).State == StateStale }},
		{"고침", ProposalEdit, func(t *testing.T, s *Store) (Memory, Proposal) {
			r := rule(t, s)
			p, err := s.Propose(ProposalInput{Kind: ProposalEdit, Title: "본문 고침", MemoryIDs: []string{r.ID}, Payload: Payload{Body: "모든 답은 존댓말로 쓴다"}})
			if err != nil {
				t.Fatal(err)
			}
			return r, p
		}, func(t *testing.T, s *Store, r Memory) bool { return stateOf(t, s, r.ID).Body != r.Body }},
		{"합침", ProposalMerge, func(t *testing.T, s *Store) (Memory, Proposal) {
			r := rule(t, s)
			b, _ := mustSave(t, s, aiLearns(KindRule, "답 말투 보조", "보조 주제"))
			p, err := s.Propose(ProposalInput{Kind: ProposalMerge, Title: "합치기", MemoryIDs: []string{r.ID, b.ID},
				Payload: Payload{MergedTitle: "답 말투 합본", MergedBody: "합친 본문", Kind: KindRule}})
			if err != nil {
				t.Fatal(err)
			}
			return r, p
		}, func(t *testing.T, s *Store, r Memory) bool { return stateOf(t, s, r.ID).State == StateStale }},
		{"방향", ProposalDirection, func(t *testing.T, s *Store) (Memory, Proposal) {
			r := rule(t, s)
			p, err := s.Propose(ProposalInput{Kind: ProposalDirection, Title: "말투 방향", Body: "앞으로 답은 존댓말로 쓴다", MemoryIDs: []string{r.ID}})
			if err != nil {
				t.Fatal(err)
			}
			return r, p
		}, func(t *testing.T, s *Store, r Memory) bool { return stateOf(t, s, r.ID).State == StateStale }},
		{"재분류", ProposalReclassify, func(t *testing.T, s *Store) (Memory, Proposal) {
			r := rule(t, s)
			p, err := s.Propose(ProposalInput{Kind: ProposalReclassify, Title: "사실로 낮춤", MemoryIDs: []string{r.ID}, Payload: Payload{Kind: KindFact}})
			if err != nil {
				t.Fatal(err)
			}
			return r, p
		}, func(t *testing.T, s *Store, r Memory) bool { return stateOf(t, s, r.ID).Kind != KindRule }},
	}
}

func decideAs(s *Store, p Proposal, who Who, conf *ConfirmWords) (DecideResult, error) {
	return s.Decide(DecideInput{ID: p.ID, Decision: "approve", Who: who, HostSession: confirmSession, Confirm: conf})
}

// 검토 재현 M2: AI 신원의 승인(사용자 말이 있든 없든)은 사용자 말 규칙을 바꾸는 제안을 확인 없이 적용하지 못한다.
func TestDecide_사람이_아닌_승인은_사용자_말_규칙을_확인_없이_바꾸지_못한다(t *testing.T) {
	for _, c := range decideCases() {
		t.Run(c.name, func(t *testing.T) {
			eachAutoMode(t, func(t *testing.T, s *Store) {
				r, p := c.make(t, s)
				for _, who := range []Who{{Actor: ActorAI}, {Actor: ActorAI, UserQuote: "아무 사용자 발화"}} {
					_, err := decideAs(s, p, who, nil)
					needAsk(t, err, r.ID)
					if c.applied(t, s, r) {
						t.Fatalf("확인 없이 적용됐다 (%+v)", who)
					}
					if got, _ := s.GetProposal(p.ID); got.Status != StatusPending {
						t.Fatalf("제안이 대기를 떠났다: %s", got.Status)
					}
				}
				if _, ok, _ := s.ConfirmWaitOf(confirmSession, r.ID); !ok {
					t.Fatal("확인 대기가 남지 않았다")
				}
			})
		})
	}
}

// 물은 뒤의 사용자 발언이 확인이면 적용되고 쓴 대기는 지워진다. 물기 전 발언은 확인이 아니다.
func TestDecide_물은_뒤의_사용자_발언으로_확인하면_적용한다(t *testing.T) {
	for _, c := range decideCases() {
		t.Run(c.name, func(t *testing.T) {
			eachAutoMode(t, func(t *testing.T, s *Store) {
				r, p := c.make(t, s)
				who := Who{Actor: ActorAI, UserQuote: "맞아 바꿔"}
				_, err := decideAs(s, p, who, nil)
				needAsk(t, err, r.ID)
				w := waitOf(t, s, r.ID)
				if _, err := decideAs(s, p, who, &ConfirmWords{SaidAt: w.AskedAt}); needAsk(t, err, r.ID).Refused != ConfirmBeforeAsk {
					t.Fatalf("물기 전 말: %v", err)
				}
				if c.applied(t, s, r) {
					t.Fatal("물기 전 말로 적용됐다")
				}
				res, err := decideAs(s, p, who, &ConfirmWords{SaidAt: w.AskedAt + 1})
				if err != nil {
					t.Fatal(err)
				}
				if !c.applied(t, s, r) || res.Proposal.Status != StatusApproved || res.LedgerID == "" {
					t.Fatalf("확인했는데 적용되지 않았다: %+v", res)
				}
				if _, ok, _ := s.ConfirmWaitOf(confirmSession, r.ID); ok {
					t.Fatal("쓴 대기가 남았다")
				}
			})
		})
	}
}

// 다른 제안의 확인은 이 제안을 확인하지 않는다(대기는 제안 내용의 해시를 지닌다).
func TestDecide_다른_제안을_물은_대기는_이_제안을_확인하지_못한다(t *testing.T) {
	s := supStore(t)
	cs := decideCases()
	r, stale := cs[1].make(t, s)
	edit, err := s.Propose(ProposalInput{Kind: ProposalEdit, Title: "본문 고침", MemoryIDs: []string{r.ID}, Payload: Payload{Body: "모든 답은 존댓말로 쓴다"}})
	if err != nil {
		t.Fatal(err)
	}
	who := Who{Actor: ActorAI, UserQuote: "응"}
	_, err = decideAs(s, stale, who, nil)
	needAsk(t, err, r.ID)
	w := waitOf(t, s, r.ID)
	if _, err := decideAs(s, edit, who, &ConfirmWords{SaidAt: w.AskedAt + 1}); needAsk(t, err, r.ID).Refused != ConfirmOtherBody {
		t.Fatalf("다른 제안: %v", err)
	}
	if stateOf(t, s, r.ID).Body != r.Body {
		t.Fatal("다른 제안의 확인으로 적용됐다")
	}
}

// 면제: 사람(빈 Who 포함)의 승인, 사람 통로의 승인, AI가 추정한 비사용자 말 기억을 건드리는 제안의 승인은 묻지 않는다. 거절은 변경이 아니라 묻지 않는다.
func TestDecide_사람과_AI_추정_기억과_거절은_묻지_않는다(t *testing.T) {
	for _, c := range decideCases() {
		t.Run(c.name+"_사람", func(t *testing.T) {
			s := supStore(t)
			r, p := c.make(t, s)
			if _, err := s.Decide(DecideInput{ID: p.ID, Decision: "approve"}); err != nil || !c.applied(t, s, r) {
				t.Fatalf("사람의 승인: %v", err)
			}
		})
		t.Run(c.name+"_사람_통로", func(t *testing.T) {
			s := supStore(t)
			r, p := c.make(t, s)
			if _, err := s.Decide(DecideInput{ID: p.ID, Decision: "approve", Who: Who{Actor: ActorAI}, TrustLimit: TrustOwner, HostSession: confirmSession}); err != nil || !c.applied(t, s, r) {
				t.Fatalf("사람 통로의 승인: %v", err)
			}
		})
		t.Run(c.name+"_거절", func(t *testing.T) {
			s := supStore(t)
			r, p := c.make(t, s)
			if _, err := s.Decide(DecideInput{ID: p.ID, Decision: "reject", Who: Who{Actor: ActorAI}, HostSession: confirmSession}); err != nil {
				t.Fatal(err)
			}
			if c.applied(t, s, r) {
				t.Fatal("거절이 적용됐다")
			}
			if n, _ := s.confirmWaitCount(); n != 0 {
				t.Fatal("거절이 대기를 남겼다")
			}
		})
	}
	t.Run("AI_추정", func(t *testing.T) {
		s := supStore(t)
		a, _ := mustSave(t, s, aiLearns(KindRule, "AI가 추정한 규칙", "추정 주제"))
		p, err := s.Propose(ProposalInput{Kind: ProposalStale, Title: "낡음", MemoryIDs: []string{a.ID}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decideAs(s, p, Who{Actor: ActorAI, UserQuote: "정리해"}, nil); err != nil {
			if errors.Is(err, ErrConfirmNeeded) {
				t.Fatalf("비사용자 말 기억을 물었다: %v", err)
			}
			t.Fatal(err)
		}
		if stateOf(t, s, a.ID).State != StateStale {
			t.Fatal("적용되지 않았다")
		}
	})
}

// 같은 사용자 말 규칙에 대한 낡음 제안 A의 확인은 대체·합침·방향 제안 B를 확인하지 않는다(대기 해시는 제안 종류와 내용을 지닌다).
func TestDecide_낡음_제안의_대기는_대체_합침_방향_제안을_확인하지_못한다(t *testing.T) {
	s := supStore(t)
	cs := decideCases()
	r, stale := cs[1].make(t, s)
	other, _ := mustSave(t, s, aiLearns(KindRule, "보조 규칙", "보조 주제"))
	others := map[string]ProposalInput{
		"대체": {Kind: ProposalSupersede, Title: "후보로 대체", MemoryIDs: []string{r.ID, other.ID}},
		"합침": {Kind: ProposalMerge, Title: "합치기", MemoryIDs: []string{r.ID, other.ID}, Payload: Payload{MergedTitle: "합본", MergedBody: "합친 본문", Kind: KindRule}},
		"방향": {Kind: ProposalDirection, Title: "말투 방향", Body: "앞으로 존댓말", MemoryIDs: []string{r.ID}},
	}
	who := Who{Actor: ActorAI, UserQuote: "응"}
	_, err := decideAs(s, stale, who, nil)
	needAsk(t, err, r.ID)
	w := waitOf(t, s, r.ID)
	for name, in := range others {
		t.Run(name, func(t *testing.T) {
			b, err := s.Propose(in)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decideAs(s, b, who, &ConfirmWords{SaidAt: w.AskedAt + 1}); needAsk(t, err, r.ID).Refused != ConfirmOtherBody {
				t.Fatalf("다른 제안: %v", err)
			}
			if stateOf(t, s, r.ID).State == StateStale {
				t.Fatal("낡음 제안의 확인으로 적용됐다")
			}
			// 물어서 대기가 바뀌었을 수 있어 다음 회차를 위해 낡음 제안으로 다시 묻는다.
			_, err = decideAs(s, stale, who, nil)
			needAsk(t, err, r.ID)
			w = waitOf(t, s, r.ID)
		})
	}
}
