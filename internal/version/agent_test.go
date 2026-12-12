package version

import "testing"

func TestAtLeast_점_구분_숫자로_비교하고_형식이_틀리면_거짓이다(t *testing.T) {
	for _, c := range []struct {
		have, min string
		want      bool
	}{
		{"0.21.0", "0.21.0", true},
		{"0.21.1", "0.21.0", true},
		{"0.22.0", "0.21.0", true},
		{"1.0.0", "0.21.0", true},
		{"0.9.0", "0.21.0", false}, // 글자 순서가 아니라 숫자 순서다
		{"0.20.9", "0.21.0", false},
		{"0.21", "0.21.0", true}, // 모자란 칸은 0이다
		{"0.21.0.1", "0.21.0", true},
		{"", "0.21.0", false},
		{"abc", "0.21.0", false},
		{"0.21.x", "0.21.0", false},
		{"0..1", "0.21.0", false},
		{"-1.0.0", "0.21.0", false},
		{"v0.21.0", "0.21.0", false},
		{" 0.21.0", "0.21.0", false},
		{"0.21.0-rc1", "0.21.0", false},
		{"0.+21.0", "0.21.0", false}, // 부호가 있는 칸은 형식 오류다
		{"+1.0.0", "0.21.0", false},
		{"0.21.0", "0.+21.0", false},
	} {
		if got := AtLeast(c.have, c.min); got != c.want {
			t.Errorf("AtLeast(%q, %q) = %v, 기대 %v", c.have, c.min, got, c.want)
		}
	}
}

func TestPluginCarriesLearnAgent_정리_에이전트를_싣는_버전부터_참이다(t *testing.T) {
	if LearnAgentMinPluginVersion != "0.21.0" {
		t.Fatalf("기준 버전 %q", LearnAgentMinPluginVersion)
	}
	if !PluginCarriesLearnAgent("0.21.0") || PluginCarriesLearnAgent("0.20.0") || PluginCarriesLearnAgent("") {
		t.Fatal("버전 경계")
	}
}
