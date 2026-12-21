// Package testtier marks the heavy tests, so that `go test -short ./...` runs only the light tier.
// A test is heavy when it crosses a real boundary on this machine: it opens a SQLite database,
// starts a process (go build, git) or a localhost server. Writing temporary files alone does not
// make a test heavy. TestHeavyCallsAreMarked keeps every such test marked. Only tests import it.
package testtier

import "testing"

// Heavy skips t under -short. Call it first in a test, or in the test helper that makes the
// heavy call; why names the boundary, for example "file SQLite".
func Heavy(t testing.TB, why string) {
	t.Helper()
	if testing.Short() {
		t.Skip("heavy tier, skipped by -short: " + why)
	}
}
