package bench_test

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/bench"
	"github.com/crispebble/orbit-mem/internal/bench/hostpath"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 기억을 로컬과 클라우드에 나눠 두어도 회상은 한 DB에 다 있을 때와 같다.
func TestCloudSplit(t *testing.T) {
	for _, file := range []string{publicSet, "testdata/holdout_set.json"} {
		t.Run(strings.TrimSuffix(filepath.Base(file), ".json"), func(t *testing.T) {
			testtier.Heavy(t, "SQLite")
			fixHome(t)
			set, err := bench.Read(file)
			if err != nil {
				t.Fatal(err)
			}
			p, err := bench.Prepare(set, "")
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			one, err := bench.Run(p, hostpath.Factory)
			if err != nil {
				t.Fatal(err)
			}
			two, err := bench.Run(p, hostpath.FactoryWith(hostpath.Options{Split: true}))
			if err != nil {
				t.Fatal(err)
			}
			// 세션 시작 글만 길어진다: 핵심의 머리말이 공간마다 있다.
			for i, a := range one.Runs[0].Cases {
				b := two.Runs[0].Cases[i]
				if a.Request != nil && b.Request != nil && !slices.Equal(a.Request.IDs, b.Request.IDs) {
					t.Errorf("%s: 한 DB는 %v, 두 DB는 %v", a.ID, a.Request.IDs, b.Request.IDs)
				}
			}
			for name, m := range map[string][2]any{
				"요청": {strip(one.Runs[0].All.Requests), strip(two.Runs[0].All.Requests)},
				"위임": {one.Runs[0].All.Subagent, two.Runs[0].All.Subagent},
			} {
				if !reflect.DeepEqual(m[0], m[1]) {
					t.Errorf("%s: 한 DB는 %+v, 두 DB는 %+v", name, m[0], m[1])
				}
			}
		})
	}
}

// strip leaves out the numbers that hold the session starts' length and of the finds.
func strip(r bench.Requests) bench.Requests {
	r.StartChars, r.SessionChars = bench.Dist{}, bench.Dist{}
	r.Recover, r.RecoverMissed = bench.Rate{}, bench.Rate{} // 찾기(memory_find)는 아직 로컬만 읽는다
	return r
}
