//go:build !windows

package hostbridge

import (
	"os"
	"syscall"
)

// openNoFollow opens path for reading without following a link and without blocking on a pipe or device (a name
// swapped after it was checked); readFile then makes sure what opened is the regular file it saw.
func openNoFollow(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}
