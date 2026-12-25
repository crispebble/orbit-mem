package main

import (
	"errors"
	"fmt"
	"slices"

	"github.com/crispebble/orbit-mem/internal/sparse"
)

// headRows is how many places of a text the head model reads at once. Inside it makes a value for
// every word of the model at every place, so all places at once would need more than a hundred megabytes.
const headRows = 32

// encoder makes the vector of a text with the two halves of a model.
type encoder struct {
	vocab     *sparse.Vocab
	maxTokens int
	scale     float64
	// body reads the ids of a text and returns one row of width values per id.
	body func(ids []int64) (rows []float32, width int, err error)
	// head reads some of those rows and returns, for every word id of the model, the highest value
	// that any of them gives to it.
	head func(rows []float32, width int) ([]float32, error)
}

// encode returns the stored vector of text. A text without a word is an error, and so is a result
// without one: an empty vector would look like a memory that fits no question.
func (e *encoder) encode(text string) ([]byte, error) {
	ids := e.vocab.Document(text, e.maxTokens)
	if slices.Equal(ids, e.vocab.Document("", e.maxTokens)) {
		return nil, errors.New("the text has no word")
	}
	rows, width, err := e.body(ids)
	if err != nil {
		return nil, err
	}
	if width <= 0 || len(rows) != len(ids)*width {
		return nil, fmt.Errorf("the body model gave %d values of width %d for %d tokens", len(rows), width, len(ids))
	}
	skip := marks(e.vocab)
	kept := rows[:0]
	for i, id := range ids {
		if !slices.Contains(skip, id) {
			kept = append(kept, rows[i*width:(i+1)*width]...)
		}
	}
	var best []float32
	for part := range slices.Chunk(kept, headRows*width) {
		terms, err := e.head(part, width)
		if err != nil {
			return nil, err
		}
		if best == nil {
			best = make([]float32, len(terms))
		}
		if len(terms) != len(best) {
			return nil, fmt.Errorf("the head model gave %d words after %d", len(terms), len(best))
		}
		for i, x := range terms {
			// max()는 NaN을 남긴다. 이 비교는 버린다.
			if x > best[i] {
				best[i] = x
			}
		}
	}
	vector := sparse.Pack(e.vocab.Merge(best), e.scale)
	if len(vector) == 0 {
		return nil, errors.New("the model gave no word")
	}
	return vector, nil
}

// marks returns the ids of the marks that tell the model what a text is, a stored text or a
// question. The model was trained to pool without their places, also where a text has one written
// out in it.
func marks(v *sparse.Vocab) []int64 {
	ids := v.Document("", 2)[1:] // cls와 문서 표시 가운데 뒤의 것만. cls의 자리는 풀링에 남는다
	// 단어표는 질문 표시의 번호를 따로 알려 주지 않는다. 표시를 아는 단어표에서만 이 글이 토큰 하나가 된다.
	if q := v.Document("[Q] ", 5); len(q) == 4 {
		ids = append(ids, q[2])
	}
	return ids
}
