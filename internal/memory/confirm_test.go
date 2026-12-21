package memory

// 규칙·결정의 대화 확인 대체(명세 U-1~U-7, 계획 T4·D5). 사용자 말 규칙·결정을 다른 사용자 말이 바꾸려 하면 저장은 아무것도
// 쓰지 않고 확인을 청하며(confirm_waits에는 새 본문 해시만), 세 조건(실제 세션, 확인 뒤의 발언, 열린 대기 행의 새 본문 해시)을
// 모두 채운 확인만 옛 기억을 낡게 한다. 자동 모드 켬·끔과 무관하므로 두 값 모두 본다.

import (
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

const confirmSession = "sess-1"

// userRuling is a rule or decision the user said, from the host session confirmSession.
func userRuling(kind, title, body, topic string) SaveInput {
	in := userSays(kind, title, topic)
	in.Body = body
	in.HostSession = confirmSession
	return in
}

func memoryCount(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM memories`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// confirmedLines are the ledger lines of a replacement the user confirmed (a supersede kept as approved) of old.
func confirmedLines(t *testing.T, s *Store, old string) []LedgerEntry {
	t.Helper()
	var out []LedgerEntry
	for _, e := range mustLedger(t, s) {
		if e.ProposalKind == ProposalSupersede && slices.Equal(e.Targets, []string{old}) && !s.isAuto(e) {
			out = append(out, e)
		}
	}
	return out
}

func (s *Store) confirmWaitCount() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM confirm_waits`).Scan(&n)
	return n, err
}

func eachAutoMode(t *testing.T, f func(t *testing.T, s *Store)) {
	for _, auto := range []bool{false, true} {
		t.Run(map[bool]string{false: "자동_모드_끔", true: "자동_모드_켬"}[auto], func(t *testing.T) {
			s := supStore(t)
			s.Policy.AutoMode = auto
			f(t, s)
		})
	}
}

// askFor saves old, then the new words over it, and checks that the save asked and wrote nothing.
func askFor(t *testing.T, s *Store, old, nw SaveInput) (Memory, SaveReport) {
	t.Helper()
	o, _ := mustSave(t, s, old)
	before := memoryCount(t, s)
	m, rep := mustSave(t, s, nw)
	if m.ID != "" || len(rep.Asks) != 1 || rep.Asks[0].ID != o.ID || rep.Asks[0].Title != o.Title || len(rep.Superseded) != 0 {
		t.Fatalf("묻지 않았다: m=%+v rep=%+v", m, rep)
	}
	if n := memoryCount(t, s); n != before {
		t.Fatalf("확인을 청하는 저장이 기억을 썼다: %d → %d", before, n)
	}
	if got := stateOf(t, s, o.ID); got.State != StateConfirmed || got.Version != o.Version {
		t.Fatalf("옛 기억이 바뀌었다: %+v", got)
	}
	return o, rep
}

// U-1: 같은 범위·주제의 사용자 말 규칙·결정(사람의 방식 user 범위 포함)과 supersedes로 지목한 것을 다른 본문의 사용자 말이 바꾸려
// 하면 확인을 청하고 아무것도 쓰지 않는다. 확인 대기 행에는 세션·옛 id·새 본문 해시·만료만 남는다(원문 없음).
func TestConfirm_사용자_말_규칙_결정을_다른_사용자_말이_바꾸려_하면_묻고_쓰지_않는다(t *testing.T) {
	eachAutoMode(t, func(t *testing.T, s *Store) {
		body := "모든 답은 존댓말로 쓴다"
		o, rep := askFor(t, s, userRuling(KindRule, "답 말투", "모든 답은 반말로 쓴다", "답 말투"), userRuling(KindRule, "답 말투는 존댓말", body, "답 말투"))
		if rep.Asks[0].Refused != "" {
			t.Fatalf("확인을 주지 않은 저장에 거절 사유: %+v", rep.Asks[0])
		}
		w, ok, err := s.ConfirmWaitOf(confirmSession, o.ID)
		if err != nil || !ok {
			t.Fatalf("확인 대기가 없다: %v %v", ok, err)
		}
		if w.ExpiresAt-w.AskedAt != ConfirmWaitTTL.Milliseconds() || w.AskedAt <= 0 || w.NewHash == "" {
			t.Fatalf("대기 %+v", w)
		}
		var raw string
		_ = s.db.QueryRow(`SELECT session||old_id||new_hash FROM confirm_waits`).Scan(&raw)
		if strings.Contains(raw, "존댓말") || strings.Contains(raw, body) {
			t.Fatalf("대기 행에 글이 남았다: %q", raw)
		}

		// 결정, 저장소 범위, 주제가 달라 supersedes로 지목한 경우도 같다.
		d := userRuling(KindDecision, "배포 요일은 금요일", "", "배포 요일")
		d.Scope = replScope
		nd := userRuling(KindDecision, "배포 요일은 목요일", "", "다른 주제")
		nd.Scope = replScope
		od, _ := mustSave(t, s, d)
		nd.Supersedes = []string{od.ID}
		if m, rep := mustSave(t, s, nd); m.ID != "" || len(rep.Asks) != 1 || rep.Asks[0].ID != od.ID {
			t.Fatalf("supersedes 지목: %+v %+v", m, rep)
		}
	})
}

// U-2: 세 조건(실제 세션, 대기 뒤의 발언, 열려 있고 만료 전인 대기 행의 새 본문 해시)을 채우면 옛 기억은 낡음, 새 기억은 확정이고
// 원장에 사람이 고른 대체로 남아 되돌릴 수 있다. 대기 행은 한 번 쓰고 사라진다.
func TestConfirm_세_조건을_채운_확인이면_대체하고_원장에_남는다(t *testing.T) {
	eachAutoMode(t, func(t *testing.T, s *Store) {
		nw := userRuling(KindRule, "답 말투는 존댓말", "모든 답은 존댓말로 쓴다", "답 말투")
		o, _ := askFor(t, s, userRuling(KindRule, "답 말투", "모든 답은 반말로 쓴다", "답 말투"), nw)
		w, _, _ := s.ConfirmWaitOf(confirmSession, o.ID)
		nw.Replaces, nw.Confirm = o.ID, &ConfirmWords{SaidAt: w.AskedAt + 1}
		m, rep := mustSave(t, s, nw)
		if len(rep.Asks) != 0 || !slices.Contains(rep.Superseded, o.ID) || m.State != StateConfirmed {
			t.Fatalf("대체하지 않았다: %+v %+v", m, rep)
		}
		if got := stateOf(t, s, o.ID); got.State != StateStale || got.SupersededBy != m.ID {
			t.Fatalf("옛 기억 %+v", got)
		}
		if _, ok, _ := s.ConfirmWaitOf(confirmSession, o.ID); ok {
			t.Fatal("쓴 대기 행이 남았다")
		}
		lines := confirmedLines(t, s, o.ID)
		if len(lines) != 1 || len(autoReplaceLines(t, s, o.ID)) != 0 {
			t.Fatalf("원장: 확인 대체 %d줄", len(lines))
		}
		// 원장에서 되돌리면 옛 기억이 돌아오고 새 기억은 후보다.
		if _, err := s.RevertChange(lines[0].ID, Who{}, "잘못 확인함"); err != nil {
			t.Fatal(err)
		}
		if stateOf(t, s, o.ID).State != StateConfirmed || stateOf(t, s, m.ID).State != StateCandidate {
			t.Fatalf("되돌림: old %s new %s", stateOf(t, s, o.ID).State, stateOf(t, s, m.ID).State)
		}
		// 쓴 확인은 다시 쓰이지 않는다: 되돌린 뒤 같은 확인을 다시 실어도 대체하지 않고 다시 묻는다.
		if again, rep := mustSave(t, s, nw); again.ID != "" || len(rep.Asks) != 1 || rep.Asks[0].Refused != ConfirmNoWait {
			t.Fatalf("쓴 확인이 다시 쓰였다: %+v %+v", again, rep)
		}
		if stateOf(t, s, o.ID).State != StateConfirmed {
			t.Fatal("옛 기억이 다시 낡았다")
		}
	})
}

// U-2 실패 경로와 D5: 조건 하나라도 빠지면 대체하지 않고 사유를 답하며 아무것도 쓰지 않는다. 이어받은 대화에 복사된 옛 「맞아」는
// 대기보다 앞선 발언이라 막힌다(before_ask).
func TestConfirm_조건이_빠진_확인은_사유와_함께_거절하고_쓰지_않는다(t *testing.T) {
	old := userRuling(KindDecision, "배포는 금요일", "배포는 금요일 오후에만 한다", "배포 요일")
	nw := userRuling(KindDecision, "배포는 목요일", "배포는 목요일 오전에 한다", "배포 요일")
	cases := []struct {
		name  string
		setup func(t *testing.T, s *Store, o Memory, in *SaveInput) // in은 확인을 실은 저장(Replaces·Confirm 채움)
		want  ConfirmRefusal
	}{
		{"세션을_모름", func(t *testing.T, s *Store, o Memory, in *SaveInput) {
			ask(t, s, *in)
			in.HostSession = ""
		}, ConfirmNoSession},
		{"묻지_않았음", func(t *testing.T, s *Store, o Memory, in *SaveInput) {}, ConfirmNoWait},
		{"다른_세션의_대기", func(t *testing.T, s *Store, o Memory, in *SaveInput) {
			ask(t, s, *in)
			in.HostSession = "sess-2"
		}, ConfirmNoWait},
		{"만료", func(t *testing.T, s *Store, o Memory, in *SaveInput) {
			ask(t, s, *in)
			base := s.Now()
			s.Now = func() time.Time { return base.Add(ConfirmWaitTTL + time.Minute) }
		}, ConfirmExpired},
		{"다른_본문", func(t *testing.T, s *Store, o Memory, in *SaveInput) {
			other := *in
			other.Body = "배포는 수요일에 한다"
			ask(t, s, other)
		}, ConfirmOtherBody},
		{"기록에_없는_말", func(t *testing.T, s *Store, o Memory, in *SaveInput) {
			ask(t, s, *in)
			in.Confirm.SaidAt = 0
		}, ConfirmNotSaid},
		{"대기와_같은_때의_말", func(t *testing.T, s *Store, o Memory, in *SaveInput) {
			w := ask(t, s, *in)
			in.Confirm.SaidAt = w.AskedAt
		}, ConfirmBeforeAsk},
		{"이어받은_대화에_복사된_옛_말", func(t *testing.T, s *Store, o Memory, in *SaveInput) {
			w := ask(t, s, *in)
			in.Confirm.SaidAt = w.AskedAt - time.Hour.Milliseconds()
		}, ConfirmBeforeAsk},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eachAutoMode(t, func(t *testing.T, s *Store) {
				o, _ := mustSave(t, s, old)
				in := nw
				in.Replaces, in.Confirm = o.ID, &ConfirmWords{SaidAt: s.Now().Add(time.Hour).UnixMilli()}
				c.setup(t, s, o, &in)
				before := memoryCount(t, s)
				m, rep := mustSave(t, s, in)
				if m.ID != "" || len(rep.Asks) != 1 || rep.Asks[0].Refused != c.want || len(rep.Superseded) != 0 {
					t.Fatalf("m=%+v rep=%+v, want %s", m, rep, c.want)
				}
				if n := memoryCount(t, s); n != before {
					t.Fatalf("거절한 확인이 기억을 썼다: %d → %d", before, n)
				}
				if got := stateOf(t, s, o.ID); got.State != StateConfirmed || got.Version != o.Version {
					t.Fatalf("옛 기억 %+v", got)
				}
				if len(confirmedLines(t, s, o.ID)) != 0 {
					t.Fatal("원장에 남았다")
				}
			})
		})
	}
}

// ask saves in without a confirmation (Replaces kept) and gives the wait it left.
func ask(t *testing.T, s *Store, in SaveInput) ConfirmWait {
	t.Helper()
	in.Confirm = nil
	_, rep := mustSave(t, s, in)
	if len(rep.Asks) != 1 {
		t.Fatalf("묻지 않았다: %+v", rep)
	}
	w, ok, err := s.ConfirmWaitOf(in.HostSession, rep.Asks[0].ID)
	if err != nil || !ok {
		t.Fatalf("대기 없음: %v", err)
	}
	return w
}

// 다시 물어도 같은 본문의 열린 대기는 처음 물은 때를 지킨다(그 사이 사용자가 한 「응」이 쓰인다). 다른 본문이면 새로 묻는다.
func TestConfirm_다시_물으면_같은_본문은_처음_때를_지키고_다른_본문은_새로_묻는다(t *testing.T) {
	s := supStore(t)
	nw := userRuling(KindRule, "답 말투는 존댓말", "모든 답은 존댓말로 쓴다", "답 말투")
	o, _ := mustSave(t, s, userRuling(KindRule, "답 말투", "모든 답은 반말로 쓴다", "답 말투"))
	first := ask(t, s, nw)
	if again := ask(t, s, nw); again != first {
		t.Fatalf("같은 본문 다시 묻기: %+v → %+v", first, again)
	}
	other := nw
	other.Body = "모든 답은 짧은 존댓말로 쓴다"
	if w := ask(t, s, other); w.AskedAt <= first.AskedAt || w.NewHash == first.NewHash {
		t.Fatalf("다른 본문: %+v → %+v", first, w)
	}
	_ = o
}

// U-3: 짧은 확인(「응」)도 그 발언 전체와 같으면 지나간다. 짧은 말의 대조는 MatchQuote가 하고(utterance_test), 여기서는 대기 뒤
// 발언이면 대체가 된다는 것만 본다. 발언 기록·대조는 세션을 좁혀 한다.
func TestConfirm_짧은_확인도_그_세션의_대기_뒤_발언이면_지나간다(t *testing.T) {
	s := supStore(t)
	nw := userRuling(KindDecision, "배포는 목요일", "배포는 목요일 오전에 한다", "배포 요일")
	o, _ := mustSave(t, s, userRuling(KindDecision, "배포는 금요일", "배포는 금요일 오후에만 한다", "배포 요일"))
	w := ask(t, s, nw)
	if err := s.RecordUtterance("claude", "sess-2", "응", s.Now()); err != nil { // 다른 대화의 「응」
		t.Fatal(err)
	}
	if m, _, _ := s.MatchQuote("claude", confirmSession, "응"); m == QuoteMatched {
		t.Fatal("다른 세션의 발언이 이 세션에서 맞았다")
	}
	if err := s.RecordUtterance("claude", confirmSession, "응", s.Now()); err != nil {
		t.Fatal(err)
	}
	m, at, err := s.MatchQuote("claude", confirmSession, "응")
	if err != nil || m != QuoteMatched || at <= w.AskedAt {
		t.Fatalf("대조 %s %d (대기 %d) %v", m, at, w.AskedAt, err)
	}
	nw.Replaces, nw.Confirm = o.ID, &ConfirmWords{SaidAt: at}
	if _, rep := mustSave(t, s, nw); !slices.Contains(rep.Superseded, o.ID) {
		t.Fatalf("짧은 확인이 지나가지 못했다: %+v", rep)
	}
}

// U-7: 정규화한 본문이 같은 재저장, 사람(명령줄 actor user)·사람 통로(TrustOwner)의 저장은 묻지 않고 바뀐다.
func TestConfirm_같은_본문_사람_통로는_묻지_않는다(t *testing.T) {
	old := userRuling(KindRule, "답 말투", "모든 답은 존댓말로 쓴다", "답 말투")
	for name, nw := range map[string]SaveInput{
		"같은_본문": func() SaveInput {
			in := userRuling(KindRule, "답 말투는 존댓말로", "  모든 답은   존댓말로 쓴다. ", "답 말투")
			return in
		}(),
		"사람": func() SaveInput {
			in := userRuling(KindRule, "답 말투는 반말로", "모든 답은 반말로 쓴다", "답 말투")
			in.Who = Who{Actor: ActorUser}
			return in
		}(),
		"사람_통로": func() SaveInput {
			in := userRuling(KindRule, "답 말투는 반말로", "모든 답은 반말로 쓴다", "답 말투")
			in.TrustLimit = TrustOwner
			return in
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			eachAutoMode(t, func(t *testing.T, s *Store) {
				o, _ := mustSave(t, s, old)
				m, rep := mustSave(t, s, nw)
				if len(rep.Asks) != 0 || !slices.Contains(rep.Superseded, o.ID) || stateOf(t, s, o.ID).SupersededBy != m.ID {
					t.Fatalf("묻지 않고 바뀌어야 한다: %+v", rep)
				}
				if n, _ := s.confirmWaitCount(); n != 0 {
					t.Fatalf("대기 %d행", n)
				}
			})
		})
	}
}

// U-5: 새 쪽이 사용자 말이 아닌 어긋남(AI 추정)은 묻지 않는다. 사용자 말 쪽이 현재 값이고 AI 쪽은 후보로 어긋남에 남는다.
func TestConfirm_AI_추정은_묻지_않고_사용자_말이_현재_값이다(t *testing.T) {
	eachAutoMode(t, func(t *testing.T, s *Store) {
		o, _ := mustSave(t, s, userRuling(KindRule, "답 말투", "모든 답은 존댓말로 쓴다", "답 말투"))
		ai := aiLearns(KindRule, "답 말투는 반말", "답 말투")
		ai.Body, ai.HostSession = "모든 답은 반말로 쓴다", confirmSession
		m, rep := mustSave(t, s, ai)
		if len(rep.Asks) != 0 || !slices.Contains(rep.Conflicts, o.ID) || m.State != StateCandidate {
			t.Fatalf("m=%+v rep=%+v", m, rep)
		}
		if stateOf(t, s, o.ID).State != StateConfirmed || !hasConflictFlag(t, s, m.ID, o.ID) {
			t.Fatal("사용자 말이 현재 값이 아니다")
		}
		if n, _ := s.confirmWaitCount(); n != 0 {
			t.Fatalf("대기 %d행", n)
		}
	})
}

// 사용자 말이 아닌 옛 규칙(AI 후보)은 지금처럼 사용자 말이 묻지 않고 대체한다: 확인은 사용자 말끼리만이다.
func TestConfirm_옛_쪽이_사용자_말이_아니면_묻지_않고_대체한다(t *testing.T) {
	s := supStore(t)
	ai := aiLearns(KindRule, "답 말투는 반말", "답 말투")
	ai.Body = "모든 답은 반말로 쓴다"
	o, _ := mustSave(t, s, ai)
	_, rep := mustSave(t, s, userRuling(KindRule, "답 말투는 존댓말", "모든 답은 존댓말로 쓴다", "답 말투"))
	if len(rep.Asks) != 0 || !slices.Contains(rep.Superseded, o.ID) {
		t.Fatalf("rep %+v", rep)
	}
}

// U-4: 사용자가 아니라고 하면(resolve skip) 기억은 아무것도 바뀌지 않고, 그 대화의 대기만 닫혀 뒤늦은 「응」이 확인으로 쓰이지 않는다.
func TestConfirm_건너뛰면_대기만_닫힌다(t *testing.T) {
	s := supStore(t)
	nw := userRuling(KindRule, "답 말투는 존댓말", "모든 답은 존댓말로 쓴다", "답 말투")
	o, _ := mustSave(t, s, userRuling(KindRule, "답 말투", "모든 답은 반말로 쓴다", "답 말투"))
	w := ask(t, s, nw)
	before := memoryCount(t, s)
	n, err := s.DropConfirmWaits(confirmSession, nw)
	if err != nil || n != 1 {
		t.Fatalf("닫은 대기 %d %v", n, err)
	}
	if memoryCount(t, s) != before || stateOf(t, s, o.ID).Version != o.Version {
		t.Fatal("건너뛰기가 기억을 바꿨다")
	}
	nw.Replaces, nw.Confirm = o.ID, &ConfirmWords{SaidAt: w.AskedAt + 1}
	if _, rep := mustSave(t, s, nw); len(rep.Asks) != 1 || rep.Asks[0].Refused != ConfirmNoWait {
		t.Fatalf("닫힌 대기로 대체됐다: %+v", rep)
	}
}

// 한 번 쓴 확인은 다시 쓰이지 않는다: 여러 연결이 같은 확인으로 동시에 저장해도 원장의 확인 대체는 한 줄이다.
func TestConfirm_같은_확인으로_동시에_저장해도_대체는_한_번이다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "m.db")
	open := func() *Store {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	s := open()
	nw := userRuling(KindRule, "답 말투는 존댓말", "모든 답은 존댓말로 쓴다", "답 말투")
	o, _ := mustSave(t, s, userRuling(KindRule, "답 말투", "모든 답은 반말로 쓴다", "답 말투"))
	w := ask(t, s, nw)
	const n = 4
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, n)
	for i := range n {
		c := open()
		in := nw
		// 같은 제목 단축을 피해 저마다 새 기억으로 오되, 확인이 묻은 제목(끝 문장부호를 뺀 정규화)은 같게 한다.
		in.Title = in.Title + strings.Repeat(".", i)
		in.Replaces, in.Confirm = o.ID, &ConfirmWords{SaidAt: w.AskedAt + 1}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, errs[i] = c.SaveWith(in)
		}()
	}
	close(start)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := len(confirmedLines(t, s, o.ID)); got != 1 {
		t.Fatalf("확인 대체 원장 %d줄", got)
	}
}

// U-6의 재료: 사용자 말을 담은 규칙·결정만 고른다.
func TestUserWordRulings_사용자_말_규칙_결정만_고른다(t *testing.T) {
	s := supStore(t)
	r, _ := mustSave(t, s, userSays(KindRule, "답은 존댓말로", "답 말투"))
	d, _ := mustSave(t, s, userSays(KindDecision, "배포는 금요일", "배포 요일"))
	f, _ := mustSave(t, s, userSays(KindFact, "저장소 언어는 Go", "언어"))
	a, _ := mustSave(t, s, aiLearns(KindRule, "커밋은 작게", "커밋 크기"))
	got, err := s.UserWordRulings([]string{r.ID, d.ID, f.ID, a.ID, "m-none"})
	if err != nil {
		t.Fatal(err)
	}
	if !got[r.ID] || !got[d.ID] || got[f.ID] || got[a.ID] || len(got) != 2 {
		t.Fatalf("%v", got)
	}
}
