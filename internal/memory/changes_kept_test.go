package memory

import "testing"

// 정리가 갈라짐을 「그대로 둠」으로 닫으면 원장 줄은 남지만 기억에는 쓴 것이 없다.
func TestChanges_정리가_아무것도_쓰지_않은_기억은_바뀐_것이_아니다(t *testing.T) {
	was := Memory{ID: "m-1", Title: "제목", Body: "글", Version: 3, State: StateCurrent, Pinned: true}
	line := func(after int, links []string) LedgerEntry {
		return LedgerEntry{ID: "l-1", Channel: ChannelLearnReport, ProposalKind: ChangeLearnReport,
			Before: LedgerBefore{Memories: []Memory{was}, After: map[string]int{was.ID: after}, Links: links}}
	}
	now := map[string]Memory{was.ID: was}
	if got := PickChanges([]LedgerEntry{line(3, nil)}, now, PickOptions{}); len(got) != 0 {
		t.Errorf("그대로 둔 것을 말했다: %+v", got)
	}
	if got := PickChanges([]LedgerEntry{line(4, nil)}, now, PickOptions{}); len(got) != 1 || got[0].Label != ChangeLabelEdit {
		t.Errorf("고친 것: %+v", got)
	}
	if got := PickChanges([]LedgerEntry{line(3, []string{"k-1"})}, now, PickOptions{}); len(got) != 1 {
		t.Errorf("연결을 바꾼 줄은 지금처럼 말한다: %+v", got)
	}
	sourced := line(3, nil)
	sourced.Before.SourceIDs = []string{"s-1"}
	if got := PickChanges([]LedgerEntry{sourced}, now, PickOptions{}); len(got) != 1 {
		t.Errorf("출처를 붙인 줄은 지금처럼 말한다: %+v", got)
	}
}
