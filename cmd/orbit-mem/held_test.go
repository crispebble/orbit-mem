package main

// orbit-mem why는 확인 전이라 넣지 않은 까닭을 주기와 재검토일로 말한다.

import (
	"strings"
	"testing"
)

func TestWhy_확인_전이라_넣지_않은_까닭을_말한다(t *testing.T) {
	got := whyText("held_for_review", []string{"8", "2026-11-04"})
	for _, want := range []string{"8", "90", "2026-11-04"} {
		if !strings.Contains(got, want) || strings.HasPrefix(got, "held_for_review") || strings.Contains(got, "%!") {
			t.Fatalf("why: %q", got)
		}
	}
}
