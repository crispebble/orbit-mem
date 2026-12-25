// Package sparse computes the sparse vectors of the search model pack: it splits a text into the
// words of the model, gathers the weights the model gave to them, and scores a question against a
// stored vector. It opens no file and imports the standard library only, so that both the program
// and the encoder of a pack can use it.
package sparse

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
)

const (
	magic     = "OMVOCAB1"
	headerLen = len(magic) + 4 + 4*2
	entryLen  = 4 + 2 + 2 + 4
	// maxMarkers bounds the words of weight 0. Every one of them is looked for at each place of a
	// text, so a damaged table full of them would make splitting a text take very long.
	maxMarkers = 1024
)

// Vocab is the word table of a model. It is read only and safe for use by several goroutines.
//
// A word of weight 0 is a special token of the model. One that is written out in a text is taken as
// that one token and is not split. A marker without a space is looked for in the text as it is, and
// one with a space in the normalized text.
type Vocab struct {
	// 단어마다 지도를 만들지 않는다: 요청마다 새 프로세스가 읽으므로, 파일 바이트를 그대로 두고 두 갈래로 찾는다.
	entries []byte
	words   []byte
	n       int
	// longest is the length in bytes of the longest word.
	longest int

	cls, sep, doc, unk uint16
	// terms is one more than the highest canonical id.
	terms int

	rawMarkers, textMarkers markers
}

// word is what the table says of one word. The weight is 0 for a special token and for a word the
// table does not have.
type word struct {
	orig, canon uint16
	weight      float32
}

// OpenVocab reads a word table. All integers are little endian:
//
//	"OMVOCAB1", number of words u32, ids of cls, sep, doc and unk u16 each,
//	per word: end offset of its text u32, id u16, canonical id u16, question weight f32,
//	the texts of the words joined together.
//
// The words are in strictly increasing byte order. A wrong length, order or offset, a weight that is
// negative or not finite, and more than 1024 words of weight 0 are errors. The Vocab keeps b, which
// the caller must not change afterwards.
func OpenVocab(b []byte) (*Vocab, error) {
	if len(b) < headerLen || string(b[:len(magic)]) != magic {
		return nil, errors.New("sparse: not a word table")
	}
	le := binary.LittleEndian
	count := le.Uint32(b[len(magic):])
	if count == 0 || uint64(count) > uint64(len(b)-headerLen)/uint64(entryLen) {
		return nil, fmt.Errorf("sparse: word table of %d bytes cannot hold %d words", len(b), count)
	}
	ids := b[len(magic)+4:]
	v := &Vocab{
		n:   int(count),
		cls: le.Uint16(ids), sep: le.Uint16(ids[2:]), doc: le.Uint16(ids[4:]), unk: le.Uint16(ids[6:]),
	}
	v.entries = b[headerLen : headerLen+v.n*entryLen]
	v.words = b[headerLen+v.n*entryLen:]

	var start uint32
	var prev []byte
	found := 0
	for i := range v.n {
		e := v.entries[i*entryLen:]
		end := le.Uint32(e)
		if end <= start || uint64(end) > uint64(len(v.words)) {
			return nil, fmt.Errorf("sparse: word %d has a wrong offset", i)
		}
		text := v.words[start:end]
		if i > 0 && string(text) <= string(prev) {
			return nil, fmt.Errorf("sparse: word %d is out of order", i)
		}
		v.longest = max(v.longest, len(text))
		w := v.entry(i)
		if !(w.weight >= 0 && w.weight <= math.MaxFloat32) {
			return nil, fmt.Errorf("sparse: word %d has a wrong weight", i)
		}
		if w.weight == 0 {
			if found++; found > maxMarkers {
				return nil, fmt.Errorf("sparse: more than %d words of weight 0", maxMarkers)
			}
			if s := string(text); strings.Contains(s, " ") {
				v.textMarkers.add(s, w)
			} else {
				v.rawMarkers.add(s, w)
			}
		}
		v.terms = max(v.terms, int(w.canon)+1)
		start, prev = end, text
	}
	if int(start) != len(v.words) {
		return nil, errors.New("sparse: bytes left after the last word")
	}
	return v, nil
}

func (v *Vocab) entry(i int) word {
	e := v.entries[i*entryLen:]
	le := binary.LittleEndian
	return word{le.Uint16(e[4:]), le.Uint16(e[6:]), math.Float32frombits(le.Uint32(e[8:]))}
}

func (v *Vocab) text(i int) []byte {
	var start uint32
	if i > 0 {
		start = binary.LittleEndian.Uint32(v.entries[(i-1)*entryLen:])
	}
	return v.words[start:binary.LittleEndian.Uint32(v.entries[i*entryLen:])]
}

// find looks up the word prefix+s.
func (v *Vocab) find(prefix, s string) (word, bool) {
	lo, hi := 0, v.n
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		t := v.text(mid)
		head := min(len(prefix), len(t))
		c := strings.Compare(string(t[:head]), prefix)
		if c == 0 {
			c = strings.Compare(string(t[head:]), s)
		}
		switch {
		case c < 0:
			lo = mid + 1
		case c > 0:
			hi = mid
		default:
			return v.entry(mid), true
		}
	}
	return word{}, false
}
