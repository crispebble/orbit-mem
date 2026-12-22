package memory

import (
	"slices"
	"strings"
	"testing"
)

// 한 변경 안에서 대체가 이어져도(A → X → Y) 핵심 자리는 말없이 사라지지 않는다(명세 · orbit-mem 2판 11절).

// chainMerge reports, in one cleanup report, the merge of a into x and then of x into y, and gives the report's line.
func chainMerge(t *testing.T, s *Store, a, x, y string, more ...LearnItem) LedgerEntry {
	t.Helper()
	tk, _ := materialRun(t, s, LearnOptions{})
	items := append([]LearnItem{{Kind: LearnMerge, MemoryID: x, Absorb: []string{a}}, {Kind: LearnMerge, MemoryID: y, Absorb: []string{x}}}, more...)
	rs := report(t, s, tk, LearnOptions{}, items...)
	for _, r := range rs {
		wantResult(t, r, true, "")
	}
	return mustLine(t, s, rs[0].LedgerIDs[0])
}

func TestLearnReport_핀_합침이_이어지면_끝에_남은_현재값이_잇고_되돌리면_모두_돌아온다(t *testing.T) {
	s, _ := newTestStore(t)
	a := pinnedUserRules(t, s, 1)[0]
	x, _ := mustSave(t, s, aiLearns(KindLesson, "배포 전에는 드라이런을 돌린다", ""))
	y, _ := mustSave(t, s, aiLearns(KindLesson, "캐시는 다섯 분만 둔다", ""))
	was := pinStates(t, s.DB())
	e := chainMerge(t, s, a.ID, x.ID, y.ID)
	wantCore(t, s, y.ID)
	wantState(t, s, x.ID, StateSuperseded, false)
	if d := pinDropsOf(e.Notes); len(d) != 0 {
		t.Fatalf("이은 자리를 빠졌다고 적었다: %+v", d)
	}
	mustRevert(t, s, e.ID, aiIn("s-1"))
	if got := pinStates(t, s.DB()); !mapsEqual(got, was) {
		t.Fatalf("되돌린 뒤 %v, 바꾸기 전 %v", got, was)
	}
	wantCore(t, s, a.ID)
}

func TestLearnReport_핀_합침의_끝이_핵심에_못_들면_까닭을_남긴다(t *testing.T) {
	long := aiLearns(KindLesson, "캐시는 다섯 분만 둔다", "")
	long.Body = strings.Repeat("가", 3000)
	plain := aiLearns(KindLesson, "캐시는 다섯 분만 둔다", "")
	for name, c := range map[string]struct {
		end    SaveInput
		remove bool // 같은 보고가 끝의 기억을 치운다
		reason string
	}{
		"한도를_넘음":       {long, false, PinReasonCoreFull},
		"끝의_기억을_함께_치움": {plain, true, PinReasonNotPinnable},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestStore(t)
			a := pinnedUserRules(t, s, 1)[0]
			x, _ := mustSave(t, s, aiLearns(KindLesson, "배포 전에는 드라이런을 돌린다", ""))
			y, _ := mustSave(t, s, c.end)
			var more []LearnItem
			if c.remove {
				more = append(more, LearnItem{Kind: LearnRemove, MemoryID: y.ID})
			}
			e := chainMerge(t, s, a.ID, x.ID, y.ID, more...)
			wantCore(t, s)
			if got, want := pinDropsOf(e.Notes), []PinDrop{{Memory: a.ID, Heir: y.ID, Reason: c.reason}}; !slices.Equal(got, want) {
				t.Fatalf("pin_dropped %+v, 기대 %+v", got, want)
			}
		})
	}
}

// 되돌리기는 옛 상태로 돌아가는 일이다: 되돌린 기억을 전에 대체했던 기억이 지금 치워져 있어도 「잇지 못했다」가 아니다.
func TestRevert_핀_되살림을_되돌릴_때_후계가_치워져_있어도_빠졌다고_적지_않는다(t *testing.T) {
	s := supStore(t)
	a, _ := mustSave(t, s, userSays(KindRule, "첫째 규칙", "하나"))
	b, _ := mustSave(t, s, userSays(KindRule, "둘째 규칙", "둘"))
	if _, err := s.Pin(a.ID, Who{}); err != nil {
		t.Fatal(err)
	}
	pinnedAt := mustGet(t, s, a.ID).Version
	if _, err := s.Supersede(a.ID, b.ID, "대체"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetState(b.ID, StateRemoved, "치움"); err != nil {
		t.Fatal(err)
	}
	r, err := s.RestoreVersion(a.ID, pinnedAt, Who{})
	if err != nil {
		t.Fatal(err)
	}
	res := mustRevert(t, s, r.ChangeID, Who{})
	if len(res.PinDropped) != 0 {
		t.Fatalf("%+v", res.PinDropped)
	}
}

// 진 쪽과 이긴 쪽을 합치면 한도를 넘어도, 되돌리기는 이긴 쪽을 먼저 핵심에서 내려 옛 기억의 자리를 비운다.
func TestLearnReport_핀_합침을_되돌리면_둘을_합쳐_한도를_넘어도_옛_핵심이_돌아온다(t *testing.T) {
	for name, chain := range map[string]bool{"한 번": false, "이어진 합침": true} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestStore(t)
			in := userSays(KindRule, "긴 핵심 규칙", "하나")
			in.Body = strings.Repeat("가", 1800)
			a, _ := mustSave(t, s, in)
			if _, err := s.Pin(a.ID, Who{}); err != nil {
				t.Fatal(err)
			}
			x, _ := mustSave(t, s, aiLearns(KindLesson, "배포 전에는 드라이런을 돌린다", ""))
			long := aiLearns(KindLesson, "캐시는 다섯 분만 둔다", "")
			long.Body = strings.Repeat("나", 1800)
			y, _ := mustSave(t, s, long)
			was := pinStates(t, s.DB())
			var change string
			if chain {
				change = chainMerge(t, s, a.ID, x.ID, y.ID).ID
			} else {
				tk, _ := materialRun(t, s, LearnOptions{})
				change = report(t, s, tk, LearnOptions{}, LearnItem{Kind: LearnMerge, MemoryID: y.ID, Absorb: []string{a.ID}})[0].LedgerIDs[0]
			}
			wantCore(t, s, y.ID)
			if r := mustRevert(t, s, change, aiIn("s-1")); len(r.PinDropped) != 0 {
				t.Fatalf("되돌리기가 pin을 돌려주지 못했다: %+v", r.PinDropped)
			}
			if got := pinStates(t, s.DB()); !mapsEqual(got, was) {
				t.Fatalf("되돌린 뒤 %v, 바꾸기 전 %v", got, was)
			}
		})
	}
}
