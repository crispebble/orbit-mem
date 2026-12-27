package main

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestConfigSet_autoLearnPages를_바꾸면_정리_도구가_그_값을_읽는다(t *testing.T) {
	home(t)
	if n := learnPagesOf(); n != memory.DefaultLearnPages {
		t.Fatalf("default %d", n)
	}
	if _, errOut, code := run(t, "", "config", "set", "autoLearnPages", "5"); code != 0 {
		t.Fatal(errOut)
	}
	if n := learnPagesOf(); n != 5 {
		t.Fatalf("set %d", n)
	}
	for _, bad := range []string{"0", "6", "abc"} {
		if _, _, code := run(t, "", "config", "set", "autoLearnPages", bad); code == 0 {
			t.Errorf("autoLearnPages=%s accepted", bad)
		}
	}
	if _, errOut, _ := run(t, "", "config", "set", "nope", "1"); !strings.Contains(errOut, "autoLearnPages") {
		t.Errorf("the key list lacks autoLearnPages: %s", errOut)
	}
}
