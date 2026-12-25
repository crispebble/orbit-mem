package sparse

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"math"
	"slices"
	"strings"
	"testing"
)

type testWord struct {
	text        string
	orig, canon uint16
	weight      float32
}

// 시험용 작은 단어표의 낱말이다. 번호는 자리대로가 아니어도 된다.
const (
	idUnk = 2
	idSep = 3
	idCls = 5
	idDoc = 50
)

func testWords() []testWord {
	ws := []testWord{
		{"<s>", 0, 0, 0},
		{"<unk>", idUnk, 2, 0},
		{"<sep>", idSep, 3, 0},
		{"<cls>", idCls, 4, 0},
		{"[D] ", idDoc, 5, 0},
		{"계약", 10, 6, 2},
		{"##계약", 11, 6, 2},
		{"해지", 12, 7, 3},
		{"##를", 13, 8, 0.5},
		{"a", 14, 9, 1},
		{"##a", 15, 9, 1},
		{"Go", 16, 10, 4},
		{".", 17, 11, 0.25},
		{"中", 18, 12, 1},
		{"文", 19, 13, 1},
		{"+", 20, 14, 1},
		{"。", 21, 15, 1},
		{"s", 22, 16, 1},
		{"<", 23, 17, 1},
		{">", 24, 18, 1},
		{"D", 25, 19, 1},
		{"[", 26, 20, 1},
		{"]", 27, 21, 1},
	}
	return ws
}

// encodeVocab writes words in the file format that OpenVocab reads.
func encodeVocab(ws []testWord) []byte {
	ws = slices.Clone(ws)
	slices.SortFunc(ws, func(a, b testWord) int { return cmp.Compare(a.text, b.text) })
	b := []byte("OMVOCAB1")
	le := binary.LittleEndian
	b = le.AppendUint32(b, uint32(len(ws)))
	for _, id := range []uint16{idCls, idSep, idDoc, idUnk} {
		b = le.AppendUint16(b, id)
	}
	var text bytes.Buffer
	for _, w := range ws {
		text.WriteString(w.text)
		b = le.AppendUint32(b, uint32(text.Len()))
		b = le.AppendUint16(b, w.orig)
		b = le.AppendUint16(b, w.canon)
		b = le.AppendUint32(b, math.Float32bits(w.weight))
	}
	return append(b, text.Bytes()...)
}

func testVocab(t *testing.T) *Vocab {
	t.Helper()
	v, err := OpenVocab(encodeVocab(testWords()))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDocument_글을_원본처럼_나눈다(t *testing.T) {
	v := testVocab(t)
	for _, c := range []struct {
		name, text string
		want       []int64
	}{
		{"빈 글", "", nil},
		{"공백만", " \t\r\n\u00a0\u3000\u2028", nil},
		{"한글은 이어지는 조각으로", "계약를 해지", []int64{10, 13, 12}},
		{"다른 단어 뒤의 조각", "해지계약", []int64{12, 11}},
		{"이어지는 조각이 없으면 모르는 단어", "계약해지", []int64{idUnk}},
		{"영어는 대소문자를 가린다", "Go go GO", []int64{16, idUnk, idUnk}},
		{"한자는 하나씩", "a中文a", []int64{14, 18, 19, 14}},
		{"기호는 하나씩", "Go+Go.。", []int64{16, 20, 16, 17, 21}},
		{"제어 문자와 서식 문자는 없앤다", "계\x00약\u200b \x07G\vo\f\u0085\ufffd", []int64{10, 16}},
		{"깨진 바이트는 없앤다", "G\xff\xfeo", []int64{16}},
		{"모르는 단어", "없는말 해지", []int64{idUnk, 12}},
		{"일부만 아는 단어는 통째로 모르는 단어", "계약서", []int64{idUnk}},
		{"100자 단어", strings.Repeat("a", 100), slices.Concat([]int64{14}, slices.Repeat([]int64{15}, 99))},
		{"101자 단어", strings.Repeat("a", 101), []int64{idUnk}},
		{"글에 적힌 특수 토큰은 하나로", "a<s><cls>a", []int64{14, 0, idCls, 14}},
		{"특수 토큰 사이를 지우지 않는다", "<\x00s>", []int64{23, 22, 24}},
		{"공백이 든 표지는 다듬은 글에서 찾는다", "a[D]\na", []int64{14, idDoc, 14}},
		{"공백이 없으면 표지가 아니다", "[D]", []int64{26, 25, 27}},
	} {
		want := slices.Concat([]int64{idCls, idDoc}, c.want, []int64{idSep})
		if got := v.Document(c.text, 512); !slices.Equal(got, want) {
			t.Errorf("%s: Document(%q) = %v, want %v", c.name, c.text, got, want)
		}
	}
}

// 원본 도구가 가진 유니코드 표는 오래되었다. 같은 벡터를 내려면 그 표대로 나눠야 한다.
func TestDocument_원본_도구의_유니코드_표를_따른다(t *testing.T) {
	v := testVocab(t)
	for _, c := range []struct {
		name, text string
		want       []int64
	}{
		{"배정되지 않은 코드는 글자다", "G\u0378o", []int64{idUnk}},
		{"뒤에 생긴 서식 문자는 남는다", "G\u0890o", []int64{idUnk}},
		{"뒤에 생긴 문장부호는 나누지 않는다", "Go\u2E55Go", []int64{idUnk}},
		{"보충 평면의 뒤에 생긴 문장부호", "Go\U00011F43Go", []int64{idUnk}},
		{"그때 문장부호였던 글자", "Go\u166DGo\U000111C9Go", []int64{16, idUnk, 16, idUnk, 16}},
		{"한자로 치지 않는 구간", "Go\U0002B820Go", []int64{idUnk}},
		{"한자로 치는 구간", "Go\U0002B920Go", []int64{16, idUnk, 16}},
	} {
		want := slices.Concat([]int64{idCls, idDoc}, c.want, []int64{idSep})
		if got := v.Document(c.text, 512); !slices.Equal(got, want) {
			t.Errorf("%s: Document(%+q) = %v, want %v", c.name, c.text, got, want)
		}
	}
}

// 단어표에서 가장 긴 단어만큼만 찾으므로, 그 길이의 경계를 본다. 자르는 자리가 글자 가운데에 걸리는 경우를 포함한다.
func TestDocument_가장_긴_단어까지의_조각을_찾는다(t *testing.T) {
	v, err := OpenVocab(encodeVocab(append(testWords(),
		testWord{"abcdefghij", 30, 22, 1}, testWord{"##abcdefghij", 31, 22, 1}, testWord{"가", 32, 23, 1}, testWord{"##나", 33, 24, 1})))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		text string
		want []int64
	}{
		{"abcdefghij", []int64{30}},
		{"abcdefghijabcdefghija", []int64{30, 31, 15}},
		{"가나나나나나", []int64{32, 33, 33, 33, 33, 33}},
		{"a" + strings.Repeat("가", 8), []int64{idUnk}},
	} {
		want := slices.Concat([]int64{idCls, idDoc}, c.want, []int64{idSep})
		if got := v.Document(c.text, 512); !slices.Equal(got, want) {
			t.Errorf("Document(%q) = %v, want %v", c.text, got, want)
		}
	}
}

func TestDocument_max개에서_자르고_sep도_잘린다(t *testing.T) {
	v := testVocab(t)
	for _, c := range []struct {
		max  int
		want []int64
	}{
		{-1, nil}, {0, nil}, {1, []int64{idCls}}, {2, []int64{idCls, idDoc}},
		{3, []int64{idCls, idDoc, 16}}, {4, []int64{idCls, idDoc, 16, 16}},
		{5, []int64{idCls, idDoc, 16, 16, idSep}},
	} {
		if got := v.Document("Go Go", c.max); !slices.Equal(got, c.want) {
			t.Errorf("max %d: %v, want %v", c.max, got, c.want)
		}
	}
	if got := v.Document(strings.Repeat("Go ", 100000), 512); len(got) != 512 || got[511] != 16 {
		t.Errorf("긴 글: len %d", len(got))
	}
}

func TestOpenVocab_깨진_단어표는_오류다(t *testing.T) {
	good := encodeVocab(testWords())
	le := binary.LittleEndian
	entry := func(i int) int { return 20 + 12*i }
	edit := func(f func(b []byte)) []byte {
		b := slices.Clone(good)
		f(b)
		return b
	}
	dup := testWords()
	dup = append(dup, dup[5])
	empty := append(testWords(), testWord{"", 40, 30, 1})
	nan := testWords()
	nan[5].weight = float32(math.NaN())
	neg := testWords()
	neg[5].weight = -1
	inf := testWords()
	inf[5].weight = float32(math.Inf(1))
	var zeros []testWord
	for i := range 1100 {
		zeros = append(zeros, testWord{"<" + strings.Repeat("z", 1+i/100) + string(rune('가'+i%100)) + ">", uint16(i), uint16(i), 0})
	}
	for name, b := range map[string][]byte{
		"빈 파일":           nil,
		"머리글이 짧다":        good[:19],
		"머리글이 다르다":       edit(func(b []byte) { b[7] = '2' }),
		"단어 수가 파일보다 크다":  edit(func(b []byte) { le.PutUint32(b[8:], math.MaxUint32) }),
		"단어 수가 0":        edit(func(b []byte) { le.PutUint32(b[8:], 0) })[:20],
		"글이 잘렸다":         good[:len(good)-1],
		"글 뒤에 남는 바이트":    append(slices.Clone(good), 'x'),
		"오프셋이 거꾸로다":      edit(func(b []byte) { le.PutUint32(b[entry(1):], 0) }),
		"오프셋이 글 밖이다":     edit(func(b []byte) { le.PutUint32(b[entry(1):], 1<<30) }),
		"단어 차례가 어긋난다":    edit(func(b []byte) { b[entry(len(testWords()))] = 0xff }),
		"같은 단어가 둘":       encodeVocab(dup),
		"빈 단어":           encodeVocab(empty),
		"무게가 NaN":        encodeVocab(nan),
		"무게가 음수":         encodeVocab(neg),
		"무게가 무한":         encodeVocab(inf),
		"무게 0인 단어가 지나치다": encodeVocab(zeros),
	} {
		if v, err := OpenVocab(b); err == nil || v != nil {
			t.Errorf("%s: 오류가 없다", name)
		}
	}
}

func FuzzDocument(f *testing.F) {
	f.Add("계약를 <s> [D] 中。\x00\xff")
	v, err := OpenVocab(encodeVocab(testWords()))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got := v.Document(s, 32); len(got) > 32 {
			t.Fatalf("len %d", len(got))
		}
		v.Query([]string{s}).Score([]byte(s), 3.52)
	})
}

func FuzzOpenVocab(f *testing.F) {
	f.Add(encodeVocab(testWords()))
	f.Fuzz(func(t *testing.T, b []byte) {
		if v, err := OpenVocab(b); err == nil {
			v.Document("계약를 a<s>", 32)
			v.Merge(make([]float32, 64))
		}
	})
}
