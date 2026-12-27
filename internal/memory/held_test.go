package memory

// 확인 전까지 자동으로 넣지 않는 기억의 정의: 저장한 쪽이 정한 재검토 주기가 기본(90일)보다 짧고 재검토일이 지난 것.

import (
	"testing"
	"time"
)

func TestHeldForReview_기본보다_짧게_정한_주기의_재검토일이_지난_것만이다(t *testing.T) {
	due := time.Date(2026, 11, 4, 9, 0, 0, 0, time.Local)
	at := due.UnixMilli()
	for _, c := range []struct {
		name string
		m    Memory
		now  time.Time
		want bool
	}{
		{"89일, 재검토일", Memory{ReviewDays: 89, ReviewAt: at}, due, true},
		{"90일, 재검토일", Memory{ReviewDays: DefaultReviewDays, ReviewAt: at}, due, false},
		{"91일", Memory{ReviewDays: 91, ReviewAt: at}, due, false},
		{"주기를 정하지 않음", Memory{ReviewAt: at}, due, false},
		{"8일, 재검토일 직전", Memory{ReviewDays: 8, ReviewAt: at}, due.Add(-time.Millisecond), false},
		{"8일, 재검토일 전날", Memory{ReviewDays: 8, ReviewAt: at}, due.Add(-24 * time.Hour), false},
		{"8일, 영구 등급", Memory{Retention: RetentionDurable, ReviewDays: 8, ReviewAt: at}, due, true},
		{"휘발은 자기 만료가 끝낸다(주기를 정했어도)", Memory{Retention: RetentionVolatile, ReviewDays: 2, ReviewAt: at, ExpiresAt: at + 5*dayMs}, due, false},
		{"휘발의 날이 지남(만료가 먼저다)", Memory{Retention: RetentionVolatile, ReviewDays: 2, ReviewAt: at, ExpiresAt: at}, due, false},
	} {
		if got := c.m.HeldForReview(c.now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// 뜻 점수의 종류 평균은 회상이 보일 수 있는 기억으로 낸다: 확인 전까지 넣지 않는 기억은 거기에도 들지 않는다.
func TestRecallKinds_확인_전까지_넣지_않는_기억은_빠진다(t *testing.T) {
	now := time.Date(2026, 11, 4, 9, 0, 0, 0, time.Local)
	due := now.UnixMilli()
	v := Viewer{now: now}
	got := v.RecallKinds([]Memory{
		{ID: "short", Kind: KindRule, State: StateCurrent, ReviewDays: 8, ReviewAt: due},
		{ID: "long", Kind: KindFact, State: StateCurrent, ReviewDays: DefaultReviewDays, ReviewAt: due},
	})
	if len(got) != 1 || got["long"] != KindFact {
		t.Fatalf("kinds %v", got)
	}
}
