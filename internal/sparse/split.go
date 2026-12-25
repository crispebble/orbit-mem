package sparse

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// 나누는 규칙은 모델을 가르칠 때 쓴 도구(BertNormalizer, BertPreTokenizer, WordPiece)와 같아야 한다: 다르게 나누면 기억의
// 벡터와 질문의 낱말이 만나지 않는다.

const (
	// piecePrefix marks a piece that continues a word.
	piecePrefix = "##"
	// maxWordRunes is the longest word that is split into pieces; a longer one is the unknown word.
	maxWordRunes = 100
)

// 원본 도구는 서식 문자와 문장부호를 유니코드 8의 표로 가른다. 아래는 그 뒤에 Cf나 P가 된 글자라 원본에는 보통 글자이고,
// 그때는 P였다가 뒤에 다른 분류가 된 두 글자는 원본에 문장부호다. 공백과 한자 구간에는 이 차이가 없다.
var newer = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x061d, 0x061d, 1}, {0x0890, 0x0891, 1}, {0x08e2, 0x08e2, 1}, {0x09fd, 0x09fd, 1},
		{0x0a76, 0x0a76, 1}, {0x0c77, 0x0c77, 1}, {0x0c84, 0x0c84, 1}, {0x1b4e, 0x1b4f, 1},
		{0x1b7d, 0x1b7f, 1}, {0x2e43, 0x2e4f, 1}, {0x2e52, 0x2e5d, 1},
	},
	R32: []unicode.Range32{
		{0x10d6e, 0x10d6e, 1}, {0x10ead, 0x10ead, 1}, {0x10ed0, 0x10ed0, 1}, {0x10f55, 0x10f59, 1},
		{0x10f86, 0x10f89, 1}, {0x110cd, 0x110cd, 1}, {0x113d4, 0x113d5, 1}, {0x113d7, 0x113d8, 1},
		{0x1144b, 0x1144f, 1}, {0x1145a, 0x1145b, 1}, {0x1145d, 0x1145d, 1}, {0x11660, 0x1166c, 1},
		{0x116b9, 0x116b9, 1}, {0x1183b, 0x1183b, 1}, {0x11944, 0x11946, 1}, {0x119e2, 0x119e2, 1},
		{0x11a3f, 0x11a46, 1}, {0x11a9a, 0x11a9c, 1}, {0x11a9e, 0x11aa2, 1}, {0x11b00, 0x11b09, 1},
		{0x11be1, 0x11be1, 1}, {0x11c41, 0x11c45, 1}, {0x11c70, 0x11c71, 1}, {0x11ef7, 0x11ef8, 1},
		{0x11f43, 0x11f4f, 1}, {0x11fff, 0x11fff, 1}, {0x12ff1, 0x12ff2, 1}, {0x13430, 0x1343f, 1},
		{0x16d6d, 0x16d6f, 1}, {0x16e97, 0x16e9a, 1}, {0x16fe2, 0x16fe2, 1}, {0x1e5ff, 0x1e5ff, 1},
		{0x1e95e, 0x1e95f, 1},
	},
}

// markers are the special tokens that are looked for in a text.
type markers struct {
	list  []marker
	first [256]bool // first bytes of the texts in list
}

type marker struct {
	text string
	w    word
}

func (m *markers) add(text string, w word) {
	m.list = append(m.list, marker{text, w})
	m.first[text[0]] = true
}

// cut calls between for the text between markers and at for each marker, in the order of the text.
// Of the markers that begin at one place the longest is taken. It stops when either returns false.
func (m *markers) cut(s string, between func(string) bool, at func(word) bool) bool {
	done := 0
	for i := 0; i < len(s); {
		if !m.first[s[i]] {
			i++
			continue
		}
		var hit marker
		for _, c := range m.list {
			if len(c.text) > len(hit.text) && strings.HasPrefix(s[i:], c.text) {
				hit = c
			}
		}
		if hit.text == "" {
			i++
			continue
		}
		if !between(s[done:i]) || !at(hit.w) {
			return false
		}
		i += len(hit.text)
		done = i
	}
	return between(s[done:])
}

// split calls yield for every token of s until yield returns false.
func (v *Vocab) split(s string, yield func(word) bool) {
	v.rawMarkers.cut(s, func(part string) bool {
		return v.textMarkers.cut(normalize(part), func(plain string) bool {
			return v.cutWords(plain, yield)
		}, yield)
	}, yield)
}

// cutWords cuts a normalized text at spaces and around every punctuation mark.
func (v *Vocab) cutWords(s string, yield func(word) bool) bool {
	start := 0
	for i, r := range s {
		if r != ' ' && !punct(r) {
			continue
		}
		if i > start && !v.pieces(s[start:i], yield) {
			return false
		}
		start = i + utf8.RuneLen(r)
		if r != ' ' && !v.pieces(s[i:start], yield) {
			return false
		}
	}
	return start >= len(s) || v.pieces(s[start:], yield)
}

// pieces yields the word pieces of one word, each time the longest the table has. A word that cannot
// be split up to its end is the unknown word as a whole.
func (v *Vocab) pieces(w string, yield func(word) bool) bool {
	unknown := word{orig: v.unk}
	if utf8.RuneCountInString(w) > maxWordRunes {
		return yield(unknown)
	}
	var buf [maxWordRunes]word
	found := buf[:0]
	prefix := ""
	for a := 0; a < len(w); {
		// 가장 긴 단어보다 긴 조각은 찾지 않는다. 긴 덩어리(해시, base64)에서 거의 모든 시간이 그 헛찾기에 들었다.
		e := min(len(w), a+max(v.longest-len(prefix), 0))
		for e > a && e < len(w) && !utf8.RuneStart(w[e]) {
			e--
		}
		var hit word
		ok := false
		for e > a {
			if hit, ok = v.find(prefix, w[a:e]); ok {
				break
			}
			_, size := utf8.DecodeLastRuneInString(w[a:e])
			e -= size
		}
		if !ok {
			return yield(unknown)
		}
		found = append(found, hit)
		a, prefix = e, piecePrefix
	}
	for _, p := range found {
		if !yield(p) {
			return false
		}
	}
	return true
}

// normalize drops control and format characters, turns every white space into a space and puts
// spaces around ideographs. Letter case and accents stay.
func normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			b.WriteByte(' ')
		// 배정되지 않은 코드(Cn)는 원본이 남긴다.
		case r == 0 || r == utf8.RuneError ||
			unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs) && !unicode.Is(newer, r):
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		case ideograph(r):
			b.WriteByte(' ')
			b.WriteRune(r)
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ideograph has the ranges of the original, where one starts at U+2B920 although the Unicode block
// starts at U+2B820.
func ideograph(r rune) bool {
	return r >= 0x4E00 && r <= 0x9FFF || r >= 0x3400 && r <= 0x4DBF || r >= 0x20000 && r <= 0x2A6DF ||
		r >= 0x2A700 && r <= 0x2B73F || r >= 0x2B740 && r <= 0x2B81F || r >= 0x2B920 && r <= 0x2CEAF ||
		r >= 0xF900 && r <= 0xFAFF || r >= 0x2F800 && r <= 0x2FA1F
}

// punct counts every ASCII symbol as punctuation, not only those of the Unicode class P.
func punct(r rune) bool {
	if r < utf8.RuneSelf {
		return r >= '!' && r <= '/' || r >= ':' && r <= '@' || r >= '[' && r <= '`' || r >= '{' && r <= '~'
	}
	if r == 0x166D || r == 0x111C9 {
		return true
	}
	return unicode.IsPunct(r) && !unicode.Is(newer, r)
}

// Document returns the ids of text as the model reads a stored text: cls, the document mark, the
// words and sep. The result is cut at max ids, sep included, and is empty when max is not positive.
func (v *Vocab) Document(text string, max int) []int64 {
	if max <= 0 {
		return nil
	}
	ids := []int64{int64(v.cls), int64(v.doc)}
	if len(ids) < max {
		v.split(text, func(w word) bool {
			ids = append(ids, int64(w.orig))
			return len(ids) < max
		})
	}
	ids = append(ids, int64(v.sep))
	return ids[:min(len(ids), max)]
}
