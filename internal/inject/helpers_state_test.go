package inject

import "github.com/crispebble/orbit-mem/internal/memory"

// candidateUnless is the state a test memory is saved in: confirmed when ok, else a candidate. New saves start
// confirmed (명세 · orbit-mem 2판 6절); the candidates a DB still holds keep their recall order.
func candidateUnless(ok bool) string {
	if ok {
		return memory.StateConfirmed
	}
	return memory.StateCandidate
}
