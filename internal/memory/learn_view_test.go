package memory

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestLearnDueReadOnly_쓰지_않고_때를_판정하고_만료된_표는_살아_있다고_세지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	recentSessions(t, s, "a", LearnMinSessions)
	if _, err := s.LearnAcquire(learnHost); err != nil {
		t.Fatal(err)
	}
	if d, err := s.LearnDueReadOnly(learnHost); err != nil || d.Due || !d.Live {
		t.Fatalf("살아 있는 표가 있으면 때가 아니다: %+v %v", d, err)
	}
	c.t = c.t.Add(LearnMaterialTTL + time.Minute) // 표가 만료됐지만 아무도 만료 처리(쓰기)를 하지 않았다
	d, err := s.LearnDueReadOnly(learnHost)
	if err != nil || d.Live || !d.Due {
		t.Fatalf("만료된 표는 살아 있지 않다: %+v %v", d, err)
	}
	var state string
	if err := s.DB().QueryRow(`SELECT state FROM learn_runs`).Scan(&state); err != nil || state != LearnStateOpen {
		t.Fatalf("읽기 판정이 상태를 바꿨다: %q %v", state, err)
	}
	var misses int
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM meta WHERE key=?`, metaLearnMisses).Scan(&misses)
	if misses != 0 {
		t.Fatal("읽기 판정이 연속 미실행 수를 썼다")
	}
}

func TestLearnDueReadOnly는_읽기_전용_연결에서도_돈다(t *testing.T) {
	s, c := newTestStore(t)
	recentSessions(t, s, "a", LearnMinSessions)
	if _, err := s.LearnAcquire(learnHost); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(LearnMaterialTTL + time.Minute)
	ro, _, err := OpenReadOnly(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	ro.Now = c.now
	if d, err := ro.LearnDueReadOnly(learnHost); err != nil || !d.Due {
		t.Fatalf("읽기 전용 연결: %+v %v", d, err)
	}
	if _, err := ro.LearnView(); err != nil {
		t.Fatalf("읽기 전용 연결의 상태 조회: %v", err)
	}
	// 대비: 만료 처리(쓰기)를 하는 LearnDue는 만료된 표가 있는 읽기 전용 연결에서 실패한다. 그래서 이 조회가 따로 있다.
	if _, err := ro.LearnDue(learnHost); err == nil {
		t.Fatal("LearnDue가 읽기 전용 연결에서 성공했다: 이 조회를 따로 둘 까닭이 없다")
	}
}

func TestSessionPromptCount_사람_요청_수와_행_유무를_구별한다(t *testing.T) {
	s, _ := newTestStore(t)
	if n, found, err := s.SessionPromptCount("h", "s1"); err != nil || found || n != 0 {
		t.Fatalf("행 없음: %d %v %v", n, found, err)
	}
	if err := s.RecordActivity(ActivityEvent{Kind: ActivityStart, Host: "h", Session: "s1"}); err != nil {
		t.Fatal(err)
	}
	if n, found, _ := s.SessionPromptCount("h", "s1"); !found || n != 0 {
		t.Fatalf("시작만: %d %v", n, found)
	}
	for range 2 {
		if err := s.RecordActivity(ActivityEvent{Kind: ActivityPrompt, Host: "h", Session: "s1", Prompt: "요청"}); err != nil {
			t.Fatal(err)
		}
	}
	if n, found, _ := s.SessionPromptCount("h", "s1"); !found || n != 2 {
		t.Fatalf("요청 둘: %d %v", n, found)
	}
}

// reported finishes a run whose counts are given; the usage verdicts are written while the run is open.
func reported(t *testing.T, s *Store, c *clock, counts string, verdicts ...string) LearnTicket {
	t.Helper()
	tk := acquired(t, s)
	if _, err := s.LearnMaterial(tk.Ticket, LearnOptions{}); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Minute)
	for _, v := range verdicts {
		if err := s.RecordEvent(Event{Kind: EventMemoryUsed}, map[string]any{"memoryId": "m-x", "verdict": v}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().Exec(`UPDATE learn_runs SET counts=? WHERE ticket_hash=?`, counts, learnTicketHash(tk.Ticket)); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Minute)
	if _, err := s.LearnDone(tk.Ticket); err != nil {
		t.Fatal(err)
	}
	return tk
}

func TestLearnView_끝난_마지막_정리의_결과를_센다_따름과_어김은_그_정리_동안의_판정이다(t *testing.T) {
	s, c := newTestStore(t)
	// 정리 밖에서 낸 판정은 세지 않는다.
	if err := s.RecordEvent(Event{Kind: EventMemoryUsed}, map[string]any{"memoryId": "m-y", "verdict": UsageFollowed}); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Minute)
	reported(t, s, c, `{"correction":2,"judgment":3,"merge":1,"stale":4,"topic":5,"rejected":1}`, UsageFollowed, UsageFollowed, UsageViolated)
	v, err := s.LearnView()
	if err != nil || v.Result == nil {
		t.Fatalf("%+v %v", v, err)
	}
	r := v.Result
	if r.Corrections != 2 || r.Followed != 2 || r.Violated != 1 || r.Merged != 1 || r.Stale != 4 || r.Total() != 10 {
		t.Fatalf("결과 수: %+v", r)
	}
}

func TestLearnShownThrough_결과를_한_번만_보이게_하고_그_앞의_것도_닫는다(t *testing.T) {
	s, c := newTestStore(t)
	reported(t, s, c, `{"correction":1}`)
	c.t = c.t.Add(48 * time.Hour)
	reported(t, s, c, `{"stale":1}`)
	v, _ := s.LearnView()
	if v.Result == nil || v.Result.Stale != 1 {
		t.Fatalf("가장 나중 정리가 보인다: %+v", v.Result)
	}
	if err := s.LearnShownThrough(v.Result.RunID); err != nil {
		t.Fatal(err)
	}
	if v, _ = s.LearnView(); v.Result != nil {
		t.Fatalf("보인 뒤에는 없다: %+v", v.Result)
	}
	var shown int
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM learn_runs WHERE state=? AND shown_at>0`, LearnStateDone).Scan(&shown)
	if shown != 2 {
		t.Fatalf("앞선 정리도 닫혀야 한다: 닫힌 %d", shown)
	}
	if err := s.LearnShownThrough("lr-없음"); !errors.Is(err, ErrLearnTicket) {
		t.Fatalf("없는 정리: %v", err)
	}
}

func TestLearnView_연속_미실행_알림은_재료를_받은_정리_사이에_한_번만_난다(t *testing.T) {
	s, c := newTestStore(t)
	misses := func(tag string) {
		for i := range LearnAlertMisses {
			recentSessions(t, s, fmt.Sprintf("%s%d", tag, i), LearnMinSessions)
			if _, err := s.LearnAcquire(learnHost); err != nil {
				t.Fatal(err)
			}
			c.t = c.t.Add(LearnMaterialTTL + time.Minute)
			if _, err := s.LearnStatus(); err != nil { // 만료 처리(쓰기)가 연속 미실행 수를 센다
				t.Fatal(err)
			}
			c.t = c.t.Add(time.Hour)
		}
	}
	misses("m")
	v, err := s.LearnView()
	if err != nil || !v.Alert || v.Misses != LearnAlertMisses {
		t.Fatalf("알림이 서야 한다: %+v %v", v, err)
	}
	if err := s.LearnAlertTold(v.AlertToken); err != nil {
		t.Fatal(err)
	}
	if v, _ = s.LearnView(); v.Alert {
		t.Fatal("한 번 알렸으면 같은 연속에서는 다시 서지 않는다")
	}
	// 재료를 받은 정리가 있으면 연속이 끊긴다. 다시 세 번 어긋나면 새 알림이다.
	c.t = c.t.Add(30 * time.Hour)
	reported(t, s, c, `{}`)
	c.t = c.t.Add(30 * time.Hour)
	misses("n")
	if v, _ = s.LearnView(); !v.Alert {
		t.Fatalf("새 연속의 알림: %+v", v)
	}
}
