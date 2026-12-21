package memory

import "testing"

// inSession is in saved from session (SaveInput.Session).
func inSession(in SaveInput, session string) SaveInput {
	in.Session = session
	return in
}

// stateNow is the state memory id has now.
func stateNow(t *testing.T, s *Store, id string) string {
	t.Helper()
	return stateOf(t, s, id).State
}

// asCandidate is in saved as a candidate: the state saves no longer start in (명세 · orbit-mem 2판 6절), kept for
// the behavior of the candidates a DB still holds.
func asCandidate(in SaveInput) SaveInput {
	in.State = StateCandidate
	return in
}
