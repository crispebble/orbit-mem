package inject

import (
	"slices"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 대체한 기억은 옛 기억의 별칭만 든 도구 입력에도 붙는다(입력 문이 이어받은 별칭도 본다).
func TestToolInjection_대체한_교훈은_옛_기억의_별칭이_든_입력에_붙는다(t *testing.T) {
	s := store(t)
	old, err := s.Save(memory.SaveInput{Kind: memory.KindLesson, Title: "원본 경로 끝에 빗금을 붙인다", Scope: memory.ScopeGlobal,
		Aliases: []string{"rsync"}, Source: memory.Source{Kind: memory.SourceSession, Ref: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	nw, err := s.Save(memory.SaveInput{Kind: memory.KindLesson, Title: "빗금이 없으면 폴더째 복사된다", Scope: memory.ScopeGlobal,
		Tools: []string{"Bash"}, Supersedes: []string{old.ID}, Source: memory.Source{Kind: memory.SourceSession, Ref: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	got := ToolInjection(s, gated(), folder(here), "claude", "S", "Bash", "rsync -a src/ backup")
	if !slices.Equal(got.MemoryIDs, []string{nw.ID}) {
		t.Fatalf("brought %v, want %s:\n%s", got.MemoryIDs, nw.ID, got.Text)
	}
}

// 진단이 보이는 맞은 낱말은 회상이 잰 것과 같다.
func TestRecallMeasures_이어받은_별칭을_맞은_낱말로_센다(t *testing.T) {
	s := store(t)
	old, err := s.Save(memory.SaveInput{Kind: memory.KindLesson, Title: "원본 경로 끝에 빗금을 붙인다", Scope: memory.ScopeGlobal,
		Aliases: []string{"rsync"}, Source: memory.Source{Kind: memory.SourceSession, Ref: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	nw, err := s.Save(memory.SaveInput{Kind: memory.KindLesson, Title: "빗금이 없으면 폴더째 복사된다", Scope: memory.ScopeGlobal,
		Supersedes: []string{old.ID}, Source: memory.Source{Kind: memory.SourceSession, Ref: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	_, _, hit := recallMeasures(s, thresholds{}, nw, "rsync")
	if hit.Score <= 0 || hit.Coverage != 1 || !slices.Equal(hit.Matched, []string{"rsync"}) {
		t.Fatalf("score %v cover %v matched %v", hit.Score, hit.Coverage, hit.Matched)
	}
}
