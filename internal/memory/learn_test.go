package memory

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

const learnHost = "host-a"

// humanSessions records n sessions of host with one person's request each, started at the given times
// (ms) in turn. It gives the session ids.
func humanSessions(t *testing.T, s *Store, host string, prefix string, at ...int64) []string {
	t.Helper()
	var ids []string
	for i, ms := range at {
		id := fmt.Sprintf("%s-%d", prefix, i)
		if err := s.RecordActivity(ActivityEvent{Kind: ActivityPrompt, Host: host, Session: id, Prompt: "요청 " + id, At: ms}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// recentSessions records n human sessions of learnHost started one minute apart, ending one hour before now.
func recentSessions(t *testing.T, s *Store, prefix string, n int) []string {
	t.Helper()
	now := s.nowMs()
	var at []int64
	for i := range n {
		at = append(at, now-time.Hour.Milliseconds()-int64(n-i)*time.Minute.Milliseconds())
	}
	return humanSessions(t, s, learnHost, prefix, at...)
}

// acquired makes the cleanup due (five fresh sessions) and takes the lock.
func acquired(t *testing.T, s *Store) LearnTicket {
	t.Helper()
	recentSessions(t, s, fmt.Sprintf("due%d", time.Now().UnixNano()), LearnMinSessions)
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

// doneRun takes the lock, the material and closes the run.
func doneRun(t *testing.T, s *Store) LearnTicket {
	t.Helper()
	tk := acquired(t, s)
	if _, err := s.LearnMaterial(tk.Ticket, LearnOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LearnDone(tk.Ticket); err != nil {
		t.Fatal(err)
	}
	return tk
}

func TestLearnDue_처음에는_최근_7일_사람_세션이_5개_차야_때다(t *testing.T) {
	s, _ := newTestStore(t)
	now := s.nowMs()
	day := 24 * time.Hour.Milliseconds()
	humanSessions(t, s, learnHost, "old", now-8*day) // 7일보다 오래됐다
	humanSessions(t, s, "host-b", "other", now-day)  // 다른 호스트
	if err := s.RecordActivity(ActivityEvent{Kind: ActivityStart, Host: learnHost, Session: "no-prompt", At: now - day}); err != nil {
		t.Fatal(err) // 사람 요청이 없는 세션
	}
	if err := s.RecordActivity(ActivityEvent{Kind: ActivityPrompt, Host: learnHost, Session: "by-tool", Prompt: "x", Launcher: "host", At: now - day}); err != nil {
		t.Fatal(err) // 사람이 띄우지 않은 세션
	}
	recentSessions(t, s, "a", 4)
	d, err := s.LearnDue(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	if d.Due || d.Sessions != 4 || d.LastDoneAt != 0 || d.Since != now-7*day {
		t.Fatalf("four sessions: %+v", d)
	}
	recentSessions(t, s, "b", 1)
	if d, _ = s.LearnDue(learnHost); !d.Due || d.Sessions != 5 {
		t.Fatalf("five sessions: %+v", d)
	}
}

func TestLearnDue_마지막_정리_뒤_24시간이_지나고_그_뒤_세션이_5개여야_때다(t *testing.T) {
	s, c := newTestStore(t)
	first := doneRun(t, s)
	last := s.nowMs()
	c.t = c.t.Add(time.Hour)
	// 다섯 모두 직전 표의 cutoff에 시작했다(그 표가 본 세션). 둘만 cutoff 바로 뒤로 옮긴다: 그 둘만 다음 정리의 몫이다.
	recentSessions(t, s, "after", 5)
	if _, err := s.DB().Exec(`UPDATE activity SET started_at=? WHERE session LIKE 'after-%'`, first.Cutoff); err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{"after-0", "after-1"} {
		if _, err := s.DB().Exec(`UPDATE activity SET started_at=? WHERE session=?`, first.Cutoff+1, sid); err != nil {
			t.Fatal(err)
		}
	}
	c.t = c.t.Add(22 * time.Hour) // 정리 뒤 23시간
	if d, _ := s.LearnDue(learnHost); d.Due || d.LastDoneAt != last {
		t.Fatalf("23h after the last cleanup: %+v", d)
	}
	c.t = c.t.Add(2 * time.Hour)
	d, err := s.LearnDue(learnHost)
	if err != nil || d.Due {
		t.Fatalf("sessions the last cleanup saw were counted: %+v %v", d, err)
	}
	if d.Sessions != 2 || d.Since != first.Cutoff {
		t.Fatalf("sessions after the last cutoff %d (since %d, cutoff %d)", d.Sessions, d.Since, first.Cutoff)
	}
	// LearnSettle 안에 시작한 세션은 아직 세지 않는다.
	humanSessions(t, s, learnHost, "fresh", s.nowMs()-1, s.nowMs()-2, s.nowMs()-3)
	if d, _ = s.LearnDue(learnHost); d.Due || d.Sessions != 2 {
		t.Fatalf("sessions within the settle time counted: %+v", d)
	}
	min := time.Minute.Milliseconds()
	humanSessions(t, s, learnHost, "more", s.nowMs()-20*min, s.nowMs()-19*min, s.nowMs()-18*min)
	if d, _ = s.LearnDue(learnHost); !d.Due || d.Sessions != 5 {
		t.Fatalf("25h and five sessions: %+v", d)
	}
}

func TestLearnAcquire_살아_있는_잠금은_하나뿐이고_때가_아니면_잡히지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	if _, err := s.LearnAcquire(learnHost); !errors.Is(err, ErrLearnNotDue) {
		t.Fatalf("no sessions: %v", err)
	}
	tk := acquired(t, s)
	if tk.Ticket == "" || tk.RunID == "" || tk.ExpiresAt != s.nowMs()+LearnMaterialTTL.Milliseconds() {
		t.Fatalf("ticket %+v", tk)
	}
	if _, err := s.LearnAcquire(learnHost); !errors.Is(err, ErrLearnBusy) {
		t.Fatalf("second lock: %v", err)
	}
	if d, _ := s.LearnDue(learnHost); d.Due || !d.Live {
		t.Fatalf("due while a lock is live: %+v", d)
	}
}

// 두 연결(두 프로세스와 같다)에서 여럿이 한꺼번에 잡아도 살아 있는 잠금은 하나다. 회차마다 새 DB로 여러 번 돈다.
func TestLearnAcquire_동시에_잡아도_하나만_잡힌다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for round := range 3 {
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
		recentSessions(t, stores[0], "r", 5)
		var wg sync.WaitGroup
		var mu sync.Mutex
		wins, busy := 0, 0
		start := make(chan struct{})
		for i := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, err := stores[i%2].LearnAcquire(learnHost)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					wins++
				case errors.Is(err, ErrLearnBusy):
					busy++
				default:
					t.Errorf("round %d: %v", round, err)
				}
			}()
		}
		close(start)
		wg.Wait()
		var live int
		stores[0].DB().QueryRow(`SELECT COUNT(*) FROM learn_runs WHERE state IN ('open','material')`).Scan(&live)
		if wins != 1 || busy != 7 || live != 1 {
			t.Fatalf("round %d: wins %d busy %d live rows %d", round, wins, busy, live)
		}
	}
}

// 표 원문은 DB 파일 어디에도(WAL 포함) 없고 오류 글에도 없다. DB에는 해시만 있다.
func TestLearn_표_원문은_DB와_오류에_남지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	path := filepath.Join(dir, "memory.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	tk := acquired(t, s)
	if len(tk.Ticket) < 40 {
		t.Fatalf("ticket too short: %d", len(tk.Ticket))
	}
	var hash string
	s.DB().QueryRow(`SELECT ticket_hash FROM learn_runs WHERE id=?`, tk.RunID).Scan(&hash)
	if hash == "" || hash == tk.Ticket || strings.Contains(hash, tk.Ticket) {
		t.Fatalf("stored ticket_hash %q", hash)
	}
	wrong := tk.Ticket[:len(tk.Ticket)-1] + "x"
	for _, err := range []error{
		func() error { _, err := s.LearnMaterial(wrong, LearnOptions{}); return err }(),
		func() error { _, err := s.LearnDone(wrong); return err }(),
	} {
		if !errors.Is(err, ErrLearnTicket) || strings.Contains(err.Error(), wrong) || strings.Contains(err.Error(), tk.Ticket) {
			t.Fatalf("error %v", err)
		}
	}
	s.Close()
	files, _ := filepath.Glob(path + "*")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(tk.Ticket)) {
			t.Fatalf("%s holds the ticket", f)
		}
	}
}

func TestLearnTicketValid_소비하지_않고_살아_있는_표인지만_본다(t *testing.T) {
	s, c := newTestStore(t)
	tk := acquired(t, s)
	for range 2 {
		if !s.LearnTicketValid(tk.Ticket) {
			t.Fatal("live ticket not valid")
		}
	}
	var state string
	var materialAt int64
	s.DB().QueryRow(`SELECT state, material_at FROM learn_runs WHERE id=?`, tk.RunID).Scan(&state, &materialAt)
	if state != LearnStateOpen || materialAt != 0 {
		t.Fatalf("the check changed the run: %s %d", state, materialAt)
	}
	if s.LearnTicketValid("") || s.LearnTicketValid(tk.Ticket+"x") {
		t.Fatal("a wrong ticket is valid")
	}
	c.t = c.t.Add(LearnMaterialTTL + time.Second)
	if s.LearnTicketValid(tk.Ticket) {
		t.Fatal("an expired ticket is valid")
	}
}

func TestLearn_재료를_1시간_안에_받지_않으면_만료되고_마지막_정리_시각은_그대로다(t *testing.T) {
	s, c := newTestStore(t)
	doneRun(t, s)
	last := s.nowMs()
	c.t = c.t.Add(25 * time.Hour)
	tk := acquired(t, s)
	c.t = c.t.Add(LearnMaterialTTL + time.Second)
	if _, err := s.LearnMaterial(tk.Ticket, LearnOptions{}); !errors.Is(err, ErrLearnExpired) {
		t.Fatalf("material after an hour: %v", err)
	}
	if _, err := s.LearnReport(tk.Ticket, []LearnItem{{Kind: LearnRemove, MemoryID: "m-x"}}, LearnOptions{}); !errors.Is(err, ErrLearnExpired) {
		t.Fatalf("report on an expired ticket: %v", err)
	}
	if _, err := s.LearnDone(tk.Ticket); !errors.Is(err, ErrLearnExpired) {
		t.Fatalf("done on an expired ticket: %v", err)
	}
	st, err := s.LearnStatus()
	if err != nil || st.LastDoneAt != last || st.Misses != 1 || st.Alert || st.Live != nil {
		t.Fatalf("status %+v %v", st, err)
	}
	// 만료되면 잠금이 풀려 다음 표를 잡을 수 있다.
	if _, err := s.LearnAcquire(learnHost); err != nil {
		t.Fatalf("acquire after expiry: %v", err)
	}
}

func TestLearn_재료를_받고_2시간_안에_끝내지_않으면_만료된다(t *testing.T) {
	s, c := newTestStore(t)
	tk := acquired(t, s)
	c.t = c.t.Add(50 * time.Minute)
	if _, err := s.LearnMaterial(tk.Ticket, LearnOptions{}); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(69 * time.Minute) // 표를 잡은 뒤 1시간 59분: 재료를 받았으니 아직 살아 있다
	if !s.LearnTicketValid(tk.Ticket) {
		t.Fatal("expired before two hours")
	}
	if _, err := s.LearnReport(tk.Ticket, nil, LearnOptions{}); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(2 * time.Minute)
	if _, err := s.LearnDone(tk.Ticket); !errors.Is(err, ErrLearnExpired) {
		t.Fatalf("done after two hours: %v", err)
	}
	// 재료를 받고 만료된 표는 미실행이 아니라 끝내지 않은 정리다: 연속 미실행 수는 0이고, 마지막 정리 시각은 그 표의 만료 시각이다.
	st, _ := s.LearnStatus()
	if st.LastDoneAt != tk.CreatedAt+LearnRunTTL.Milliseconds() || st.Misses != 0 {
		t.Fatalf("an executed run that expired: %+v", st)
	}
}

// 지적 M1: 정리 에이전트가 재료를 받고 memory_learn_done을 부르지 않아도 24시간 간격이 걸린다. 걸리지 않으면 표가 만료될
// 때마다(2시간) 새 표가 나가, 홀린 에이전트가 세션 시작마다 대량 변경을 되풀이할 수 있다. 다음 표는 끝내지 않은 표가 본 세션을
// 다시 읽는다(구간을 건너뛰지 않는다): 그 표가 이미 바꾼 기억은 다시 바뀌지 않는다.
func TestLearn_재료를_받고_끝내지_않은_채_만료된_표도_24시간_간격에_든다(t *testing.T) {
	s, c := newTestStore(t)
	first := doneRun(t, s)
	c.t = c.t.Add(LearnInterval + time.Hour)
	old, _ := mustSave(t, s, aiLearns(KindFact, "빌드 서버는 옛 주소다", ""))
	tk := acquired(t, s)
	if tk.Since != first.Cutoff {
		t.Fatalf("시험 전제: 하한은 직전 완료 표의 cutoff다: %d, %d", tk.Since, first.Cutoff)
	}
	if _, err := s.LearnMaterial(tk.Ticket, LearnOptions{}); err != nil {
		t.Fatal(err)
	}
	wantResult(t, report(t, s, tk, LearnOptions{}, LearnItem{Kind: LearnRemove, MemoryID: old.ID})[0], true, "")
	c.t = c.t.Add(LearnRunTTL + time.Minute) // done 없이 만료
	ended := tk.CreatedAt + LearnRunTTL.Milliseconds()
	recentSessions(t, s, "next", LearnMinSessions)
	ro, err := s.LearnDueReadOnly(learnHost)
	if err != nil || ro.Due || ro.LastDoneAt != ended {
		t.Fatalf("읽기 판정: 끝내지 않은 표 뒤 24시간 안은 때가 아니다: %+v %v", ro, err)
	}
	d, err := s.LearnDue(learnHost)
	if err != nil || d.Due || d.LastDoneAt != ended || d.Since != tk.Since {
		t.Fatalf("끝내지 않은 표 뒤 24시간 안은 때가 아니고, 하한은 옮기지 않는다: %+v %v (since %d)", d, err, tk.Since)
	}
	if _, err := s.LearnAcquire(learnHost); !errors.Is(err, ErrLearnNotDue) {
		t.Fatalf("끝내지 않은 표 뒤 바로 잡혔다: %v", err)
	}
	c.t = time.UnixMilli(ended).Add(LearnInterval - time.Minute)
	if _, err := s.LearnAcquire(learnHost); !errors.Is(err, ErrLearnNotDue) {
		t.Fatalf("24시간 직전에 잡혔다: %v", err)
	}
	c.t = time.UnixMilli(ended).Add(LearnInterval + time.Minute)
	next, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatalf("24시간 뒤: %v", err)
	}
	if next.Since != tk.Since {
		t.Fatalf("다음 표는 끝내지 않은 표의 구간부터 다시 읽는다: since %d, 앞 표 since %d cutoff %d", next.Since, tk.Since, tk.Cutoff)
	}
	m, err := s.LearnMaterial(next.Ticket, LearnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Sessions) != 2*LearnMinSessions {
		t.Fatalf("끝내지 않은 표의 세션도 다시 읽는다: %d", len(m.Sessions))
	}
	// 다시 읽어도 이미 바꾼 기억은 다시 바뀌지 않는다.
	wantResult(t, report(t, s, next, LearnOptions{}, LearnItem{Kind: LearnRemove, MemoryID: old.ID})[0], false, LearnRejectNotLive)
}

// 재료를 받지 않고 만료된 표(미실행)는 지금처럼 간격을 걸지 않는다: 연속 미실행 수로만 센다.
func TestLearn_재료를_받지_않고_만료된_표는_간격을_걸지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	acquired(t, s)
	c.t = c.t.Add(LearnMaterialTTL + time.Minute)
	d, err := s.LearnDueReadOnly(learnHost)
	if err != nil || !d.Due || d.LastDoneAt != 0 {
		t.Fatalf("미실행 뒤 읽기 판정: %+v %v", d, err)
	}
	if _, err := s.LearnAcquire(learnHost); err != nil {
		t.Fatalf("미실행 뒤 바로 잡혀야 한다: %v", err)
	}
	if st, _ := s.LearnStatus(); st.Misses != 1 || st.LastDoneAt != 0 {
		t.Fatalf("status %+v", st)
	}
}

func TestLearn_지시_미실행_만료가_3번_이어지면_알림이_서고_완료하면_내린다(t *testing.T) {
	s, c := newTestStore(t)
	for i := range 3 {
		acquired(t, s)
		c.t = c.t.Add(LearnMaterialTTL + time.Minute)
		st, err := s.LearnStatus()
		if err != nil || st.Misses != i+1 || st.Alert != (i == 2) {
			t.Fatalf("miss %d: %+v %v", i+1, st, err)
		}
	}
	doneRun(t, s)
	if st, _ := s.LearnStatus(); st.Misses != 0 || st.Alert {
		t.Fatalf("after a finished run: %+v", st)
	}
}

func TestLearnDone_두_번_불러도_한_번만_반영되고_활동_기록에_결과_수가_남는다(t *testing.T) {
	s, c := newTestStore(t)
	tk := acquired(t, s)
	if _, err := s.LearnMaterial(tk.Ticket, LearnOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LearnReport(tk.Ticket, []LearnItem{{Kind: LearnRemove, MemoryID: "m-none"}}, LearnOptions{}); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Minute)
	res, err := s.LearnDone(tk.Ticket)
	if err != nil || res.Already || res.Counts[LearnCountRejected] != 1 {
		t.Fatalf("done %+v %v", res, err)
	}
	doneAt := s.nowMs()
	c.t = c.t.Add(time.Minute)
	again, err := s.LearnDone(tk.Ticket)
	if err != nil || !again.Already || again.Counts[LearnCountRejected] != 1 {
		t.Fatalf("second done %+v %v", again, err)
	}
	st, _ := s.LearnStatus()
	if st.LastDoneAt != doneAt || st.Live != nil {
		t.Fatalf("status %+v", st)
	}
	var rows int
	var summary, launcher string
	s.DB().QueryRow(`SELECT COUNT(*), MAX(summary), MAX(launcher) FROM activity WHERE session=?`, "learn-"+tk.RunID).Scan(&rows, &summary, &launcher)
	if rows != 1 || !strings.Contains(summary, "rejected=1") || launcher != LearnLauncher {
		t.Fatalf("activity rows %d summary %q launcher %q", rows, summary, launcher)
	}
	// 정리의 활동 줄은 사람 세션이 아니다: 다음 때를 세는 데 들지 않는다.
	if d, _ := s.LearnDue(learnHost); d.Sessions != 0 {
		t.Fatalf("the cleanup's own row counted: %+v", d)
	}
}

func TestLearnDone_재료를_받지_않은_표는_끝낼_수_없다(t *testing.T) {
	s, _ := newTestStore(t)
	tk := acquired(t, s)
	if _, err := s.LearnDone(tk.Ticket); !errors.Is(err, ErrLearnNoMaterial) {
		t.Fatalf("done without material: %v", err)
	}
	if st, _ := s.LearnStatus(); st.LastDoneAt != 0 || st.Live == nil {
		t.Fatalf("status %+v", st)
	}
}

func TestLearn_결과_줄은_한_번만_보인다(t *testing.T) {
	s, _ := newTestStore(t)
	tk := doneRun(t, s)
	st, _ := s.LearnStatus()
	if st.Unshown == nil || st.Unshown.ID != tk.RunID {
		t.Fatalf("unshown %+v", st.Unshown)
	}
	if ok, err := s.LearnMarkShown(tk.RunID); !ok || err != nil {
		t.Fatalf("first mark %v %v", ok, err)
	}
	if ok, _ := s.LearnMarkShown(tk.RunID); ok {
		t.Fatal("second mark")
	}
	if st, _ = s.LearnStatus(); st.Unshown != nil {
		t.Fatalf("still unshown %+v", st.Unshown)
	}
}

// 표가 없거나 다른 표로 부르면 재료도 결과도 받지 않는다.
func TestLearn_잘못된_표는_거절된다(t *testing.T) {
	s, _ := newTestStore(t)
	acquired(t, s)
	if _, err := s.LearnMaterial("", LearnOptions{}); !errors.Is(err, ErrLearnTicket) {
		t.Fatalf("empty ticket: %v", err)
	}
	if _, err := s.LearnReport("bogus", nil, LearnOptions{}); !errors.Is(err, ErrLearnTicket) {
		t.Fatalf("bogus ticket: %v", err)
	}
}
