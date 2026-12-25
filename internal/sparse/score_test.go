package sparse

import (
	"encoding/binary"
	"math"
	"slices"
	"strings"
	"testing"
)

func vector(pairs ...int) []byte {
	var b []byte
	for i := 0; i < len(pairs); i += 2 {
		b = binary.LittleEndian.AppendUint16(b, uint16(pairs[i]))
		b = append(b, byte(pairs[i+1]))
	}
	return b
}

func TestScore_손계산과_같다(t *testing.T) {
	v := testVocab(t)
	const scale = 2.55 // 세기 1이 0.01이다
	// 합친 번호 6(계약, 무게 2) 100 → 1.00, 7(해지, 3) 200 → 2.00, 9(a, 1) 50 → 0.50
	vec := vector(6, 100, 7, 200, 9, 50)
	for _, c := range []struct {
		name    string
		phrases []string
		want    float64
	}{
		{"표현 하나", []string{"계약 해지"}, (2*1.0 + 3*2.0) / math.Sqrt(5)},
		{"같은 합친 번호는 한 번", []string{"계약 계약계약 계약"}, 2 * 1.0 / math.Sqrt(2)},
		{"무게 합이 1보다 작으면 1로 나눈다", []string{"a"}, 1 * 0.5 / 1},
		{"기억에 없는 단어도 나눗수에 든다", []string{"계약 Go"}, 2 * 1.0 / math.Sqrt(6)},
		{"표현 여럿은 평균", []string{"계약", "해지", "모름"}, (2*1.0/math.Sqrt2 + 3*2.0/math.Sqrt(3) + 0) / 3},
		{"특수 토큰은 무게가 없다", []string{"<s> <cls> 없는말"}, 0},
		{"표현이 없다", nil, 0},
	} {
		if got := v.Query(c.phrases).Score(vec, scale); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestScore_어떤_벡터에도_넘치지_않는다(t *testing.T) {
	q := testVocab(t).Query([]string{"계약"})
	for name, vec := range map[string][]byte{
		"없음": nil, "두 바이트": {6, 0}, "단어표 밖 번호": vector(65535, 255),
	} {
		if got := q.Score(vec, 3.52); got != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
	if got := (Query{}).Score(vector(6, 1), 3.52); got != 0 {
		t.Errorf("zero Query: %v", got)
	}
}

func TestQuery_글은_앞_4000자만_본다(t *testing.T) {
	v := testVocab(t)
	vec := vector(7, 255)
	in := strings.Repeat(" ", 3998) + "해지"
	out := strings.Repeat(" ", 4000) + "해지"
	if got := v.Query([]string{in}).Score(vec, 1); got == 0 {
		t.Error("4000자 안의 낱말이 빠졌다")
	}
	if got := v.Query([]string{out}).Score(vec, 1); got != 0 {
		t.Errorf("4000자 밖의 낱말을 보았다: %v", got)
	}
}

func TestMerge_합친_번호마다_최댓값을_모은다(t *testing.T) {
	v := testVocab(t)
	raw := make([]float32, 60)
	raw[10], raw[11] = 1, 3 // 계약, ##계약 → 6
	raw[14], raw[15] = 5, 2 // a, ##a → 9
	raw[idDoc] = 7          // → 5
	raw[59] = 9             // 단어표에 없는 번호
	got := v.Merge(raw)
	want := make([]float32, 22) // 가장 큰 합친 번호가 21
	want[5], want[6], want[9] = 7, 3, 5
	if !slices.Equal(got, want) {
		t.Errorf("Merge = %v, want %v", got, want)
	}
	if got := v.Merge(raw[:11]); got[6] != 1 || got[9] != 0 || len(got) != 22 {
		t.Errorf("짧은 입력: %v", got)
	}
}

func TestPack_세기로_줄이고_번호_차례로_적는다(t *testing.T) {
	const scale = 2.55
	w := make([]float32, 10)
	w[1] = 0.004 // 0.4 → 0: 뺀다
	w[2] = 0.006 // 0.6 → 1
	w[3] = 2.55  // 255
	w[4] = 100   // 255를 넘지 않는다
	w[5] = -1
	w[6] = float32(math.NaN())
	w[7] = float32(math.Inf(1))
	w[9] = 1
	if got, want := Pack(w, scale), vector(2, 1, 3, 255, 4, 255, 7, 255, 9, 100); !slices.Equal(got, want) {
		t.Errorf("Pack = %v, want %v", got, want)
	}
	for _, scale := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		if got := Pack(w, scale); len(got) != 0 {
			t.Errorf("scale %v: %v", scale, got)
		}
	}
}

func TestPack_512개를_넘으면_센_것부터_같으면_번호가_작은_것을_남긴다(t *testing.T) {
	const scale = 255 // 값이 곧 세기다
	w := make([]float32, 600)
	for i := range w {
		w[i] = 10
	}
	w[599] = 200
	w[0] = 9.8 // 세기 10: 다른 10과 같으니 번호가 작아 남는다
	got := Pack(w, scale)
	if len(got) != 1536 {
		t.Fatalf("len %d", len(got))
	}
	var want []int
	for i := range 511 {
		want = append(want, i, 10)
	}
	want = append(want, 599, 200)
	if !slices.Equal(got, vector(want...)) {
		t.Errorf("남긴 것이 다르다: 끝 %v", got[len(got)-9:])
	}
}
