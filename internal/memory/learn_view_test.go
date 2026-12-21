package memory

import (
	"errors"
	"fmt"
	"math/rand"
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

// unfinished takes the material of a fresh run, reports items and lets the run expire without done. Nothing
// writes the expiry: the run is still in the material state, as a session start's read-only view finds it.
func unfinished(t *testing.T, s *Store, c *clock, items ...LearnItem) LearnTicket {
	t.Helper()
	tk := acquired(t, s)
	if _, err := s.LearnMaterial(tk.Ticket, LearnOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(items) > 0 {
		report(t, s, tk, LearnOptions{}, items...)
	}
	c.t = c.t.Add(LearnRunTTL + time.Minute)
	return tk
}

// 지적 M1: done 없이 만료된 표가 바꾼 것도 결과 줄로 한 번 알린다. 결과가 없으면 사용자가 아무 줄도 보지 못했다.
func TestLearnView_재료를_받고_끝내지_않은_정리의_결과도_한_번_보인다(t *testing.T) {
	s, c := newTestStore(t)
	old, _ := mustSave(t, s, aiLearns(KindFact, "빌드 서버는 옛 주소다", ""))
	tk := acquired(t, s)
	if _, err := s.LearnMaterial(tk.Ticket, LearnOptions{}); err != nil {
		t.Fatal(err)
	}
	report(t, s, tk, LearnOptions{}, LearnItem{Kind: LearnRemove, MemoryID: old.ID})
	if v, _ := s.LearnView(); v.Result != nil {
		t.Fatalf("살아 있는 표의 결과는 아직 보이지 않는다: %+v", v.Result)
	}
	c.t = c.t.Add(LearnRunTTL + time.Minute)
	ro, _, err := OpenReadOnly(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	ro.Now = c.now
	v, err := ro.LearnView() // 만료를 아무도 쓰지 않은 채 읽기 전용 연결로 읽는다
	if err != nil || v.Result == nil {
		t.Fatalf("끝내지 않은 정리의 결과가 없다: %+v %v", v, err)
	}
	if r := v.Result; r.RunID != tk.RunID || !r.Unfinished || r.Stale != 1 || r.Total() != 1 || r.DoneAt != tk.CreatedAt+LearnRunTTL.Milliseconds() {
		t.Fatalf("결과: %+v", r)
	}
	if v.LastDoneAt != tk.CreatedAt+LearnRunTTL.Milliseconds() {
		t.Fatalf("마지막 정리 시각: %d", v.LastDoneAt)
	}
	if err := s.LearnShownThrough(tk.RunID); err != nil {
		t.Fatal(err)
	}
	if v, _ = s.LearnView(); v.Result != nil {
		t.Fatalf("보인 뒤에는 없다: %+v", v.Result)
	}
	if _, err := s.LearnStatus(); err != nil { // 만료를 쓴 뒤에도 다시 나오지 않는다
		t.Fatal(err)
	}
	if v, _ = s.LearnView(); v.Result != nil {
		t.Fatalf("만료를 쓴 뒤 다시 나왔다: %+v", v.Result)
	}
}

func TestLearnView_적용된_것_없이_끝내지_않은_정리도_결과_자리에_한_번_보인다(t *testing.T) {
	s, c := newTestStore(t)
	tk := unfinished(t, s, c, LearnItem{Kind: LearnRemove, MemoryID: "m-없음"})
	v, err := s.LearnView()
	if err != nil || v.Result == nil || !v.Result.Unfinished || v.Result.Total() != 0 || v.Result.RunID != tk.RunID {
		t.Fatalf("%+v %v", v.Result, err)
	}
	if v.Misses != 0 || v.Alert {
		t.Fatalf("재료를 받은 표는 미실행이 아니다: %+v", v)
	}
	if err := s.LearnShownThrough(tk.RunID); err != nil {
		t.Fatal(err)
	}
	if v, _ = s.LearnView(); v.Result != nil {
		t.Fatalf("한 번만: %+v", v.Result)
	}
}

// 재료를 받지 않고 만료된 표는 결과 자리에 오지 않는다(미실행 알림의 몫이다). 끝낸 정리와 끝내지 않은 정리는 끝난 때 순서로 하나만 보인다.
func TestLearnView_미실행은_결과가_아니고_가장_나중에_끝난_정리_하나만_보인다(t *testing.T) {
	s, c := newTestStore(t)
	acquired(t, s)
	c.t = c.t.Add(LearnMaterialTTL + time.Minute)
	if v, _ := s.LearnView(); v.Result != nil {
		t.Fatalf("미실행이 결과로 보였다: %+v", v.Result)
	}
	if _, err := s.LearnStatus(); err != nil {
		t.Fatal(err)
	}
	reported(t, s, c, `{"stale":1}`)
	c.t = c.t.Add(LearnInterval + time.Hour)
	late := unfinished(t, s, c)
	v, _ := s.LearnView()
	if v.Result == nil || v.Result.RunID != late.RunID {
		t.Fatalf("가장 나중에 끝난 정리: %+v", v.Result)
	}
	if err := s.LearnShownThrough(late.RunID); err != nil {
		t.Fatal(err)
	}
	if v, _ = s.LearnView(); v.Result != nil {
		t.Fatalf("앞선 정리도 닫혀야 한다: %+v", v.Result)
	}
}

// 지적 L3: 읽기 판정(LearnDueReadOnly)과 쓰는 판정(LearnDue)은 같은 식을 쓴다. 표를 잡고·재료를 받고·끝내고·시간을 보내는 일을
// 무작위로 섞어도 둘의 답(때·마지막 정리·하한·세션 수·살아 있는 표)이 같다. 읽기 판정을 먼저 부른다: LearnDue가 만료를 쓴다.
func TestLearnDueReadOnly_무작위로_섞어도_LearnDue와_같은_답을_낸다(t *testing.T) {
	for seed := range int64(8) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			s, c := newTestStore(t)
			rng := rand.New(rand.NewSource(seed))
			var live *LearnTicket
			for step := range 60 {
				switch rng.Intn(6) {
				case 0:
					recentSessions(t, s, fmt.Sprintf("s%d-%d", seed, step), 1+rng.Intn(3))
				case 1:
					if tk, err := s.LearnAcquire(learnHost); err == nil {
						live = &tk
					}
				case 2:
					if live != nil {
						_, _ = s.LearnMaterial(live.Ticket, LearnOptions{})
					}
				case 3:
					if live != nil && rng.Intn(2) == 0 {
						_, _ = s.LearnDone(live.Ticket)
					}
				default:
					c.t = c.t.Add(time.Duration(rng.Intn(30*60)) * time.Minute)
				}
				ro, err := s.LearnDueReadOnly(learnHost)
				if err != nil {
					t.Fatal(err)
				}
				rw, err := s.LearnDue(learnHost)
				if err != nil {
					t.Fatal(err)
				}
				if ro != rw {
					t.Fatalf("step %d: 읽기 %+v, 쓰기 %+v", step, ro, rw)
				}
			}
		})
	}
}

// 기한 칸이 생기기 전에 살아 있던 줄(expires_at 0, learnSchemaTx가 만료로 옮긴 것)은 재료를 받았어도 기한이 지난 것이 아니다:
// 마지막 정리 시각도, 끝내지 않은 정리의 결과 줄도 만들지 않는다.
func TestLearnView_기한이_없던_옛_줄은_끝내지_않은_정리로_세지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	if _, err := s.DB().Exec(`INSERT INTO learn_runs(id, ticket_hash, state, created_at, material_at, expires_at) VALUES('lr-old','h-old','expired',1,2,0)`); err != nil {
		t.Fatal(err)
	}
	recentSessions(t, s, "a", LearnMinSessions)
	v, err := s.LearnView()
	if err != nil || v.Result != nil || v.LastDoneAt != 0 {
		t.Fatalf("%+v %v", v, err)
	}
	if d, err := s.LearnDueReadOnly(learnHost); err != nil || !d.Due || d.LastDoneAt != 0 {
		t.Fatalf("%+v %v", d, err)
	}
}
