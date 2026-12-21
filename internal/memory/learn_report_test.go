package memory

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// materialRun makes five sessions, takes the lock and the material. It gives the ticket and the sessions.
func materialRun(t *testing.T, s *Store, o LearnOptions) (LearnTicket, []string) {
	t.Helper()
	ids := recentSessions(t, s, fmt.Sprintf("r%d", time.Now().UnixNano()), 5)
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LearnMaterial(tk.Ticket, o); err != nil {
		t.Fatal(err)
	}
	return tk, ids
}

func report(t *testing.T, s *Store, tk LearnTicket, o LearnOptions, items ...LearnItem) []LearnItemResult {
	t.Helper()
	res, err := s.LearnReport(tk.Ticket, items, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != len(items) {
		t.Fatalf("results %d for %d items", len(res.Items), len(items))
	}
	return res.Items
}

func wantResult(t *testing.T, r LearnItemResult, applied bool, reason string) {
	t.Helper()
	if r.Applied != applied || r.Reason != reason {
		t.Fatalf("item %d (%s): applied %v reason %q, want %v %q", r.Index, r.Kind, r.Applied, r.Reason, applied, reason)
	}
}

func eventCount(t *testing.T, s *Store, kind string) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM events WHERE kind=?`, kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLearnReport_교정은_그_세션_발언에_있는_인용만_센다(t *testing.T) {
	s, _ := newTestStore(t)
	tk, ids := materialRun(t, s, LearnOptions{})
	said := "배포는 금요일 오후에 하지 말라고 했잖아"
	if err := s.RecordUtterance(learnHost, ids[1], said, s.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordUtterance(learnHost, ids[2], "로그는 일주일 지나면 지워도 된다고 했어", s.Now()); err != nil {
		t.Fatal(err)
	}
	rs := report(t, s, tk, LearnOptions{},
		LearnItem{Kind: LearnCorrection, Host: learnHost, Session: ids[1], Quote: said, TargetKind: TargetKindSkill, Target: "deploy"},
		LearnItem{Kind: LearnCorrection, Host: learnHost, Session: ids[1], Quote: "로그는 일주일 지나면 지워도 된다고 했어"}, // 다른 세션의 말
		LearnItem{Kind: LearnCorrection, Host: learnHost, Session: ids[1], Quote: "배포는 금요일 오전에 하라고 했잖아"},    // 지어낸 말
		LearnItem{Kind: LearnCorrection, Host: learnHost, Session: ids[3], Quote: said},                     // 발언 기록이 없는 세션
	)
	wantResult(t, rs[0], true, "")
	wantResult(t, rs[1], false, LearnRejectQuote)
	wantResult(t, rs[2], false, LearnRejectQuote)
	wantResult(t, rs[3], false, LearnRejectQuoteUnchecked)
	if n := eventCount(t, s, EventCorrection); n != 1 {
		t.Fatalf("correction events %d", n)
	}
}

func TestLearnReport_판정은_그_세션에_넣은_기억에만_받고_무관은_상시_핵심에_받지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	recalled, _ := mustSave(t, s, aiLearns(KindLesson, "롤백은 이전 태그로 한다", ""))
	pinned, _ := mustSave(t, s, aiLearns(KindRule, "답은 존댓말로", "reply-tone"))
	if _, err := s.DB().Exec(`UPDATE memories SET pinned=1 WHERE id=?`, pinned.ID); err != nil {
		t.Fatal(err)
	}
	notIn, _ := mustSave(t, s, aiLearns(KindLesson, "넣지 않은 기억", ""))
	onlyAgent, _ := mustSave(t, s, aiLearns(KindLesson, "정리 에이전트만 받은 기억", ""))
	ids := recentSessions(t, s, "j", 5)
	sid := ids[0]
	injectedEvent(t, s, EventInjectPrompt, sid, map[string]any{"memoryIds": []string{recalled.ID, pinned.ID}})
	injectedEvent(t, s, EventInjectSubagent, sid+"/cleanup", map[string]any{"memoryIds": []string{onlyAgent.ID}, "agentType": "cleanup-kind"})
	o := LearnOptions{SkipAgent: "cleanup-kind"}
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LearnMaterial(tk.Ticket, o); err != nil {
		t.Fatal(err)
	}
	rs := report(t, s, tk, o,
		LearnItem{Kind: LearnJudgment, Host: learnHost, Session: sid, MemoryID: recalled.ID, Verdict: UsageIrrelevant},
		LearnItem{Kind: LearnJudgment, Host: learnHost, Session: sid, MemoryID: pinned.ID, Verdict: UsageIrrelevant},
		LearnItem{Kind: LearnJudgment, Host: learnHost, Session: sid, MemoryID: pinned.ID, Verdict: UsageFollowed},
		LearnItem{Kind: LearnJudgment, Host: learnHost, Session: sid, MemoryID: notIn.ID, Verdict: UsageFollowed},
		LearnItem{Kind: LearnJudgment, Host: learnHost, Session: sid, MemoryID: onlyAgent.ID, Verdict: UsageFollowed},
		LearnItem{Kind: LearnJudgment, Host: learnHost, Session: ids[1], MemoryID: recalled.ID, Verdict: UsageFollowed},
		LearnItem{Kind: LearnJudgment, Host: learnHost, Session: sid, MemoryID: recalled.ID, Verdict: "maybe"},
	)
	wantResult(t, rs[0], true, "")
	wantResult(t, rs[1], false, LearnRejectPinned)
	wantResult(t, rs[2], true, "")
	wantResult(t, rs[3], false, LearnRejectNotInjected)
	wantResult(t, rs[4], false, LearnRejectNotInjected)
	wantResult(t, rs[5], false, LearnRejectNotInjected)
	wantResult(t, rs[6], false, LearnRejectInvalid)
	if n := eventCount(t, s, EventMemoryUsed); n != 2 {
		t.Fatalf("usage events %d", n)
	}
}

// 판정·교정의 멱등 키는 표와 무관하다: 만료된 표에서 센 것을 다음 표가 다시 세지 않는다.
func TestLearnReport_같은_교정과_판정은_표가_달라도_한_번만_센다(t *testing.T) {
	s, c := newTestStore(t)
	m, _ := mustSave(t, s, aiLearns(KindLesson, "롤백은 이전 태그로 한다", ""))
	ids := recentSessions(t, s, "i", 5)
	injectedEvent(t, s, EventInjectPrompt, ids[0], map[string]any{"memoryIds": []string{m.ID}})
	said := "배포는 금요일 오후에 하지 말라고 했잖아"
	if err := s.RecordUtterance(learnHost, ids[0], said, s.Now()); err != nil {
		t.Fatal(err)
	}
	items := []LearnItem{
		{Kind: LearnJudgment, Host: learnHost, Session: ids[0], MemoryID: m.ID, Verdict: UsageFollowed},
		{Kind: LearnCorrection, Host: learnHost, Session: ids[0], Quote: said},
	}
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LearnMaterial(tk.Ticket, LearnOptions{}); err != nil {
		t.Fatal(err)
	}
	rs := report(t, s, tk, LearnOptions{}, items...)
	wantResult(t, rs[0], true, "")
	wantResult(t, rs[1], true, "")
	again := report(t, s, tk, LearnOptions{}, LearnItem{Kind: LearnJudgment, Host: learnHost, Session: ids[0], MemoryID: m.ID, Verdict: UsageViolated})
	wantResult(t, again[0], false, LearnRejectRepeat)
	c.t = c.t.Add(LearnRunTTL + LearnInterval + time.Minute) // 첫 표는 끝내지 못하고 만료되고, 24시간 뒤에 다음 표가 잡힌다
	tk2, _ := materialRun(t, s, LearnOptions{})
	rs = report(t, s, tk2, LearnOptions{}, items...)
	wantResult(t, rs[0], false, LearnRejectRepeat)
	wantResult(t, rs[1], false, LearnRejectRepeat)
	if eventCount(t, s, EventMemoryUsed) != 1 || eventCount(t, s, EventCorrection) != 1 {
		t.Fatalf("counted twice: usage %d correction %d", eventCount(t, s, EventMemoryUsed), eventCount(t, s, EventCorrection))
	}
}

// 사용자 말을 담은 기억은 합침(남는 쪽·흡수되는 쪽)·낡음·주제·연결(양 끝) 어느 것으로도 바뀌지 않는다.
func TestLearnReport_사용자_말_기억은_어느_종류로도_바꾸지_못한다(t *testing.T) {
	s, _ := newTestStore(t)
	user, _ := mustSave(t, s, userSays(KindRule, "배포는 금요일 오후에 하지 않는다", ""))
	if p, _ := s.Protected(user.ID); !p {
		t.Fatal("fixture: not the user's words")
	}
	ai1, _ := mustSave(t, s, aiLearns(KindLesson, "롤백은 이전 태그로 한다", ""))
	ai2, _ := mustSave(t, s, aiLearns(KindLesson, "시험은 임시 폴더에서 돈다", ""))
	tk, _ := materialRun(t, s, LearnOptions{})
	rs := report(t, s, tk, LearnOptions{},
		LearnItem{Kind: LearnMerge, MemoryID: user.ID, Absorb: []string{ai1.ID}},
		LearnItem{Kind: LearnMerge, MemoryID: ai1.ID, Absorb: []string{ai2.ID, user.ID}},
		LearnItem{Kind: LearnStale, MemoryID: user.ID},
		LearnItem{Kind: LearnTopic, MemoryID: user.ID, Topic: "deploy-day"},
		LearnItem{Kind: LearnLink, MemoryID: user.ID, OtherID: ai1.ID},
		LearnItem{Kind: LearnLink, MemoryID: ai1.ID, OtherID: user.ID},
	)
	for _, r := range rs {
		wantResult(t, r, false, LearnRejectProtected)
	}
	for _, id := range []string{user.ID, ai1.ID, ai2.ID} {
		got := stateOf(t, s, id)
		if got.Version != 1 || got.State == StateStale || got.Topic != "" || len(got.Links) != 0 {
			t.Fatalf("%s changed: %+v", id, got)
		}
	}
	var proposals int
	s.DB().QueryRow(`SELECT COUNT(*) FROM proposals`).Scan(&proposals)
	if proposals != 0 {
		t.Fatalf("proposals left by rejected items: %d", proposals)
	}
}

func TestLearnReport_표_하나당_50개를_넘는_항목은_거절한다(t *testing.T) {
	s, _ := newTestStore(t)
	tk, _ := materialRun(t, s, LearnOptions{})
	batch := func(n int) []LearnItem {
		var out []LearnItem
		for i := range n {
			out = append(out, LearnItem{Kind: LearnStale, MemoryID: fmt.Sprintf("m-none-%d", i)})
		}
		return out
	}
	first := report(t, s, tk, LearnOptions{}, batch(30)...)
	second := report(t, s, tk, LearnOptions{}, batch(25)...)
	over := 0
	for _, r := range append(first, second...) {
		if r.Reason == LearnRejectOverLimit {
			over++
		}
	}
	if over != 5 || second[19].Reason == LearnRejectOverLimit || second[20].Reason != LearnRejectOverLimit {
		t.Fatalf("over the limit %d (second[19] %q second[20] %q)", over, second[19].Reason, second[20].Reason)
	}
}

// 두 연결에서 같은 표로 한꺼번에 보내도 받은 항목은 50개를 넘지 않는다.
func TestLearnReport_동시에_보내도_50개를_넘지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	var stores []*Store
	for range 2 {
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		stores = append(stores, st)
	}
	tk, _ := materialRun(t, stores[0], LearnOptions{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	taken, over := 0, 0
	start := make(chan struct{})
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			var items []LearnItem
			for i := range 10 {
				items = append(items, LearnItem{Kind: LearnStale, MemoryID: fmt.Sprintf("m-none-%d-%d", g, i)})
			}
			res, err := stores[g%2].LearnReport(tk.Ticket, items, LearnOptions{})
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, r := range res.Items {
				if r.Reason == LearnRejectOverLimit {
					over++
				} else {
					taken++
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	var items int
	stores[0].DB().QueryRow(`SELECT items FROM learn_runs WHERE id=?`, tk.RunID).Scan(&items)
	if taken != LearnMaxItems || over != 30 || items != LearnMaxItems {
		t.Fatalf("taken %d over %d items column %d", taken, over, items)
	}
}

// aiMemories saves n memories an AI learned, with titles that share no word so none is a duplicate of another.
func aiMemories(t *testing.T, s *Store, tag string, n int) []string {
	t.Helper()
	var ids []string
	for i := range n {
		m, _ := mustSave(t, s, aiLearns(KindLesson, fmt.Sprintf("%s가%d 나%d 다%d", tag, i, i*7+1, i*13+2), ""))
		ids = append(ids, m.ID)
	}
	return ids
}

// supersededCount is how many memories are superseded.
func supersededCount(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM memories WHERE superseded_by<>''`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// mergesOf makes one merge item per group of 1+learnMaxAbsorb ids: the first is kept, the rest are absorbed.
func mergesOf(ids []string) []LearnItem {
	var out []LearnItem
	for i := 0; i+learnMaxAbsorb < len(ids); i += learnMaxAbsorb + 1 {
		out = append(out, LearnItem{Kind: LearnMerge, MemoryID: ids[i], Absorb: ids[i+1 : i+1+learnMaxAbsorb]})
	}
	return out
}

// 지적 M1(검토자 재현): 자동 저장한 AI 기억 110개로 합침 항목 10개(항목마다 10개 흡수)를 보내면, 항목 상한(50)만으로는
// 10개 모두 적용되어 기억 100개가 바뀐다. 표 하나가 바꾸는 기억은 여러 호출을 합쳐 50개까지이고, 넘기는 항목은 통째로 거절한다.
// 이미 적용한 항목은 그대로이고, 기억을 바꾸지 않는 연결은 상한에 들지 않는다.
func TestLearnReport_표_하나가_바꾸는_기억은_여러_호출을_합쳐_50개를_넘지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	ids := aiMemories(t, s, "합침", 110)
	tk, _ := materialRun(t, s, LearnOptions{})
	merges := mergesOf(ids)
	if len(merges) != 10 {
		t.Fatalf("시험 전제: 합침 항목 %d", len(merges))
	}
	rs := report(t, s, tk, LearnOptions{}, merges...)
	for i, r := range rs {
		if i < 5 {
			wantResult(t, r, true, "")
			continue
		}
		wantResult(t, r, false, LearnRejectChangeLimit)
		if len(r.LedgerIDs) != 0 {
			t.Fatalf("거절된 항목 %d에 원장 줄: %v", i, r.LedgerIDs)
		}
	}
	if n := supersededCount(t, s); n != LearnMaxChangedMemories {
		t.Fatalf("대체된 기억 %d, 상한 %d", n, LearnMaxChangedMemories)
	}
	// 다음 호출도 누적으로 센다: 낡음·주제는 거절되고, 기억을 바꾸지 않는 연결은 받는다.
	more := report(t, s, tk, LearnOptions{},
		LearnItem{Kind: LearnStale, MemoryID: ids[0]},
		LearnItem{Kind: LearnTopic, MemoryID: ids[11], Topic: "merge-test"},
		LearnItem{Kind: LearnLink, MemoryID: ids[0], OtherID: ids[11]},
	)
	wantResult(t, more[0], false, LearnRejectChangeLimit)
	wantResult(t, more[1], false, LearnRejectChangeLimit)
	wantResult(t, more[2], true, "")
	if m := stateOf(t, s, ids[0]); m.State == StateStale {
		t.Fatal("상한을 넘긴 낡음이 적용됐다")
	}
	res, err := s.LearnDone(tk.Ticket)
	if err != nil || res.Counts[LearnMerge] != 5 || res.Counts[LearnCountRejected] != 7 || res.Counts[LearnCountChanged] != LearnMaxChangedMemories {
		t.Fatalf("counts %v %v", res.Counts, err)
	}
}

// 상한은 실제로 바뀐 기억만 센다: 적용 전에 거절된 항목은 자리를 쓰지 않고, 합침이 흡수 도중 멈추면 흡수하지 못한 몫을 돌려준다.
func TestLearnReport_거절되거나_도중에_멈춘_합침은_바꾸지_못한_몫을_상한에서_돌려준다(t *testing.T) {
	s, _ := newTestStore(t)
	user, _ := mustSave(t, s, userSays(KindRule, "배포 창은 금요일 오후다", ""))
	if p, _ := s.Protected(user.ID); !p {
		t.Fatal("시험 전제: 사용자 말 기억이 아니다")
	}
	ids := aiMemories(t, s, "몫", 4)
	tk, _ := materialRun(t, s, LearnOptions{})
	rs := report(t, s, tk, LearnOptions{},
		LearnItem{Kind: LearnMerge, MemoryID: ids[0], Absorb: []string{user.ID, ids[1]}}, // 사용자 말: 적용 전에 거절
		LearnItem{Kind: LearnMerge, MemoryID: ids[0], Absorb: []string{ids[1]}},
	)
	wantResult(t, rs[0], false, LearnRejectProtected)
	wantResult(t, rs[1], true, "")
	if _, err := s.RevertChange(rs[1].LedgerIDs[0], Who{}, "틀린 합침"); err != nil {
		t.Fatal(err)
	}
	// 되돌린 대체는 자동 변경이 다시 하지 않는다: ids[2]를 흡수한 뒤 ids[1]에서 멈춘다.
	rs = report(t, s, tk, LearnOptions{}, LearnItem{Kind: LearnMerge, MemoryID: ids[0], Absorb: []string{ids[2], ids[1]}})
	if !rs[0].Applied || rs[0].Reason != LearnRejectSkipped || len(rs[0].LedgerIDs) != 1 {
		t.Fatalf("도중에 멈춘 합침: %+v", rs[0])
	}
	var changed int
	if err := s.DB().QueryRow(`SELECT COALESCE(json_extract(counts,'$.'||?),0) FROM learn_runs WHERE id=?`, LearnCountChanged, tk.RunID).Scan(&changed); err != nil {
		t.Fatal(err)
	}
	if changed != 2 { // 처음 합침 1(되돌림은 사람의 일이라 돌려주지 않는다) + 도중에 멈춘 합침 1
		t.Fatalf("센 기억 변경 %d, 2여야 한다", changed)
	}
}

// 두 연결에서 같은 표로 합침을 한꺼번에 보내도 바뀐 기억은 50개를 넘지 않는다.
func TestLearnReport_동시에_보내도_바꾸는_기억은_50개를_넘지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	var stores []*Store
	for range 2 {
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		stores = append(stores, st)
	}
	merges := mergesOf(aiMemories(t, stores[0], "동시", 8*(learnMaxAbsorb+1)))
	tk, _ := materialRun(t, stores[0], LearnOptions{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	applied, over := 0, 0
	var other []string
	start := make(chan struct{})
	for g, it := range merges {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := stores[g%2].LearnReport(tk.Ticket, []LearnItem{it}, LearnOptions{})
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			switch r := res.Items[0]; {
			case r.Applied && r.Reason == "":
				applied++
			case r.Reason == LearnRejectChangeLimit:
				over++
			default:
				other = append(other, r.Reason)
			}
		}()
	}
	close(start)
	wg.Wait()
	if n := supersededCount(t, stores[0]); n > LearnMaxChangedMemories || n != applied*learnMaxAbsorb {
		t.Fatalf("대체된 기억 %d, 적용 %d, 상한 %d", n, applied, LearnMaxChangedMemories)
	}
	if applied != 5 || over != 3 || len(other) != 0 {
		t.Fatalf("적용 %d 거절 %d 그 밖 %v", applied, over, other)
	}
}

// 합침·낡음·주제·연결은 자동 변경으로 원장에 남고, 사람이 audit revert(RevertChange)로 되돌린다.
func TestLearnReport_기억_변경은_자동_변경으로_원장에_남고_되돌려진다(t *testing.T) {
	s, _ := newTestStore(t)
	keep, _ := mustSave(t, s, aiLearns(KindLesson, "배포 전에는 드라이런을 먼저 돌린다", ""))
	absorb, _ := mustSave(t, s, aiLearns(KindLesson, "배포 전에 드라이런을 먼저 돌려야 한다", ""))
	old, _ := mustSave(t, s, aiLearns(KindFact, "빌드 서버는 옛 주소다", ""))
	bare, _ := mustSave(t, s, aiLearns(KindLesson, "시험은 임시 폴더에서 돈다", ""))
	end, _ := mustSave(t, s, aiLearns(KindLesson, "시험 DB는 지우지 않는다", ""))
	tk, _ := materialRun(t, s, LearnOptions{})
	rs := report(t, s, tk, LearnOptions{},
		LearnItem{Kind: LearnMerge, MemoryID: keep.ID, Absorb: []string{absorb.ID}, Note: "같은 교훈"},
		LearnItem{Kind: LearnStale, MemoryID: old.ID, Note: "주소가 바뀌었다"},
		LearnItem{Kind: LearnTopic, MemoryID: bare.ID, Topic: "test-env"},
		LearnItem{Kind: LearnLink, MemoryID: bare.ID, OtherID: end.ID, Note: "시험 환경"},
		LearnItem{Kind: LearnTopic, MemoryID: bare.ID, Topic: "other"}, // 이미 주제가 생겼다
	)
	for _, r := range rs[:4] {
		wantResult(t, r, true, "")
		if len(r.LedgerIDs) != 1 {
			t.Fatalf("item %d ledger %v", r.Index, r.LedgerIDs)
		}
	}
	wantResult(t, rs[4], false, LearnRejectHasTopic)
	if m := stateOf(t, s, absorb.ID); m.SupersededBy != keep.ID {
		t.Fatalf("absorbed %+v", m)
	}
	if m := stateOf(t, s, old.ID); m.State != StateStale {
		t.Fatalf("stale %+v", m)
	}
	if m := stateOf(t, s, bare.ID); m.Topic != "test-env" || len(m.Links) != 1 {
		t.Fatalf("topic/link %+v", m)
	}
	for _, r := range rs[:4] {
		e, err := s.LedgerEntry(r.LedgerIDs[0])
		if err != nil || !s.isAuto(e) {
			t.Fatalf("ledger %s auto=%v %v", r.LedgerIDs[0], s.isAuto(e), err)
		}
	}
	for i := 3; i >= 0; i-- { // 나중 변경부터 되돌린다
		if _, err := s.RevertChange(rs[i].LedgerIDs[0], Who{}, "틀린 정리"); err != nil {
			t.Fatalf("revert item %d: %v", i, err)
		}
	}
	if m := stateOf(t, s, absorb.ID); m.State != StateCandidate || m.SupersededBy != "" {
		t.Fatalf("absorbed after revert %+v", m)
	}
	if m := stateOf(t, s, old.ID); m.State != StateCandidate {
		t.Fatalf("stale after revert %+v", m)
	}
	if m := stateOf(t, s, bare.ID); m.Topic != "" || len(m.Links) != 0 {
		t.Fatalf("topic/link after revert %+v", m)
	}
	res, _ := s.LearnDone(tk.Ticket)
	if res.Counts[LearnMerge] != 1 || res.Counts[LearnStale] != 1 || res.Counts[LearnTopic] != 1 || res.Counts[LearnLink] != 1 || res.Counts[LearnCountRejected] != 1 {
		t.Fatalf("counts %v", res.Counts)
	}
}

// 회귀: 효과 원장이 해롭다고 판정한 정리 변경은 하루 정리(RevertHarmfulAuto)가 다른 자동 변경처럼 되돌리고 그 되돌림도 원장에 남긴다.
func TestLearnReport_해롭다고_판정된_정리_변경은_하루_정리가_되돌리고_원장에_남긴다(t *testing.T) {
	s, _ := newTestStore(t)
	m, _ := mustSave(t, s, aiLearns(KindFact, "빌드 서버는 옛 주소다", ""))
	tk, _ := materialRun(t, s, LearnOptions{})
	rs := report(t, s, tk, LearnOptions{}, LearnItem{Kind: LearnStale, MemoryID: m.ID})
	wantResult(t, rs[0], true, "")
	if _, err := s.DB().Exec(`UPDATE ledger SET verdict=? WHERE id=?`, VerdictHarmful, rs[0].LedgerIDs[0]); err != nil {
		t.Fatal(err)
	}
	reverts, err := s.RevertHarmfulAuto()
	if err != nil || len(reverts) != 1 || reverts[0].Error != "" || reverts[0].RevertID == "" {
		t.Fatalf("reverts %+v %v", reverts, err)
	}
	if got := stateOf(t, s, m.ID); got.State != StateCandidate {
		t.Fatalf("state after the tidy %s", got.State)
	}
	e, err := s.LedgerEntry(reverts[0].RevertID)
	if err != nil || e.RevertOf != rs[0].LedgerIDs[0] || !s.isAuto(e) {
		t.Fatalf("revert line %+v %v", e, err)
	}
}

func TestLearnReport_알_수_없는_종류와_빈_칸은_거절한다(t *testing.T) {
	s, _ := newTestStore(t)
	a, _ := mustSave(t, s, aiLearns(KindLesson, "롤백은 이전 태그로 한다", ""))
	tk, _ := materialRun(t, s, LearnOptions{})
	rs := report(t, s, tk, LearnOptions{},
		LearnItem{Kind: "conflict", MemoryID: a.ID},
		LearnItem{Kind: LearnCorrection, Quote: "x"},
		LearnItem{Kind: LearnMerge, MemoryID: a.ID},
		LearnItem{Kind: LearnMerge, MemoryID: a.ID, Absorb: []string{a.ID}},
		LearnItem{Kind: LearnLink, MemoryID: a.ID, OtherID: a.ID},
		LearnItem{Kind: LearnTopic, MemoryID: a.ID},
		LearnItem{Kind: LearnStale, MemoryID: "m-none"},
	)
	for i, want := range []string{LearnRejectInvalid, LearnRejectInvalid, LearnRejectInvalid, LearnRejectInvalid, LearnRejectInvalid, LearnRejectInvalid, LearnRejectNotLive} {
		wantResult(t, rs[i], false, want)
	}
}
