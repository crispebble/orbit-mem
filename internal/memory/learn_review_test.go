package memory

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func materialSessionIDs(t *testing.T, s *Store, ticket string) []string {
	t.Helper()
	m, err := s.LearnMaterial(ticket, LearnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, ss := range m.Sessions {
		ids = append(ids, ss.Session)
	}
	return ids
}

// 표의 대상 세션은 (직전 완료 표의 cutoff, 이 표의 cutoff]이다. cutoff는 표를 잡은 때 − LearnSettle이라, 정리를 지시받은 세션
// (방금 시작해 요청이 하나뿐이다)과 표를 잡은 뒤 시작한 세션은 이 표가 아니라 다음 표가 본다. 두 표의 구획은 겹치지도 비지도 않는다.
func TestLearn_표의_세션_구획은_겹치지도_비지도_않는다(t *testing.T) {
	s, c := newTestStore(t)
	now := s.nowMs()
	settle := LearnSettle.Milliseconds()
	early := recentSessions(t, s, "early", 5)
	humanSessions(t, s, learnHost, "edge", now-settle)                       // cutoff와 같은 때: 이 표
	humanSessions(t, s, learnHost, "asked", now-settle+1)                    // cutoff 바로 뒤
	humanSessions(t, s, learnHost, "asking", now-time.Minute.Milliseconds()) // 정리를 지시받은 세션
	d, err := s.LearnDue(learnHost)
	if err != nil || d.Until != now-settle || d.Sessions != 6 {
		t.Fatalf("due %+v %v", d, err)
	}
	tk1, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	if tk1.Cutoff != now-settle {
		t.Fatalf("cutoff %d, want %d", tk1.Cutoff, now-settle)
	}
	first := materialSessionIDs(t, s, tk1.Ticket)
	if want := append(slices.Clone(early), "edge-0"); !slices.Equal(first, want) {
		t.Fatalf("first run sessions %v, want %v", first, want)
	}
	c.t = c.t.Add(time.Minute)
	humanSessions(t, s, learnHost, "after", s.nowMs()) // 표를 잡은 뒤 시작했다
	if _, err := s.LearnDone(tk1.Ticket); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(25 * time.Hour)
	more := recentSessions(t, s, "more", 2)
	d, err = s.LearnDue(learnHost)
	if err != nil || d.Since != tk1.Cutoff || d.Sessions != 5 || !d.Due {
		t.Fatalf("second due %+v %v", d, err)
	}
	tk2, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	if tk2.Since != tk1.Cutoff {
		t.Fatalf("second since %d, first cutoff %d", tk2.Since, tk1.Cutoff)
	}
	second := materialSessionIDs(t, s, tk2.Ticket)
	want := append([]string{"asked-0", "asking-0", "after-0"}, more...)
	if !slices.Equal(second, want) {
		t.Fatalf("second run sessions %v, want %v", second, want)
	}
	all := append(slices.Clone(first), second...)
	if len(all) != 11 || len(uniq(all)) != 11 {
		t.Fatalf("runs overlap or miss a session: %v", all)
	}
}

// 사용자 말 기억이 대상인 교정·판정은 받는다(사건일 뿐 기억을 바꾸지 않는다). 「따름+검증」을 세 세션에서 받아도 사용자 말을 담은
// 후보는 확정되지 않고, 원장에 기억 변경 줄이 생기지 않으며, 기억의 상태·버전은 그대로다.
func TestLearnReport_사용자_말_기억이_대상인_교정과_판정은_받되_기억은_바뀌지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	// 사용자 말 출처를 가진 후보(인용 대조에서 낮아진 것과 같은 모양). 사람의 보류 표시 없이 줄만 후보로 둔다: 확정을
	// 막는 것이 보호 검사뿐이게.
	user, _ := mustSave(t, s, userSays(KindRule, "배포는 금요일 오후에 하지 않는다", "deploy-day"))
	if _, err := s.DB().Exec(`UPDATE memories SET state=? WHERE id=?`, StateCandidate, user.ID); err != nil {
		t.Fatal(err)
	}
	user = stateOf(t, s, user.ID)
	if p, _ := s.Protected(user.ID); !p || user.State != StateCandidate {
		t.Fatalf("fixture: protected %v state %s", p, user.State)
	}
	ids := recentSessions(t, s, "u", 5)
	said := "금요일 오후 배포는 하지 말라고 했잖아"
	for _, sid := range ids[:3] {
		injectedEvent(t, s, EventInjectPrompt, sid, map[string]any{"memoryIds": []string{user.ID}})
	}
	if err := s.RecordUtterance(learnHost, ids[0], said, s.Now()); err != nil {
		t.Fatal(err)
	}
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LearnMaterial(tk.Ticket, LearnOptions{}); err != nil {
		t.Fatal(err)
	}
	items := []LearnItem{{Kind: LearnCorrection, Host: learnHost, Session: ids[0], Quote: said, TargetKind: TargetKindMemory, Target: user.ID}}
	for _, sid := range ids[:3] {
		items = append(items, LearnItem{Kind: LearnJudgment, Host: learnHost, Session: sid, MemoryID: user.ID, Verdict: UsageFollowed, Verified: true})
	}
	for _, r := range report(t, s, tk, LearnOptions{}, items...) {
		wantResult(t, r, true, "")
	}
	if n := countRows(t, s, "ledger"); n != 0 {
		t.Fatalf("ledger lines %d", n)
	}
	got := stateOf(t, s, user.ID)
	if got.State != StateCandidate || got.Version != user.Version {
		t.Fatalf("memory changed: state %s version %d (was %d)", got.State, got.Version, user.Version)
	}
	if eventCount(t, s, EventMemoryUsed) != 3 || eventCount(t, s, EventCorrection) != 1 {
		t.Fatalf("events: usage %d correction %d", eventCount(t, s, EventMemoryUsed), eventCount(t, s, EventCorrection))
	}
}

// 재료 JSON은 Runes를 채운 뒤에도 상한(4만 자)을 넘지 않고, Runes는 그 길이와 같다. 상한 바로 아래·위를 한 글자씩 훑는다:
// Runes 칸의 자릿수만큼 길이가 바뀌는 경계가 이 안에 있다.
func TestLearnMaterial_Runes를_채운_길이가_상한을_넘지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	recentSessions(t, s, "b", 5)
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	probe, err := s.LearnMaterial(tk.Ticket, LearnOptions{Digest: func(host, session string) (LearnDigest, error) {
		if strings.HasSuffix(session, "-4") {
			return LearnDigest{Prompts: []string{"x"}}, nil
		}
		return LearnDigest{}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	base := probe.Runes - 1 // 마지막 세션의 발췌 한 글자를 뺀 나머지
	kept, dropped := 0, 0
	for n := LearnMaterialMaxRunes - base - 12; n <= LearnMaterialMaxRunes-base+4; n++ {
		m, err := s.LearnMaterial(tk.Ticket, LearnOptions{Digest: func(host, session string) (LearnDigest, error) {
			if strings.HasSuffix(session, "-4") {
				return LearnDigest{Prompts: []string{strings.Repeat("가", n)}}, nil
			}
			return LearnDigest{}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(m)
		if got := utf8.RuneCount(b); got > LearnMaterialMaxRunes || got != m.Runes {
			t.Fatalf("digest %d: JSON %d runes, Runes %d", n, got, m.Runes)
		}
		if m.DroppedSessions == 0 {
			kept++
		} else {
			dropped++
		}
	}
	if kept == 0 || dropped == 0 {
		t.Fatalf("the sweep did not cross the limit: kept %d dropped %d", kept, dropped)
	}
}

// 이미 이어진 두 기억을 다시 이으라는 항목은 실패가 아니라 건너뜀이다.
func TestLearnReport_이미_이어진_연결은_건너뛴다(t *testing.T) {
	s, _ := newTestStore(t)
	a, _ := mustSave(t, s, aiLearns(KindLesson, "롤백은 이전 태그로 한다", ""))
	b, _ := mustSave(t, s, aiLearns(KindLesson, "시험 DB는 지우지 않는다", ""))
	tk, _ := materialRun(t, s, LearnOptions{})
	rs := report(t, s, tk, LearnOptions{},
		LearnItem{Kind: LearnLink, MemoryID: a.ID, OtherID: b.ID},
		LearnItem{Kind: LearnLink, MemoryID: b.ID, OtherID: a.ID},
	)
	wantResult(t, rs[0], true, "")
	wantResult(t, rs[1], false, LearnRejectSkipped)
}

// 세션 id가 ASCII가 아니어도 서브에이전트 요청 키(「세션/에이전트」)의 주입을 그 세션 것으로 보고, 이름이 그 세션으로 시작하는
// 다른 세션은 섞지 않는다. 교정도 판정처럼 정리 에이전트 자신의 주입을 넣은 기억으로 치지 않는다.
func TestLearnReport_ASCII가_아닌_세션과_정리_에이전트_주입을_판정과_교정이_같이_다룬다(t *testing.T) {
	s, _ := newTestStore(t)
	m, _ := mustSave(t, s, aiLearns(KindLesson, "롤백은 이전 태그로 한다", ""))
	own, _ := mustSave(t, s, aiLearns(KindLesson, "정리 에이전트만 받은 기억", ""))
	recentSessions(t, s, "n", 4)
	now := s.nowMs()
	humanSessions(t, s, learnHost, "세션가", now-time.Hour.Milliseconds())
	sid := "세션가-0"
	injectedEvent(t, s, EventInjectSubagent, sid+"/일꾼", map[string]any{"memoryIds": []string{m.ID}})
	injectedEvent(t, s, EventInjectPrompt, sid+"나", map[string]any{"memoryIds": []string{own.ID}})
	injectedEvent(t, s, EventInjectSubagent, sid+"/정리", map[string]any{"memoryIds": []string{own.ID}, "agentType": "cleanup-kind"})
	said := "롤백은 이전 태그로 하라고 했잖아"
	if err := s.RecordUtterance(learnHost, sid, said, s.Now()); err != nil {
		t.Fatal(err)
	}
	o := LearnOptions{SkipAgent: "cleanup-kind"}
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	mat, err := s.LearnMaterial(tk.Ticket, o)
	if err != nil {
		t.Fatal(err)
	}
	if ss, ok := sessionOf(mat, sid); !ok || !slices.Equal(ss.Injected, []string{m.ID}) {
		t.Fatalf("injected %+v", ss)
	}
	rs := report(t, s, tk, o,
		LearnItem{Kind: LearnJudgment, Host: learnHost, Session: sid, MemoryID: m.ID, Verdict: UsageFollowed},
		LearnItem{Kind: LearnCorrection, Host: learnHost, Session: sid, Quote: said, TargetKind: TargetKindMemory, Target: own.ID},
	)
	wantResult(t, rs[0], true, "")
	wantResult(t, rs[1], true, "")
	evs, err := s.Events(EventFilter{FromDay: "0000", ToDay: "9999", KindPrefix: EventCorrection})
	if err != nil || len(evs) != 1 || !strings.Contains(string(evs[0].Data), `"injected":"no"`) {
		t.Fatalf("correction events %v %v", evs, err)
	}
}
