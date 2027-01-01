package memory

import "testing"

// 뺀 것도 바꾼 것이라 저쪽에 더 있어도 다르다. 출처만은 저쪽에 더 있어도 된다: 이쪽에서 빼는 일이 없다.
func TestSame_내용이_같고_이쪽의_출처를_다_가질_때만_같다(t *testing.T) {
	said := Source{ID: "s-1", Kind: SourceQuote, Excerpt: "한 말", At: 1}
	base := func() Memory {
		return Memory{ID: "m-1", Kind: KindFact, Scope: ScopeGlobal, State: StateCurrent, Title: "사실", Body: "글", Topic: "주제",
			Tags: []string{"하나"}, Aliases: []string{"다른 말"}, Sources: []Source{said}, Version: 1, UpdatedAt: 100}
	}
	for name, c := range map[string]struct {
		change func(there, here *Memory)
		want   bool
	}{
		"같다": {func(_, _ *Memory) {}, true},
		"시각과 버전과 검토일만 다르다": {func(there, here *Memory) { here.UpdatedAt, here.Version, here.ReviewAt = 900, 7, 5; there.ReviewAt = 9 }, true},
		"저쪽에 출처가 더 있다": {func(there, _ *Memory) {
			there.Sources = append(there.Sources, Source{ID: "s-9", Kind: SourceWork, Ref: "pr"})
		}, true},
		"태그의 차례만 다르다": {func(there, here *Memory) {
			there.Tags, here.Tags = []string{"둘", "하나"}, []string{"하나", "둘"}
		}, true},
		"저쪽에 태그가 더 있다": {func(there, _ *Memory) { there.Tags = []string{"하나", "둘"} }, false},
		"저쪽에만 고정했다":    {func(there, _ *Memory) { there.Pinned = true }, false},
		"출처의 id만 다르다": {func(there, _ *Memory) {
			there.Sources = []Source{{ID: "s-2", Kind: SourceQuote, Excerpt: "한 말", At: 2}}
		}, true},
		"가리키는 것이 없는 출처": {func(_, here *Memory) { here.Sources = append(here.Sources, Source{ID: "s-3", Kind: SourceWork}) }, true},
		"본문":            {func(_, here *Memory) { here.Body = "고친 글" }, false},
		"태그":            {func(_, here *Memory) { here.Tags = []string{"하나", "둘"} }, false},
		"별칭":            {func(_, here *Memory) { here.Aliases = []string{"다른 말", "또 다른 말"} }, false},
		"도구":            {func(_, here *Memory) { here.Tools = []string{"Bash"} }, false},
		"주제":            {func(_, here *Memory) { here.Topic = "다른 주제" }, false},
		"적용 대상":         {func(_, here *Memory) { here.Scope = "product:shop" }, false},
		"고정":            {func(_, here *Memory) { here.Pinned = true }, false},
		"기한":            {func(_, here *Memory) { here.ExpiresAt = 10 }, false},
		"대체":            {func(_, here *Memory) { here.State, here.SupersededBy = StateSuperseded, "m-2" }, false},
		"출처": {func(_, here *Memory) {
			here.Sources = append(here.Sources, Source{ID: "s-4", Kind: SourceWork, Ref: "pr"})
		}, false},
		"출처의 등급": {func(there, here *Memory) {
			there.Sources = append(there.Sources, Source{ID: "s-5", Kind: SourceWork, Ref: "pr", Trust: TrustUntrusted})
			here.Sources = append(here.Sources, Source{ID: "s-5", Kind: SourceWork, Ref: "pr"})
		}, false},
	} {
		there, here := base(), base()
		c.change(&there, &here)
		if got := Same(there, here); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
