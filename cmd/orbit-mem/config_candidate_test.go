package main

import (
	"strings"
	"testing"
)

func TestConfigSet_후보_단_키를_바꾸고_show가_보인다(t *testing.T) {
	home(t)
	for _, kv := range [][2]string{{"recallCandidateMinScore", "0.25"}, {"recallCandidateMinRelative", "0.7"}, {"recallMaxLines", "3"}} {
		if _, errOut, code := run(t, "", "config", "set", kv[0], kv[1]); code != 0 {
			t.Fatalf("%s: %d %s", kv[0], code, errOut)
		}
	}
	out, errOut, code := run(t, "", "config", "show")
	if code != 0 {
		t.Fatal(errOut)
	}
	for _, want := range []string{`"recallCandidateMinScore": 0.25`, `"recallCandidateMinRelative": 0.7`, `"recallMaxLines": 3`} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %s:\n%s", want, out)
		}
	}
	for _, bad := range [][2]string{{"recallCandidateMinScore", "0"}, {"recallCandidateMinRelative", "NaN"}, {"recallMaxLines", "2"}, {"recallMaxLines", "abc"}} {
		if _, _, code := run(t, "", "config", "set", bad[0], bad[1]); code == 0 {
			t.Errorf("%s=%s accepted", bad[0], bad[1])
		}
	}
	_, errOut, _ = run(t, "", "config", "set", "nope", "1")
	for _, key := range []string{"recallCandidateMinScore", "recallCandidateMinRelative", "recallMaxLines"} {
		if !strings.Contains(errOut, key) {
			t.Errorf("the key list lacks %s: %s", key, errOut)
		}
	}
}
