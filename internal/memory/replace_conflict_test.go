package memory

// 자동 모드가 꺼진 기본 상태에서는 서버가 다시 확인한 검증 사실도 사용자 말 사실을 대체하지 않는다: 어긋남으로 남기고
// 사용자가 옛 말을 유지할지 새 사실로 바꿀지 고른다. 자동 모드를 켜면 같은 범위·주제의 사용자 말 사실을 자동 대체한다.

import (
	"slices"
	"testing"
)

// 자동 모드를 켜면 다시 확인된 검증 사실과 근거만 적힌 검증 사실 모두 같은 범위·주제의 사용자 말 사실을 자동 대체하고 원장에 남는다.
func TestSave_자동_모드_켬이면_다시_확인된_사실도_근거_적힌_사실도_자동_대체하고_원장에_남는다(t *testing.T) {
	for _, c := range []struct {
		name string
		in   func(string, string) SaveInput
	}{{"다시 확인된 사실", checkedFact}, {"근거 적힌 사실", statedFact}} {
		t.Run(c.name, func(t *testing.T) {
			s := supStore(t)
			s.Policy.AutoMode = true
			old, _ := mustSave(t, s, userFact("빌드 명령은 make all", "빌드 명령"))
			cur, rep := mustSave(t, s, c.in("빌드 명령은 go build", "빌드 명령"))
			if got := stateOf(t, s, old.ID); got.State != StateSuperseded || got.SupersededBy != cur.ID || !slices.Contains(rep.Superseded, old.ID) || len(rep.Conflicts) != 0 {
				t.Fatalf("old %+v rep %+v", got, rep)
			}
			if n := len(autoReplaceLines(t, s, old.ID)); n != 1 {
				t.Fatalf("자동 대체 원장 %d줄", n)
			}
			if hasConflictFlag(t, s, cur.ID, old.ID) {
				t.Fatal("자동 대체에 어긋남 표시가 붙었다")
			}
		})
	}
}
