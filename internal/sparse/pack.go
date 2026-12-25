package sparse

import (
	"cmp"
	"encoding/binary"
	"math"
	"slices"
)

// 벡터 꼴: (단어 번호 u16 작은 끝 먼저, 세기 u8)을 단어 번호 차례로 적는다.
const (
	vectorEntryLen = 3
	maxEntries     = 512
	maxStrength    = math.MaxUint8
)

// Merge gathers the model's output, one value per word id, into one value per canonical id: the
// highest of the words that share it. The result has as many places as the highest canonical id of
// the table needs. Values of ids that the table does not have are dropped.
func (v *Vocab) Merge(raw []float32) []float32 {
	out := make([]float32, v.terms)
	for i := range v.n {
		if w := v.entry(i); int(w.orig) < len(raw) && raw[w.orig] > out[w.canon] {
			out[w.canon] = raw[w.orig]
		}
	}
	return out
}

// Pack writes weights, indexed by canonical id, as a stored vector: per word its id (u16, little
// endian) and its strength round(value ÷ scale × 255), at most 255, in the order of the ids. Words
// of strength 0 are left out. Of more than 512 words the strongest stay, and of equally strong ones
// those with the lower id. Ids above 65535 are ignored. The result is empty when scale is not a
// positive finite number.
func Pack(weights []float32, scale float64) []byte {
	if !(scale > 0 && scale <= math.MaxFloat64) {
		return nil
	}
	type entry struct {
		id       uint16
		strength uint8
	}
	var kept []entry
	for id, w := range weights[:min(len(weights), math.MaxUint16+1)] {
		// NaN과 음수는 이 비교에서 빠진다.
		if s := math.Round(float64(w) / scale * maxStrength); s >= 1 {
			kept = append(kept, entry{uint16(id), uint8(min(s, maxStrength))})
		}
	}
	if len(kept) > maxEntries {
		slices.SortFunc(kept, func(a, b entry) int {
			return cmp.Or(cmp.Compare(b.strength, a.strength), cmp.Compare(a.id, b.id))
		})
		kept = kept[:maxEntries]
		slices.SortFunc(kept, func(a, b entry) int { return cmp.Compare(a.id, b.id) })
	}
	b := make([]byte, 0, len(kept)*vectorEntryLen)
	for _, e := range kept {
		b = append(binary.LittleEndian.AppendUint16(b, e.id), e.strength)
	}
	return b
}
