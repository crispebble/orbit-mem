package memory

import (
	"math"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// 비슷함은 저장할 때마다 같은 범위의 기억 모두와 견준다. 그래서 낱말의 꼬리와 다른 꼴을 목록을 훑지 않고 찾는다. 아래의
// slow*는 훑는 셈이고, 빠른 셈은 어떤 글에서도 이것과 같은 값을 내야 한다.

// slowTails are the tails of stemTails, longest first.
var slowTails = sync.OnceValue(func() []string {
	var out []string
	for t := range stemTails {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b string) int {
		if d := len([]rune(b)) - len([]rune(a)); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	return out
})

func slowStem(w string) string {
	rs := []rune(w)
	if len(rs) < 2 || fixedAdverbs[w] {
		return w
	}
	if kindOf(rs[0]) != kindHangul {
		for i, r := range rs {
			if kindOf(r) == kindHangul {
				if _, ok := stemTails[string(rs[i:])]; ok && i > 0 {
					return string(rs[:i])
				}
				return w
			}
		}
		return w
	}
	for _, t := range slowTails() {
		tr := []rune(t)
		n := len(rs) - len(tr)
		if n < 1 || string(rs[n:]) != t || n == 1 && !oneSyllableStemTails[t] {
			continue
		}
		for _, r := range rs[:n] {
			if kindOf(r) != kindHangul {
				return w
			}
		}
		if tailFits(stemTails[t], rs[n-1]) {
			return string(rs[:n])
		}
	}
	return w
}

func slowSameForm(w string, list []string) bool {
	rw := []rune(w)
	for _, x := range list {
		if isHangulStart(w) {
			rx := []rune(x)
			if len(rw) >= similarPrefixRunes && len(rx) >= similarPrefixRunes && rx[0] == rw[0] && syllableBase(rx[1]) == syllableBase(rw[1]) {
				return true
			}
		} else if isLatinWord(w) && isLatinWord(x) && min(len(w), len(x)) >= similarLatinPrefix && (strings.HasPrefix(w, x) || strings.HasPrefix(x, w)) {
			return true
		}
	}
	return false
}

func slowSimilarity(a, b []string) float64 {
	cover := func(a, b []string) float64 {
		if len(a) == 0 {
			return 0
		}
		sum := 0.0
		for _, w := range a {
			if slices.Contains(b, w) {
				sum++
			} else if slowSameForm(w, b) {
				sum += 0.5
			}
		}
		return sum / float64(len(a))
	}
	return math.Sqrt(cover(a, b) * cover(b, a))
}

// madeWords are words of every shape the rules tell apart: Hangul with and without a tail, one or two at a time, Latin words
// that begin one another, mixed ones and ones with marks.
func madeWords(r *rand.Rand, n int) []string {
	heads := []string{"배포", "배퐁", "백업", "화면", "키", "꼴", "사이", "추가", "제대로", "확인", "ᄒ", "ㅋ가", "각각", "답하", "답한", "실행", "한", "으로",
		"data", "database", "databases", "test", "tests", "testing", "ab", "abc", "pnpm", "v2", "é", "éa", "文書", "node.js", "ａｐｉ", "키a", "가1", "\u0301가"}
	tails := slowTails()
	out := make([]string, n)
	for i := range out {
		w := heads[r.Intn(len(heads))]
		for range r.Intn(3) {
			if r.Intn(4) == 0 {
				w += heads[r.Intn(len(heads))]
			} else {
				w += tails[r.Intn(len(tails))]
			}
		}
		out[i] = w
	}
	return out
}

func TestStemWord_꼬리를_찾는_셈은_목록을_훑는_셈과_같다(t *testing.T) {
	words := madeWords(rand.New(rand.NewSource(1)), 20000)
	for _, tail := range slowTails() {
		for _, head := range []string{"", "가", "각", "갈", "가나", "가낙", "가날", "a", "a가", "가a", "1", "文"} {
			words = append(words, head+tail)
		}
	}
	words = append(words, "", "\xff", "\xff은", "가\xff은", "가나\xff")
	for _, w := range words {
		if got, want := stemWord(w), slowStem(w); got != want {
			t.Fatalf("stemWord(%q) = %q, want %q", w, got, want)
		}
	}
}

func TestSimilarity_다른_꼴을_찾는_셈은_낱말을_모두_견주는_셈과_같다(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	half := 0
	for range 3000 {
		a := memoryTokens(strings.Join(madeWords(r, r.Intn(8)), " "), "", nil, strings.Join(madeWords(r, r.Intn(20)), " "))
		b := memoryTokens(strings.Join(madeWords(r, r.Intn(8)), " "), "", nil, strings.Join(madeWords(r, r.Intn(20)), " "))
		got, want := similarity(a, b), slowSimilarity(a.list, b.list)
		if got != want {
			t.Fatalf("similarity(%q, %q) = %v, want %v", a.list, b.list, got, want)
		}
		if want > 0 && want < 1 {
			half++
		}
	}
	if half < 1000 { // 견줄 것이 있는 짝이어야 한다
		t.Fatalf("only %d pairs are partly alike", half)
	}
}

// 가까운 기억은 저장 옆에 보이는 참고다: 그것을 찾느라 저장이 늦어지지 않게, 시간을 준 부름은 그때까지 찾은 것만 받는다. 찾기 점수가
// 높은 것부터 견주므로 먼저 멈춰도 가장 닮았을 법한 것은 본다.
func TestSaveCheck_시간이_다하면_찾은_만큼만_준다(t *testing.T) {
	s, _ := newTestStore(t)
	for _, title := range []string{"배포 공지는 하루 전에 올린다", "배포 공지는 이틀 전에 올린다", "배포 공지는 사흘 전에 올린다"} {
		saveDoc(t, s, title, "", "")
	}
	in := checkIn("배포 공지는 나흘 전에 올린다", "", "")
	all := mustCheckMins(t, s, in, CheckMins{Similar: math.Inf(1)})
	if len(all.Near) != 3 {
		t.Fatalf("without a limit: %+v", all)
	}
	if got := mustCheckMins(t, s, in, CheckMins{Similar: math.Inf(1), For: time.Minute}); !slices.Equal(got.Near, all.Near) {
		t.Errorf("with time enough: %+v, want %+v", got.Near, all.Near)
	}
	if got := mustCheckMins(t, s, in, CheckMins{Similar: math.Inf(1), For: 1}); got.Verdict != CheckNew || len(got.Near) != 1 {
		t.Errorf("out of time: %+v, want the one looked at first", got)
	}
}
