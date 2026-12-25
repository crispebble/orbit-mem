// Package filelock takes a lock that processes on this computer share through a file.
package filelock

import (
	"os"
	"path/filepath"
	"time"
)

// Lock takes the lock of the file at path (creating it, private, and its folder), waiting up to
// wait. ok is false when another holder, in this process or another, still has it after wait. The
// lock is the OS file lock, so a crashed holder never leaves it taken. The file stays when the lock
// is given back: removing it would let two holders lock two files of the same name.
func Lock(path string, wait time.Duration) (unlock func(), ok bool, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	deadline := time.Now().Add(wait)
	for {
		got, err := tryLock(f)
		if err != nil {
			f.Close()
			return nil, false, err
		}
		if got {
			return func() { unlockFile(f); f.Close() }, true, nil
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, false, nil
		}
		time.Sleep(20 * time.Millisecond)
	}
}
