package memory

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRecordMetric_꺼져_있으면_아무것도_쓰지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	s.RecordMetric(Event{Kind: EventMetricBridge}, map[string]any{"new": 1})
	if s.MetricsEnabled() || eventCount(t, s, EventMetricBridge) != 0 {
		t.Fatal("기본은 꺼짐")
	}
	s.Metrics = func() bool { return true }
	s.RecordMetric(Event{Kind: EventMetricBridge}, map[string]any{"new": 1})
	if !s.MetricsEnabled() || eventCount(t, s, EventMetricBridge) != 1 {
		t.Fatal("켜면 남긴다")
	}
}

// 180일 정리는 지표 사건만 지운다. 기능에 쓰는 사건(주입·도구·교정)은 오래돼도 남는다.
func TestTidy_180일_지난_지표_사건만_지운다(t *testing.T) {
	s, _ := newTestStore(t)
	s.Metrics = func() bool { return true }
	now := s.Now()
	at := func(age int) { s.Now = func() time.Time { return now.AddDate(0, 0, -age) } }
	at(181)
	s.RecordMetric(Event{Kind: EventMetricBridge}, nil)
	for _, k := range []string{EventInjectPrompt, EventToolPrefix + "memory_get", EventCorrection} {
		if err := s.RecordEvent(Event{Kind: k}, nil); err != nil {
			t.Fatal(err)
		}
	}
	at(179)
	s.RecordMetric(Event{Kind: EventMetricReset}, nil)
	at(0)
	if r := s.Tidy(TidyOptions{}); len(r.Errors) > 0 {
		t.Fatal(r.Errors)
	}
	if eventCount(t, s, EventMetricBridge) != 0 || eventCount(t, s, EventMetricReset) != 1 ||
		eventCount(t, s, EventInjectPrompt) != 1 || eventCount(t, s, EventToolPrefix+"memory_get") != 1 || eventCount(t, s, EventCorrection) != 1 {
		t.Fatal("181일 지난 지표 사건 하나만 지워야 한다")
	}
}

func TestLearnReport_지표_사건은_종류별_적용과_거절_까닭을_id와_수로만_남긴다(t *testing.T) {
	for _, on := range []bool{false, true} {
		s, _ := newTestStore(t)
		s.Metrics = func() bool { return on }
		tk, ids := materialRun(t, s, LearnOptions{})
		report(t, s, tk, LearnOptions{},
			LearnItem{Kind: LearnAdd, Host: learnHost, Session: ids[0], MemoryKind: KindFact, AppliesTo: "user", Title: "비밀제목표지", Body: "비밀본문표지다"},
			LearnItem{Kind: LearnRemove, MemoryID: "m-없음", Note: "쪽지표지"},
			LearnItem{Kind: "사용자가 적은 표지", Note: "쪽지표지"})
		if !on {
			if n := eventCount(t, s, EventMetricLearnReport); n != 0 {
				t.Fatalf("꺼져 있는데 %d건", n)
			}
			continue
		}
		var data string
		if err := s.DB().QueryRow(`SELECT data FROM events WHERE kind=?`, EventMetricLearnReport).Scan(&data); err != nil {
			t.Fatal(err)
		}
		for _, leak := range []string{"표지", "m-없음"} {
			if strings.Contains(data, leak) {
				t.Errorf("지표 사건에 글이 있다: %s", data)
			}
		}
		var d struct {
			Run, ChangeID string
			Items         []struct {
				Kind     string
				Applied  int
				Rejected map[string]int
			}
		}
		if err := json.Unmarshal([]byte(data), &d); err != nil {
			t.Fatal(err)
		}
		got := map[string]int{}
		for _, it := range d.Items {
			got[it.Kind+" applied"] += it.Applied
			for reason, n := range it.Rejected {
				got[it.Kind+" "+reason] += n
			}
		}
		if d.Run == "" || d.ChangeID == "" || got["add applied"] != 1 || got["remove not_live"] != 1 || got["unknown invalid"] != 1 {
			t.Fatalf("data %s", data)
		}
		if _, err := s.LedgerEntry(d.ChangeID); err != nil {
			t.Fatal(err)
		}
	}
}
