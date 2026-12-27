package main

import (
	"strings"
	"testing"
)

func TestConfigSet_보관_키를_바꾸고_show가_보인다(t *testing.T) {
	home(t)
	for _, kv := range [][2]string{{"historyDays", "90"}, {"snapshotKeep", "0"}} {
		if _, errOut, code := run(t, "", "config", "set", kv[0], kv[1]); code != 0 {
			t.Fatalf("%s: %d %s", kv[0], code, errOut)
		}
	}
	out, errOut, code := run(t, "", "config", "show")
	if code != 0 {
		t.Fatal(errOut)
	}
	for _, want := range []string{`"historyDays": 90`, `"snapshotKeep": 0`} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %s:\n%s", want, out)
		}
	}
	for _, bad := range [][2]string{{"historyDays", "7"}, {"historyDays", "abc"}, {"historyDays", "30x"}, {"snapshotKeep", "-1"}, {"snapshotKeep", "101"}} {
		if _, _, code := run(t, "", "config", "set", bad[0], bad[1]); code == 0 {
			t.Errorf("%s=%s accepted", bad[0], bad[1])
		}
	}
	_, errOut, _ = run(t, "", "config", "set", "nope", "1")
	for _, key := range []string{"historyDays", "snapshotKeep"} {
		if !strings.Contains(errOut, key) {
			t.Errorf("the key list lacks %s: %s", key, errOut)
		}
	}
}
