package memory

// 별칭의 비중(aliasWeight): 별칭의 낱말은 주제·태그보다 낮게 세고 몇 번 나와도 한 번이다. DB 없이 ranker만 쓴다.

import (
	"math"
	"testing"
)

// aliasScores are the scores of ms against q, each memory scored by the ranker as a find would.
func aliasScores(q string, ms ...Memory) map[string]float64 {
	r := newRanker(scoreTokens(q))
	for _, m := range ms {
		r.add(m.ID, tokensOf(m.Title, m.Topic, toolsJSON(m.Tags), aliasesJSON(m.Aliases), m.Body))
	}
	r.total = len(ms)
	return r.scores()
}

func TestAliasWeight_별칭에만_있는_낱말은_제목_주제_태그보다_낮고_0보다_크다(t *testing.T) {
	got := aliasScores("롤백",
		Memory{ID: "title", Title: "롤백"},
		Memory{ID: "topic", Title: "운영 메모", Topic: "롤백"},
		Memory{ID: "tag", Title: "운영 메모", Tags: []string{"롤백"}},
		Memory{ID: "alias", Title: "운영 메모", Aliases: []string{"롤백"}})
	for _, id := range []string{"title", "topic", "tag"} {
		if !(got["alias"] > 0 && got["alias"] < got[id]) {
			t.Errorf("별칭 일치 %.6f, %s 일치 %.6f", got["alias"], id, got[id])
		}
	}
}

func TestAliasWeight_여러_별칭에_같은_낱말이_있어도_한_번만_센다(t *testing.T) {
	got := aliasScores("롤백",
		Memory{ID: "one", Title: "운영 메모", Aliases: []string{"롤백"}},
		Memory{ID: "many", Title: "운영 메모", Aliases: []string{"롤백", "롤백 절차", "긴급 롤백", "롤백 방법"}})
	if got["one"] <= 0 || got["one"] != got["many"] {
		t.Fatalf("별칭 하나 %.6f, 넷 %.6f", got["one"], got["many"])
	}
}

// 접두 일치도 별칭 칸에서는 태그보다 낮고, 여러 별칭에 걸려도 한 번이다.
func TestAliasWeight_별칭의_접두_일치는_태그의_접두_일치보다_낮다(t *testing.T) {
	got := aliasScores("deploy",
		Memory{ID: "tag", Title: "운영 메모", Tags: []string{"deployment"}},
		Memory{ID: "alias", Title: "운영 메모", Aliases: []string{"deployment"}},
		Memory{ID: "many", Title: "운영 메모", Aliases: []string{"deployment", "deploys", "deployed"}})
	if !(got["alias"] > 0 && got["alias"] < got["tag"]) {
		t.Fatalf("별칭 접두 %.6f, 태그 접두 %.6f", got["alias"], got["tag"])
	}
	if got["many"] != got["alias"] {
		t.Fatalf("접두로 맞는 별칭 하나 %.6f, 셋 %.6f", got["alias"], got["many"])
	}
}

// 값은 별칭을 주제·태그와 같은 무게로 세던 때에 얻은 것이다. 별칭 없는 기억의 점수는 별칭 있는 기억이 섞여 있어도
// 그대로여야 한다. 오차는 아키텍처마다 다를 수 있는 부동소수점 곱셈·덧셈 합치기(FMA)만 덮는다.
func TestAliasWeight_별칭_없는_기억의_점수는_그대로다(t *testing.T) {
	got := aliasScores("배포 rollback deploy",
		Memory{ID: "title", Title: "배포 rollback"},
		Memory{ID: "topic", Title: "운영 메모", Topic: "rollback"},
		Memory{ID: "tag", Title: "운영 메모", Tags: []string{"배포", "deployment"}},
		Memory{ID: "body", Title: "운영 메모", Body: "배포 전에 rollback 절차를 본다 deploy deploy"},
		Memory{ID: "alias", Title: "운영 메모", Aliases: []string{"rollback", "deploy"}})
	want := map[string]float64{"title": 0.690518101671226, "topic": 0.3235124205661468, "tag": 0.5364797583411428,
		"body": 0.9718291611182216}
	for id, w := range want {
		if math.Abs(got[id]-w) > 1e-12 {
			t.Errorf("%s = %v, want %v", id, got[id], w)
		}
	}
}

func TestAliasWeight_별칭_여섯_개인_기억은_제목이_맞는_기억보다_뒤다(t *testing.T) {
	got := aliasScores("롤백",
		Memory{ID: "title", Title: "롤백 메모"},
		Memory{ID: "alias", Title: "운영 메모",
			Aliases: []string{"롤백", "롤백 절차", "긴급 롤백", "롤백 방법", "롤백 순서", "롤백 점검"}})
	if !(got["alias"] > 0 && ScoreBin(got["alias"]) < ScoreBin(got["title"])) {
		t.Fatalf("별칭 여섯 %.6f, 제목 %.6f", got["alias"], got["title"])
	}
}

// 낱말 하나를 별칭에서만 정확히 찾으면 점수는 그 낱말의 q = sat(aliasWeight) = 0.5 ÷ 1.7 × 4.2 ÷ 3이다.
func TestAliasWeight_별칭에만_정확히_맞은_점수는_식의_값이다(t *testing.T) {
	got := aliasScores("롤백", Memory{ID: "alias", Title: "운영 메모", Aliases: []string{"롤백"}})["alias"]
	if want := 0.5 / 1.7 * 4.2 / 3; math.Abs(got-want) > 1e-12 {
		t.Fatalf("점수 %v, want %v", got, want)
	}
}

// 맞은 몫(m)은 비중과 무관하다: 별칭의 같은 토큰은 1, 접두로만 맞으면 prefixMatch다.
func TestAliasWeight_맞은_몫은_별칭_정확_일치가_1이고_접두_일치가_절반이다(t *testing.T) {
	got := MatchToolInput([]Memory{
		{ID: "exact", Title: "운영 메모", Aliases: []string{"deploy"}},
		{ID: "prefix", Title: "점검 메모", Aliases: []string{"deployment"}},
	}, "deploy").Shares()
	if math.Abs(got["exact"]-1) > 1e-12 || math.Abs(got["prefix"]-0.5) > 1e-12 {
		t.Fatalf("맞은 몫 %v, want exact 1, prefix 0.5", got)
	}
}
