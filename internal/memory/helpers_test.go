package memory

import (
	"context"
	"path/filepath"
	"testing"
)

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

// asCandidate is in saved as a candidate: the state saves no longer start in, kept for
// the behavior of the candidates a DB still holds.
func asCandidate(in SaveInput) SaveInput {
	in.State = StateCurrent
	return in
}

// ReadCopyInfo is OpenCopy and Info for a caller that needs nothing else of the copy at path. A compressed copy is
// unpacked next to it for the time of the call.
func ReadCopyInfo(path string) (CopyInfo, error) {
	c, err := OpenCopy(context.Background(), path, filepath.Dir(path))
	if err != nil {
		return CopyInfo{}, err
	}
	defer c.Close()
	return c.Info()
}

// CheckCopy says whether path, compressed or not, is an intact memory DB.
func CheckCopy(path string) error {
	_, err := ReadCopyInfo(path)
	return err
}

// ForgottenInCopy is OpenCopy and ForgottenIn for a caller that needs nothing else of the copy at path. A compressed
// copy is unpacked next to it for the time of the call.
func (s *Store) ForgottenInCopy(path string) (int, error) {
	c, err := OpenCopy(context.Background(), path, filepath.Dir(path))
	if err != nil {
		return 0, err
	}
	defer c.Close()
	return s.ForgottenIn(c)
}
