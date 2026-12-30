package inject

// 훅의 빠른 길: 이미 읽은 기억을 다시 읽지 않고, 읽지 않을 값은 재지 않는다. 낸 것은 다 읽고 다 잰 길과 같다.

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

var memoryIDs = regexp.MustCompile(`m-[0-9a-f]+`)

// recallBothWays is the request recall of prompt for a session holding bundle: fast as the hook does it, else
// reading every scored memory again and measuring every hit.
func recallBothWays(t *testing.T, s *memory.Store, cfg config.Config, prompt string, mean memory.MeaningFunc, bundle []string, fast bool) (Injection, recallPlan) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	pl := at(cfg, here)
	byID, _, by, err := candidatesAt(s, pl, Options{Meaning: mean}, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if fast {
		by.Cover = coverNeeded(cfg, byID, idSet(bundle))
	} else {
		by.Known = nil
	}
	plan := planRecall(s, cfg, by, pl, prompt, byID, recallSession{held: idSet(bundle)}, MaxHookRunes)
	var inj Injection
	inj.Text = plan.put(&inj)
	return inj, plan
}

func unmeasured(p recallPlan) (n int) {
	for _, h := range p.found {
		if len(h.Matched) == 0 {
			n++
		}
	}
	return n
}

func TestHotPath_맞은_낱말을_덜_재도_나가는_줄은_같다(t *testing.T) {
	s := store(t)
	words := []string{"kafka", "consumer", "lag", "alert", "threshold", "deploy", "rollback", "계약", "해지", "위약금", "점검", "배포", "밥", "설치"}
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(n int) string {
		var out []string
		for _, i := range r.Perm(len(words))[:n] {
			out = append(out, words[i])
		}
		return strings.Join(out, " ")
	}
	var all []memory.Memory
	for i := range 90 {
		scope := []string{memory.ScopeGlobal, here, "project:github.com/me/other"}[i%3]
		kind := []string{memory.KindFact, memory.KindRule, memory.KindLesson}[i%7%3]
		all = append(all, save(t, s, kind, fmt.Sprintf("%s n%d", pick(1+i%4), i), pick(2+i%5), scope, i%4 == 0))
	}
	// 낮은 문턱, 후보 문턱이 확실 문턱보다 높은 설정, 기본값.
	low, crossed := lowGate(), config.Default()
	low.RecallMinScore, low.RecallMinCoverage, low.RecallMinCoverageOneWord, low.RecallMinRelative = 0.01, 0.01, 0.01, 0.01
	crossed.RecallMinScore, crossed.RecallCandidateMinScore, crossed.RecallCandidateMinRelative = 0.05, 0.4, 0.01
	half := lowGate()
	half.RecallMinScore, half.RecallMinRelative = 0.45, 1
	skipped, lines := 0, 0
	for name, cfg := range map[string]config.Config{"default": config.Default(), "low": low, "crossed": crossed, "half": half} {
		for q := range 40 {
			prompt := pick(1 + q%8)
			var bundle []string
			if q%3 == 0 {
				bundle = []string{all[r.IntN(len(all))].ID, all[r.IntN(len(all))].ID}
			}
			var mean memory.MeaningFunc
			if q%2 == 0 { // 합친 점수의 기억과 키워드만의 기억이 섞인다
				f := &scored{base: fillBase}
				for _, m := range all {
					if r.IntN(2) == 0 {
						f.give(m, fillBase+r.Float64()*9-1)
					}
				}
				mean = f.score
			}
			want, _ := recallBothWays(t, s, cfg, prompt, mean, bundle, false)
			got, plan := recallBothWays(t, s, cfg, prompt, mean, bundle, true)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s %q:\n%+v\nwant\n%+v", name, prompt, got, want)
			}
			skipped += unmeasured(plan)
			lines += got.SureLines + got.CandidateLines
		}
	}
	if skipped == 0 || lines == 0 {
		t.Fatalf("비교가 비었다: 재지 않은 hit %d, 줄 %d", skipped, lines)
	}
}

// 합친 점수로는 떨어지지만 키워드 점수가 높은 기억은 상대 바닥(floorOf)과 줄 수(wordLines)가 낱말로 잰다.
func TestHotPath_합친_점수로_떨어져도_키워드_점수가_높으면_낱말을_잰다(t *testing.T) {
	s := store(t)
	top := save(t, s, memory.KindFact, "kafka consumer lag alert threshold", "x", memory.ScopeGlobal, false)
	part := save(t, s, memory.KindFact, "kafka consumer lag notes", "x", memory.ScopeGlobal, false)
	f := (&scored{base: fillBase}).give(top, 0) // 벡터 점수가 낮아 합친 점수는 떨어진다
	cfg := config.Default()
	want, _ := recallBothWays(t, s, cfg, candidatePrompt, f.score, nil, false)
	got, plan := recallBothWays(t, s, cfg, candidatePrompt, f.score, nil, true)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	i := slices.IndexFunc(plan.found, func(h memory.RecallHit) bool { return h.Memory.ID == top.ID })
	if i < 0 || !plan.found[i].Combined || plan.found[i].Score >= candidateCombined || len(plan.found[i].Matched) == 0 {
		t.Fatalf("합친 점수가 낮은 1위의 낱말: %+v", plan.found)
	}
	if got.SureLines != 0 || plan.passed[part.ID] {
		t.Fatalf("1위에 견준 바닥이 사라졌다:\n%s", got.Text)
	}
}

// 뜻 점수를 재는 함수는 기억을 읽은 뒤, 찾기 전에 불린다: 그 사이의 다른 세션의 변경을 여기서 만든다.
func TestHotPath_읽은_뒤에_바뀐_기억은_다시_읽을_때와_같이_나간다(t *testing.T) {
	removed := memory.StateRemoved
	for name, change := range map[string]func(*memory.Store, memory.Memory) error{
		"superseded": func(s *memory.Store, m memory.Memory) error {
			next, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "무관한 새 제목", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceSession, Ref: "x"}})
			if err != nil {
				return err
			}
			_, err = s.Supersede(m.ID, next.ID, "newer")
			return err
		},
		"removed": func(s *memory.Store, m memory.Memory) error {
			_, err := s.Update(memory.UpdateInput{ID: m.ID, State: &removed})
			return err
		},
		"edited": func(s *memory.Store, m memory.Memory) error {
			body := "고친 본문"
			_, err := s.Update(memory.UpdateInput{ID: m.ID, Body: &body})
			return err
		},
		"added": func(s *memory.Store, _ memory.Memory) error {
			_, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "kafka consumer lag alert threshold 새 기억", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceSession, Ref: "x"}})
			return err
		},
	} {
		run := func(fast bool) (Injection, string) {
			s, sure, _ := candidateStore(t)
			did := false
			mean := func([]string) *memory.Meaning {
				if !did {
					did = true
					if err := change(s, sure); err != nil {
						t.Fatal(err)
					}
				}
				return nil
			}
			inj, _ := recallBothWays(t, s, config.Default(), candidatePrompt, mean, nil, fast)
			return inj, sure.ID
		}
		want, _ := run(false)
		got, sureGot := run(true)
		// 저장소마다 id가 다르다.
		shown := func(i Injection) string {
			return memoryIDs.ReplaceAllString(fmt.Sprintf("%s|%v|%v|%v", i.Text, i.MemoryIDs, i.marks, i.CandidateIDs), "m-?")
		}
		if a, b := shown(got), shown(want); a != b {
			t.Errorf("%s:\n%s\nwant\n%s", name, a, b)
		}
		gone := name == "superseded" || name == "removed"
		if gone == slices.Contains(got.MemoryIDs, sureGot) {
			t.Errorf("%s: ids %v, sure %s", name, got.MemoryIDs, sureGot)
		}
		if gone && strings.Contains(fmt.Sprint(got.marks), sureGot) {
			t.Errorf("%s: 빠진 기억에 표시가 남았다: %v", name, got.marks)
		}
	}
}

func TestHotPath_도구에_걸린_기억이_없으면_아무것도_내지_않고_걸리면_낸다(t *testing.T) {
	s := store(t)
	for _, in := range []memory.SaveInput{
		{Kind: memory.KindRule, Title: "커밋 전에 검사한다", Scope: here, Tools: []string{"Bash(git commit)"}},
		{Kind: memory.KindFact, Title: "다른 저장소의 도구 기억", Scope: "project:github.com/me/other", Tools: []string{"Write"}},
		{Kind: memory.KindJournal, Title: "일지의 도구 표시", Scope: here, Tools: []string{"Write"}},
	} {
		in.Source = memory.Source{Kind: memory.SourceQuote, Excerpt: in.Title}
		if _, err := s.Save(in); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	for _, call := range [][2]string{{"Read", "x"}, {"Write", "x"}, {"Bash", "git status"}} {
		if got := ToolInjection(s, cfg, folder(here), "claude", "S", call[0], call[1]); got.Text != "" || len(got.MemoryIDs) != 0 || len(got.marks) != 0 {
			t.Errorf("%v: %+v", call, got)
		}
	}
	got := ToolInjection(s, cfg, folder(here), "claude", "S", "Bash", "git commit -m x")
	if !strings.Contains(got.Text, "커밋 전에 검사한다") || len(got.MemoryIDs) != 1 || len(got.marks) != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestHotPath_진단은_모든_문턱_아래_기억의_맞은_낱말도_말한다(t *testing.T) {
	s := store(t)
	m := save(t, s, memory.KindFact, "kafka 메모", strings.Repeat("unrelated wording about nothing ", 20), memory.ScopeGlobal, false)
	cfg := config.Default()
	cfg.RecallMinScore, cfg.RecallCandidateMinScore = 0.99, 0.99
	d := Diagnose(s, cfg, DiagnoseInput{ID: m.ID, Folder: folder(here), Prompt: candidatePrompt})
	i := slices.IndexFunc(d.Stages, func(st Stage) bool { return st.Name == StageSelected })
	if i < 0 || d.Stages[i].Code != "weak_match" || d.Stages[i].Args[0] != "kafka" {
		t.Fatalf("%+v", d.Stages)
	}
}

// 낮춘 확실한 문턱과 후보 문턱 사이의 점수를 받는 기억도 낱말을 잰다.
func TestHotPath_낮춘_확실한_문턱과_후보_문턱_사이의_기억도_낱말을_잰다(t *testing.T) {
	s := store(t)
	save(t, s, memory.KindFact, "memo", strings.Repeat("unrelated wording about nothing ", 20)+"kafka", memory.ScopeGlobal, false)
	save(t, s, memory.KindFact, "consumer lag alert threshold", "x", "project:github.com/me/other", false)
	cfg := config.Default()
	cfg.RecallMinScore, cfg.RecallMinCoverage, cfg.RecallMinCoverageOneWord = 0.01, 0.01, 0.01
	want, _ := recallBothWays(t, s, cfg, candidatePrompt, nil, nil, false)
	got, plan := recallBothWays(t, s, cfg, candidatePrompt, nil, nil, true)
	if !reflect.DeepEqual(got, want) || got.SureLines != 1 {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if slices.ContainsFunc(plan.found, func(h memory.RecallHit) bool {
		return h.Memory.ID == got.MemoryIDs[0] && h.Score >= config.DefaultRecallCandidateMinScore
	}) {
		t.Fatalf("후보 문턱 아래의 점수여야 한다: %+v", plan.found)
	}
}

// 합친 점수로만 확실한 줄에 든 기억들은 앞선 순위 값이 모두 같으면 맞은 비율로 줄을 선다.
func TestHotPath_합친_점수로만_확실한_줄의_순서는_맞은_비율을_따른다(t *testing.T) {
	s := store(t)
	base := s.Now()
	filler := strings.Repeat("unrelated wording about nothing ", 20)
	two := save(t, s, memory.KindFact, "memo one", filler+"consumer lag", memory.ScopeGlobal, false)
	// 더 새것이라 맞은 비율을 재지 않으면 앞선다.
	s.Now = func() time.Time { return base.Add(time.Hour) }
	one := save(t, s, memory.KindFact, "memo two", filler+"kafka", memory.ScopeGlobal, false)
	save(t, s, memory.KindFact, "kafka consumer lag alert threshold", "x", "project:github.com/me/other", false)
	cfg := config.Default()
	cfg.RecallMinScore, cfg.RecallCandidateMinScore = 0.9, 0.9 // 키워드 점수는 가장 낮은 낱말 문턱 아래다
	f := (&scored{base: fillBase}).give(two, fillBase).give(one, fillBase)
	_, plan := recallBothWays(t, s, cfg, candidatePrompt, f.score, nil, false)
	// 두 기억의 합친 점수가 같게 벡터 점수가 키워드 점수의 차이를 메운다(scored의 키워드 곱은 4).
	for _, h := range plan.found {
		if h.Memory.ID == two.ID || h.Memory.ID == one.ID {
			if h.Keyword >= 0.9-scoreSlack {
				t.Fatalf("키워드 점수 %v", h.Keyword)
			}
			f.give(h.Memory, fillBase+8-4*h.Keyword)
		}
	}
	want, _ := recallBothWays(t, s, cfg, candidatePrompt, f.score, nil, false)
	got, _ := recallBothWays(t, s, cfg, candidatePrompt, f.score, nil, true)
	if !reflect.DeepEqual(got, want) || !slices.Equal(got.MemoryIDs, []string{two.ID, one.ID}) || got.SureLines != 2 {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}
