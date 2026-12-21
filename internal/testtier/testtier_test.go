package testtier

import (
	"flag"
	"strconv"
	"testing"
)

// setShort sets -test.short for the rest of t, as `go test -short` would have.
// Callers must not run in parallel: the flag is the process's.
func setShort(t *testing.T, on bool) {
	t.Helper()
	f := flag.Lookup("test.short")
	old := f.Value.String()
	if err := f.Value.Set(strconv.FormatBool(on)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Value.Set(old) })
}

func TestHeavy_short이면_건너뛴다(t *testing.T) {
	setShort(t, true)
	var inner *testing.T
	reached := false
	t.Run("heavy", func(t *testing.T) {
		inner = t
		Heavy(t, "file SQLite")
		reached = true
	})
	if !inner.Skipped() || reached {
		t.Fatalf("-short에서 건너뛰지 않았다: skipped=%v reached=%v", inner.Skipped(), reached)
	}
}

func TestHeavy_short가_아니면_그대로_돈다(t *testing.T) {
	setShort(t, false)
	var inner *testing.T
	reached := false
	t.Run("heavy", func(t *testing.T) {
		inner = t
		Heavy(t, "file SQLite")
		reached = true
	})
	if inner.Skipped() || !reached {
		t.Fatalf("-short가 아닌데 건너뛰었다: skipped=%v reached=%v", inner.Skipped(), reached)
	}
}
