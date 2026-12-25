package main

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/sparse"
)

// testVocabFile has the special tokens and a word of every letter from a to e. The numbers are not
// those of a real model.
func testVocabFile() []byte {
	type word struct {
		text        string
		orig, canon uint16
		weight      float32
	}
	words := []word{
		{"<unk>", 0, 0, 0}, {"<cls>", 1, 1, 0}, {"<sep>", 2, 2, 0}, {"[D] ", 3, 3, 0}, {"[Q] ", 4, 4, 0},
		{"a", 5, 5, 1}, {"b", 6, 6, 1}, {"c", 7, 7, 1}, {"d", 8, 8, 1}, {"e", 9, 9, 1},
	}
	slices.SortFunc(words, func(a, b word) int { return cmp.Compare(a.text, b.text) })
	le := binary.LittleEndian
	b := le.AppendUint32([]byte("OMVOCAB1"), uint32(len(words)))
	for _, id := range []uint16{1, 2, 3, 0} {
		b = le.AppendUint16(b, id)
	}
	var text []byte
	for _, w := range words {
		text = append(text, w.text...)
		b = le.AppendUint32(b, uint32(len(text)))
		b = le.AppendUint16(b, w.orig)
		b = le.AppendUint16(b, w.canon)
		b = le.AppendUint32(b, math.Float32bits(w.weight))
	}
	return append(b, text...)
}

// testEncoder has a body that gives every token the row (id, place) and a head that gives the word
// of every row the strength 10.
func testEncoder(t *testing.T) (*encoder, *[][]float32) {
	t.Helper()
	vocab, err := sparse.OpenVocab(testVocabFile())
	if err != nil {
		t.Fatal(err)
	}
	var heads [][]float32
	return &encoder{
		vocab: vocab, maxTokens: 512, scale: 255,
		body: func(ids []int64) ([]float32, int, error) {
			var rows []float32
			for i, id := range ids {
				rows = append(rows, float32(id), float32(i))
			}
			return rows, 2, nil
		},
		head: func(rows []float32, width int) ([]float32, error) {
			heads = append(heads, slices.Clone(rows))
			terms := make([]float32, 10)
			for i := 0; i < len(rows); i += width {
				terms[int(rows[i])] = 10
			}
			return terms, nil
		},
	}, &heads
}

func TestEncode_표시_토큰의_자리만_빼고_머리_모델에_넣는다(t *testing.T) {
	e, heads := testEncoder(t)
	// 글에 적힌 표시도 모델에는 들어가고 머리 모델에는 들어가지 않는다.
	got, err := e.encode("a [D] b [Q] c")
	if err != nil {
		t.Fatal(err)
	}
	// cls(1) doc(3) a [D] b [Q] c sep(2)
	want := []float32{1, 0, 5, 2, 6, 4, 7, 6, 2, 7}
	if len(*heads) != 1 || !slices.Equal((*heads)[0], want) {
		t.Errorf("머리 모델에 넣은 것 %v, want %v", *heads, want)
	}
	if want := []byte{1, 0, 10, 2, 0, 10, 5, 0, 10, 6, 0, 10, 7, 0, 10}; !bytes.Equal(got, want) {
		t.Errorf("vector = %v, want %v", got, want)
	}
}

func TestEncode_머리_모델은_32자리씩_돌리고_최댓값을_모은다(t *testing.T) {
	e, heads := testEncoder(t)
	n := float32(0)
	head := e.head
	e.head = func(rows []float32, width int) ([]float32, error) {
		terms, _ := head(rows, width)
		n++
		// 단어 5는 둘째 묶음이 가장 세고, 단어 6은 NaN만, 단어 7은 NaN 뒤에 수가, 단어 8은 수 뒤에 NaN이 온다.
		nan := float32(math.NaN())
		terms[5] = []float32{0, 20, 90, 40}[int(n)]
		terms[6] = nan
		terms[7] = []float32{0, nan, 30, nan}[int(n)]
		terms[8] = []float32{0, 50, nan, nan}[int(n)]
		return terms, nil
	}
	got, err := e.encode(strings.Repeat("a ", 66)) // cls와 sep를 더해 68자리
	if err != nil {
		t.Fatal(err)
	}
	var sizes []int
	for _, h := range *heads {
		sizes = append(sizes, len(h)/2)
	}
	if !slices.Equal(sizes, []int{32, 32, 4}) {
		t.Errorf("묶음 %v", sizes)
	}
	if want := []byte{1, 0, 10, 2, 0, 10, 5, 0, 90, 7, 0, 30, 8, 0, 50}; !bytes.Equal(got, want) {
		t.Errorf("vector = %v, want %v", got, want)
	}
}

func TestEncode_긴_글은_maxTokens에서_자른다(t *testing.T) {
	e, _ := testEncoder(t)
	e.maxTokens = 16
	n := 0
	body := e.body
	e.body = func(ids []int64) ([]float32, int, error) { n = len(ids); return body(ids) }
	if _, err := e.encode(strings.Repeat("a b\x00\xff ", 1<<20)); err != nil || n != 16 {
		t.Errorf("토큰 %d개, %v", n, err)
	}
}

func TestEncode_단어가_없는_글은_모델을_돌리지_않고_오류다(t *testing.T) {
	e, heads := testEncoder(t)
	for _, max := range []int{1, 2, 3, 512} {
		e.maxTokens = max
		for _, s := range []string{"", " \n\t", "\x00\xff\xfe", "\u200b"} {
			if v, err := e.encode(s); err == nil || v != nil {
				t.Errorf("max %d, %q: %v, %v", max, s, v, err)
			}
		}
	}
	if len(*heads) > 0 {
		t.Error("모델을 돌렸다")
	}
}

func TestEncode_모델의_오류와_맞지_않는_결과는_오류다(t *testing.T) {
	broken := errors.New("고장")
	for name, set := range map[string]func(*encoder){
		"몸통의 오류": func(e *encoder) { e.body = func([]int64) ([]float32, int, error) { return nil, 0, broken } },
		"머리의 오류": func(e *encoder) { e.head = func([]float32, int) ([]float32, error) { return nil, broken } },
		"몸통의 자리 수가 다르다": func(e *encoder) {
			e.body = func([]int64) ([]float32, int, error) { return make([]float32, 6), 2, nil }
		},
		"몸통의 폭이 0": func(e *encoder) { e.body = func([]int64) ([]float32, int, error) { return nil, 0, nil } },
		"머리의 단어 수가 묶음마다 다르다": func(e *encoder) {
			n := 5
			e.head = func([]float32, int) ([]float32, error) { n++; return make([]float32, n), nil }
		},
		// 빈 벡터를 답으로 주면 그 기억의 점수가 늘 0이 된다.
		"모두 NaN": func(e *encoder) {
			e.head = func([]float32, int) ([]float32, error) {
				return slices.Repeat([]float32{float32(math.NaN())}, 10), nil
			}
		},
	} {
		e, _ := testEncoder(t)
		set(e)
		if v, err := e.encode(strings.Repeat("a ", 40)); err == nil || v != nil {
			t.Errorf("%s: %v, %v", name, v, err)
		}
	}
}
