package inject

// 순위 함수(명세 R-1·R-3): 점수 차가 문턱보다 크면 점수가 앞서고, 문턱 안이면 확정이 앞서고, 점수와 확정이 같으면 재검토
// 후보가 뒤에 온다. 기본 설정은 스위치(rankByScore)가 켜져 있고(문턱 0.1), 끄면 확정, 점수, 맞은 비율, ... 순이다.

import (
	"slices"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// ranked is the default settings with the score-first rank on and margin 0.1, spelled out so a test of the
// on rule does not lean on the default.
func ranked() config.Config {
	cfg := config.Default()
	cfg.RankByScore = true
	cfg.RankScoreMargin = 0.1
	return cfg
}

// rankedOff is the default settings with the score-first rank switched off: confirmed first, then score. A test
// of the off rule uses it instead of the default, which is on.
func rankedOff() config.Config {
	cfg := config.Default()
	cfg.RankByScore = false
	cfg.RankScoreMargin = 0.1 // 문턱이 있어도 스위치가 꺼져 있으면 쓰지 않는다
	return cfg
}

// saveRank saves a global memory: confirmed (a user's words) or a candidate (a session). With reviewDue its
// review day is one day after it was saved and the clock is moved past it. The period it keeps is the default one:
// a memory given a shorter period would be left out of the recall once due (held for review), not ranked.
func saveRank(t *testing.T, s *memory.Store, title string, confirmed, reviewDue bool) memory.Memory {
	t.Helper()
	later(s, time.Minute)
	src := memory.Source{Kind: memory.SourceSession, Ref: "x"}
	if confirmed {
		src = memory.Source{Kind: memory.SourceQuote, Excerpt: title}
	}
	in := memory.SaveInput{Kind: memory.KindLesson, Title: title, Body: title, Scope: memory.ScopeGlobal, Topic: title, Source: src, State: candidateUnless(confirmed)}
	if reviewDue {
		in.ReviewAfterDays = 1
	}
	m, err := s.Save(in)
	if err != nil {
		t.Fatal(err)
	}
	if reviewDue {
		if _, err := s.DB().Exec(`UPDATE memories SET review_days=? WHERE id=?`, memory.DefaultReviewDays, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Get(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func rankIDs(t *testing.T, s *memory.Store, cfg config.Config, hits []memory.RecallHit) []string {
	t.Helper()
	vw, _ := s.Viewer()
	var ids []string
	for _, h := range rankHits(s, cfg, vw, place.Place{}, "", hits) {
		ids = append(ids, h.Memory.ID)
	}
	return ids
}

func TestRank_점수_차가_문턱보다_크면_후보가_약한_확정보다_앞이다(t *testing.T) {
	s := store(t)
	weak := saveRank(t, s, "약하게 걸린 확정 기억", true, false)
	strong := saveRank(t, s, "잘 맞는 후보 기억", false, false)
	hits := []memory.RecallHit{{Memory: weak, Score: 0.4, Coverage: 0.5}, {Memory: strong, Score: 0.8, Coverage: 0.5}}
	if got, want := rankIDs(t, s, ranked(), hits), []string{strong.ID, weak.ID}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}

func TestRank_점수와_확정이_같으면_재검토_후보가_뒤다(t *testing.T) {
	s := store(t)
	// 재검토 후보가 더 늦게 고쳐졌다: 마지막 판정(고친 시각)이 재검토 표시를 가리지 않는다는 시험이다.
	fresh := saveRank(t, s, "최근 확정 기억", true, false)
	old := saveRank(t, s, "오래된 확정 기억", true, true)
	later(s, 48*time.Hour)
	vw, _ := s.Viewer()
	if !vw.Of(old).ReviewDue || vw.Of(fresh).ReviewDue {
		t.Fatalf("review due old=%v fresh=%v", vw.Of(old).ReviewDue, vw.Of(fresh).ReviewDue)
	}
	hits := []memory.RecallHit{{Memory: old, Score: 0.6, Coverage: 0.5}, {Memory: fresh, Score: 0.6, Coverage: 0.5}}
	for _, cfg := range []config.Config{ranked(), rankedOff()} { // 스위치와 관계없이 같은 조건의 둘이다
		if got, want := rankIDs(t, s, cfg, slices.Clone(hits)), []string{fresh.ID, old.ID}; !slices.Equal(got, want) {
			t.Fatalf("byScore %v: order %v, want %v", cfg.RankByScore, got, want)
		}
	}
	// 점수가 다르면 재검토 후보라도 점수가 앞선다(점수가 같을 때만 뒤로 간다).
	hits = []memory.RecallHit{{Memory: fresh, Score: 0.5}, {Memory: old, Score: 0.6}}
	if got, want := rankIDs(t, s, ranked(), hits), []string{old.ID, fresh.ID}; !slices.Equal(got, want) {
		t.Fatalf("unequal scores: order %v, want %v", got, want)
	}
}

// 기본 설정(입력 문 켬)에서 두 기억이 모두 문턱을 넘으면 도구 직전 순위도 같은 규칙이다: 입력과 훨씬 잘 맞는 후보 교훈이
// 약하게 맞는 확정 교훈보다 앞선다. 입력 문이 약한 쪽을 거르지 않았다는 것도 함께 본다.
func TestRank_입력_문을_지난_두_기억도_같은_순위_규칙을_쓴다(t *testing.T) {
	s := store(t)
	weak := saveOn(t, s, memory.KindLesson, "빗금 하나로 결과가 갈리는 일이 있다", "경로 끝 대상을 살핀다", []string{"Bash"}, true)
	strong := saveOn(t, s, memory.KindLesson, "rsync 원본 경로 끝에 빗금을 붙인다", "빗금이 없으면 폴더째 복사된다", []string{"Bash"}, false)
	cfg := config.Default()
	if !cfg.ToolInputGate {
		t.Fatal("toolInputGate is off by default")
	}
	input := "rsync -av 원본 경로 빗금 대상"
	got := ToolInjection(s, cfg, folder(here), "claude", "S", "Bash", input).MemoryIDs
	if want := []string{strong.ID, weak.ID}; !slices.Equal(got, want) {
		t.Fatalf("gate on: order %v, want %v", got, want)
	}
}

// 점수가 문턱 안이면 사용자 말 출처가 AI가 추론한 것보다 앞이다. 찾기가 낸 기억(Memory.Trust가 찬 채)으로 잰다.
func TestRank_찾기가_낸_기억도_사용자_말_출처가_AI_추론보다_앞이다(t *testing.T) {
	s := store(t)
	ai := saveRank(t, s, "배포 순서 점검 절차 정리", false, false)
	said := saveRank(t, s, "배포 순서 점검 절차 확인", true, false)
	hits, err := s.RecallHits("배포 순서 점검 절차")
	if err != nil || len(hits) != 2 {
		t.Fatalf("hits %v %v", hits, err)
	}
	for _, h := range hits {
		if want := h.Memory.ID == said.ID; userWordsOf(h.Memory) != want {
			t.Fatalf("%s: userWords %v", h.Memory.ID, userWordsOf(h.Memory))
		}
	}
	got := rankIDs(t, s, rankedOff(), hits)
	if len(got) != 2 || got[0] != said.ID || got[1] != ai.ID {
		t.Fatalf("order %v, want [%s %s]", got, said.ID, ai.ID)
	}
}

// 점수 차가 0.05 칸 안이면 재검토 지남이 뒤다. 재검토 지남 기억의 점수가 더 높다.
func TestRank_같은_점수_칸이면_재검토_지남이_뒤다(t *testing.T) {
	s := store(t)
	fresh := saveRank(t, s, "최근 확정 기억", true, false)
	due := saveRank(t, s, "재검토 지난 확정 기억", true, true)
	later(s, 48*time.Hour)
	hits := []memory.RecallHit{{Memory: due, Score: 0.64, Coverage: 0.5}, {Memory: fresh, Score: 0.61, Coverage: 0.5}}
	if got, want := rankIDs(t, s, ranked(), hits), []string{fresh.ID, due.ID}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}

// 점수 차가 0.05 칸 안이면 이 장소의 기억이 전역 기억보다 앞이다.
func TestRank_같은_점수_칸이면_이_장소가_먼저다(t *testing.T) {
	s := store(t)
	global := save(t, s, memory.KindLesson, "전역 교훈", "전역 교훈", memory.ScopeGlobal, true)
	local := save(t, s, memory.KindLesson, "제품 교훈", "제품 교훈", "product:demo", true)
	hits := []memory.RecallHit{{Memory: global, Score: 0.64, Coverage: 0.5}, {Memory: local, Score: 0.61, Coverage: 0.5}}
	vw, _ := s.Viewer()
	got := rankHits(s, ranked(), vw, place.Place{Products: []string{"demo"}}, "", hits)
	if got[0].Memory.ID != local.ID {
		t.Fatalf("first %s, want the product memory %s", got[0].Memory.ID, local.ID)
	}
}

// 점수 차가 rankScoreMargin 안이면 사용자 말 기억이 AI 추론 기억보다 앞이고, 문턱에 칸 폭(0.05)을 더한 것보다 크면 점수가 큰 쪽이
// 앞이다. 재검토 지남과 장소는 둘이 같다.
func TestRank_점수_차가_문턱_안이면_사용자_말이_앞이고_크게_벌어지면_점수가_앞이다(t *testing.T) {
	s := store(t)
	said := saveRank(t, s, "사용자가 말한 기억", true, false)
	ai := saveRank(t, s, "AI가 추론한 기억", false, false)
	for _, c := range []struct {
		said, ai  float64
		userFirst bool
	}{
		{0.50, 0.60, true}, {0.52, 0.60, true}, {0.30, 0.40, true}, {0.549, 0.601, true},
		{0.45, 0.61, false}, {0.30, 0.46, false},
	} {
		hits := []memory.RecallHit{{Memory: ai, Score: c.ai, Coverage: 0.5}, {Memory: said, Score: c.said, Coverage: 0.5}}
		want := []string{ai.ID, said.ID}
		if c.userFirst {
			want = []string{said.ID, ai.ID}
		}
		if got := rankIDs(t, s, ranked(), hits); !slices.Equal(got, want) {
			t.Errorf("user %.3f, inferred %.3f: order %v, want %v", c.said, c.ai, got, want)
		}
	}
}
