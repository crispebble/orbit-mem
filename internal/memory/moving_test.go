package memory

import "testing"

// 저쪽에 더 있는 것은 잃을 것이 아니고, 이쪽에만 있는 것은 하나라도 잃으면 안 된다.
func TestHolds_이쪽에만_있는_것이_있으면_다_갖지_않은_것이다(t *testing.T) {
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
		"저쪽에 더 있다": {func(there, _ *Memory) {
			there.Tags, there.Pinned = []string{"하나", "둘"}, true
			there.Sources = append(there.Sources, Source{ID: "s-9", Kind: SourceWork, Ref: "pr"})
		}, true},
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
		if got := Holds(there, here); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
