package memview

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func sides(ps []Piece) (before, after string) {
	var a, b strings.Builder
	for _, p := range ps {
		if p.Mark != Added {
			a.WriteString(p.Text)
		}
		if p.Mark != Gone {
			b.WriteString(p.Text)
		}
	}
	return a.String(), b.String()
}

func marked(ps []Piece, mark Mark) (out []string) {
	for _, p := range ps {
		if p.Mark == mark {
			out = append(out, p.Text)
		}
	}
	return out
}

func TestDiff_바뀐_낱말만_표시한다(t *testing.T) {
	ps := Diff("bookmark-web은 Node 20으로 빌드한다.", "bookmark-web은 Node 22로 빌드한다.")
	if gone, added := strings.Join(marked(ps, Gone), "|"), strings.Join(marked(ps, Added), "|"); gone != "20으로" || added != "22로" {
		t.Errorf("뺀 것 %q, 더한 것 %q", gone, added)
	}
}

func TestDiff_이어진_바뀐_낱말은_한_덩어리다(t *testing.T) {
	ps := Diff("앞 하나 둘 뒤", "앞 셋 넷 뒤")
	if gone, added := marked(ps, Gone), marked(ps, Added); len(gone) != 1 || gone[0] != "하나 둘" || len(added) != 1 || added[0] != "셋 넷" {
		t.Errorf("%q %q", gone, added)
	}
}

func TestDiff_이어_붙이면_앞글과_뒷글이_글자_그대로다(t *testing.T) {
	words := []string{"배포", "Node", "22", "로", " ", "  ", "\n", "\r\n", "\t", ".", ",", "-", "「", "é", "é", "👍", "\xff", "同步"}
	r := rand.New(rand.NewPCG(3, 4))
	text := func() string {
		var b strings.Builder
		for range r.IntN(30) {
			b.WriteString(words[r.IntN(len(words))])
		}
		return b.String()
	}
	for range 3000 {
		a, b := text(), text()
		ps := Diff(a, b)
		if x, y := sides(ps); x != a || y != b {
			t.Fatalf("%q -> %q: %q %q", a, b, x, y)
		}
		for _, n := range []int{0, 1, 3} {
			Around(ps, n)
		}
	}
}

func TestDiff_낱말_수의_곱이_백만을_넘으면_통째로_바뀐_것이다(t *testing.T) {
	a := "머리 " + strings.Repeat("가 같은 ", 600) + "꼬리"
	b := "머리 " + strings.Repeat("나 같은 ", 600) + "꼬리"
	ps := Diff(a, b)
	if len(marked(ps, Gone)) != 1 || len(marked(ps, Added)) != 1 {
		t.Errorf("조각 %d개", len(ps))
	}
	if x, y := sides(ps); x != a || y != b {
		t.Error("글이 달라졌다")
	}
	if len(ps) != 4 { // 같은 머리, 뺀 것, 더한 것, 같은 꼬리
		t.Errorf("조각 %d개", len(ps))
	}
}

func TestDiff_5만_자_두_글도_빨리_끝난다(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	long := func() string {
		var b strings.Builder
		for n := 0; n < 50000; n += 3 {
			b.WriteRune('가' + rune(r.IntN(100)))
			b.WriteString("a ")
		}
		return b.String()
	}
	a, b := long(), long()
	start := time.Now()
	for _, pair := range [][2]string{{a, b}, {a, a + "끝"}, {a, ""}, {strings.Repeat("가", 50000), strings.Repeat("나", 50000)}} {
		Around(Diff(pair[0], pair[1]), 3)
	}
	// 끝 기준은 한 번에 0.5초다. 느린 기계를 생각해 넉넉히 둔다.
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("%v 걸렸다", d)
	}
}

func text(ps []Piece) string {
	var b strings.Builder
	for _, p := range ps {
		switch p.Mark {
		case Added:
			b.WriteString("{+" + p.Text + "}")
		case Gone:
			b.WriteString("{-" + p.Text + "}")
		default:
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func TestAround_바뀐_곳의_둘레만_남긴다(t *testing.T) {
	a := "a b c d e f g h i j k l m n o"
	b := "a b c d E f g h i j k L m n o"
	if got, want := text(Around(Diff(a, b), 2)), "… c d {-e}{+E} f g … j k {-l}{+L} m n …"; got != want {
		t.Errorf("%q, 바라는 것 %q", got, want)
	}
	if got := text(Around(Diff("a b", "a c"), 3)); got != "a {-b}{+c}" {
		t.Errorf("%q", got)
	}
	if got := text(Around(Diff("a b c d", "a b c d"), 1)); got != "a b …" {
		t.Errorf("바뀐 곳이 없으면 앞부분이다: %q", got)
	}
}
