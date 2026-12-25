//go:build !windows

package main

import (
	"fmt"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// niceness is the priority of the program: work in the background gives way to what the user does.
const niceness = 10

// lowerPriority lowers the priority of the program. It must be called from the main goroutine, before
// the model is opened, and keeps that goroutine on its thread. It does nothing when the system
// refuses.
func lowerPriority() {
	// Linux에서는 우선순위가 스레드마다 있고, 새 스레드는 만든 스레드의 것을 물려받는다. 모델의 계산 스레드는 모델을 여는
	// 스레드가 만든다.
	runtime.LockOSThread()
	_ = unix.Setpriority(unix.PRIO_PROCESS, 0, niceness)
}

// takeStdout returns the standard output and leads everything that is written to it in another way to
// the standard error output: only the lines of the protocol may come out there, and the native
// library can print what it likes.
func takeStdout() (*os.File, error) {
	fd, err := unix.Dup(unix.Stdout)
	if err != nil {
		return nil, fmt.Errorf("take the standard output: %w", err)
	}
	if err := unix.Dup2(unix.Stderr, unix.Stdout); err != nil {
		return nil, fmt.Errorf("take the standard output: %w", err)
	}
	return os.NewFile(uintptr(fd), "stdout"), nil
}
