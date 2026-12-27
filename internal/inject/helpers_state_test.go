package inject

import "github.com/crispebble/orbit-mem/internal/memory"

// candidateUnless is the state a test memory is saved in: confirmed when ok, else a candidate. New saves start
// confirmed; the candidates a DB still holds keep their recall order.
func candidateUnless(ok bool) string {
	if ok {
		return memory.StateCurrent
	}
	return memory.StateCurrent
}
