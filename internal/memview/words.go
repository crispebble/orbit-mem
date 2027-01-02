package memview

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Mark says what happened to a piece of a text.
type Mark string

const (
	Same  Mark = "same"  // 두 글에 있다
	Added Mark = "added" // 뒷글에만 있다
	Gone  Mark = "gone"  // 앞글에만 있다
)

// Piece is a run of a compared text.
type Piece struct {
	Text string
	Mark Mark
}

// maxCompared는 낱말 단위로 견주는 한도(두 쪽 낱말 수의 곱)다. 넘으면 통째로 바뀐 것으로 본다.
const maxCompared = 1_000_000

// Diff compares a and b word by word. Joining the pieces that are not Added gives a byte for byte, and those
// that are not Gone give b. Two texts that differ too much to compare come out as one Gone and one Added piece
// between what they start and end with.
func Diff(a, b string) []Piece {
	x, y := tokens(a), tokens(b)
	head := 0
	for head < len(x) && head < len(y) && x[head] == y[head] {
		head++
	}
	tail := 0
	for tail < len(x)-head && tail < len(y)-head && x[len(x)-1-tail] == y[len(y)-1-tail] {
		tail++
	}
	var d differ
	d.add(Same, x[:head]...)
	mx, my := x[head:len(x)-tail], y[head:len(y)-tail]
	if words(mx)*words(my) > maxCompared {
		d.add(Gone, mx...)
		d.add(Added, my...)
	} else {
		d.compare(mx, my)
	}
	d.add(Same, x[len(x)-tail:]...)
	d.flush()
	return d.out
}

// tokens는 글을 빈칸 덩어리, 문장 부호 하나, 그 밖의 낱말로 자른다. 이어 붙이면 s가 된다(깨진 UTF-8도).
func tokens(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		end := i + size
		if kind := class(r); kind != 0 {
			for end < len(s) {
				next, n := utf8.DecodeRuneInString(s[end:])
				if class(next) != kind {
					break
				}
				end += n
			}
		}
		out = append(out, s[i:end])
		i = end
	}
	return out
}

// class는 이어지면 한 조각이 되는 글자의 갈래다(1 빈칸, 2 낱말). 0은 혼자 한 조각이다.
func class(r rune) int {
	switch {
	case unicode.IsSpace(r):
		return 1
	case unicode.IsPunct(r):
		return 0
	}
	return 2
}

func blank(token string) bool { return strings.TrimSpace(token) == "" }

func words(ts []string) (n int) {
	for _, t := range ts {
		if !blank(t) {
			n++
		}
	}
	return n
}

// differ는 조각을 모은다. 바뀐 덩어리는 뺀 것, 더한 것의 차례로 낸다.
type differ struct {
	out               []Piece
	same, gone, added strings.Builder
}

func (d *differ) add(mark Mark, ts ...string) {
	for _, t := range ts {
		switch mark {
		case Same:
			d.flushChanged()
			d.same.WriteString(t)
		case Gone:
			d.flushSame()
			d.gone.WriteString(t)
		case Added:
			d.flushSame()
			d.added.WriteString(t)
		}
	}
}

func (d *differ) emit(b *strings.Builder, mark Mark) {
	if b.Len() > 0 {
		d.out = append(d.out, Piece{b.String(), mark})
		b.Reset()
	}
}

func (d *differ) flushSame() { d.emit(&d.same, Same) }
func (d *differ) flushChanged() {
	d.emit(&d.gone, Gone)
	d.emit(&d.added, Added)
}
func (d *differ) flush() {
	d.flushSame()
	d.flushChanged()
}

// compare는 가장 긴 공통 낱말 줄(LCS)로 견준다.
func (d *differ) compare(x, y []string) {
	n, m := len(x), len(y)
	t := make([]int32, (n+1)*(m+1))
	w := m + 1
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				t[i*w+j] = t[(i+1)*w+j+1] + 1
			} else {
				t[i*w+j] = max(t[(i+1)*w+j], t[i*w+j+1])
			}
		}
	}
	type op struct {
		mark Mark
		t    string
	}
	var ops []op
	for i, j := 0, 0; i < n || j < m; {
		switch {
		case i < n && j < m && x[i] == y[j]:
			ops = append(ops, op{Same, x[i]})
			i, j = i+1, j+1
		case j < m && (i >= n || t[i*w+j+1] > t[(i+1)*w+j]):
			ops = append(ops, op{Added, y[j]})
			j++
		default:
			ops = append(ops, op{Gone, x[i]})
			i++
		}
	}
	for k, o := range ops {
		// 바뀐 낱말 사이의 빈칸만 같으면 낱말마다 쪼개져 읽기 어렵다: 양쪽 덩어리에 넣는다.
		if o.mark == Same && blank(o.t) && k > 0 && ops[k-1].mark != Same && k+1 < len(ops) && ops[k+1].mark != Same {
			d.add(Gone, o.t)
			d.add(Added, o.t)
			continue
		}
		d.add(o.mark, o.t)
	}
}

// Around keeps the changed pieces with n words of the text on each side of them and marks what it leaves out
// with an ellipsis. Of a text with no change it keeps the first 2n words. It is for showing: unlike the pieces
// of Diff it does not join back to the texts.
func Around(ps []Piece, n int) []Piece {
	changed := false
	for _, p := range ps {
		changed = changed || p.Mark != Same
	}
	var out []Piece
	for i, p := range ps {
		if p.Mark != Same {
			out = append(out, p)
			continue
		}
		before, after := i > 0, i+1 < len(ps)
		ts := tokens(p.Text)
		left, right := 0, 0 // 앞의 바뀐 곳과 뒤의 바뀐 곳에 붙여 남기는 조각 수
		switch {
		case !changed:
			left = cut(ts, 2*n, false)
		default:
			if before {
				left = cut(ts, n, false)
			}
			if after {
				right = cut(ts, n, true)
			}
		}
		if left+right >= len(ts) {
			out = append(out, p)
			continue
		}
		text := strings.TrimRightFunc(strings.Join(ts[:left], ""), unicode.IsSpace)
		rest := strings.TrimLeftFunc(strings.Join(ts[len(ts)-right:], ""), unicode.IsSpace)
		mid := "…"
		if left > 0 {
			mid = " " + mid
		}
		if right > 0 {
			mid += " "
		}
		out = append(out, Piece{text + mid + rest, Same})
	}
	return out
}

// contextRunes는 곁에 남기는 낱말 하나가 차지해도 되는 글자 수다. 띄어쓰기 없는 긴 글이 통째로 남지 않게 한다.
const contextRunes = 40

// cut은 ts의 한쪽 끝(fromEnd면 뒤)에서 낱말 n개를 담는 조각 수다.
func cut(ts []string, n int, fromEnd bool) (taken int) {
	found, runes := 0, 0
	for taken < len(ts) {
		t := ts[taken]
		if fromEnd {
			t = ts[len(ts)-1-taken]
		}
		if !blank(t) {
			if found == n {
				break
			}
			found++
		}
		if runes += utf8.RuneCountInString(t); runes > n*contextRunes {
			break
		}
		taken++
	}
	return taken
}
