package main

import (
	"fmt"
	"os"
	"syscall"
)

// golang.org/x/sys/windows에 같은 함수가 있지만 그 패키지는 net을 쓰고, 이 프로그램에는 네트워크 코드가 없어야 한다.
var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	setPriorityClass = kernel32.NewProc("SetPriorityClass")
	setStdHandle     = kernel32.NewProc("SetStdHandle")
)

const belowNormal = 0x4000 // BELOW_NORMAL_PRIORITY_CLASS

// lowerPriority lowers the priority of the program: work in the background gives way to what the
// user does. It does nothing when the system refuses.
func lowerPriority() {
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		return
	}
	_, _, _ = setPriorityClass.Call(uintptr(self), belowNormal)
}

// takeStdout returns the standard output and leads everything that is written to it in another way to
// the standard error output: only the lines of the protocol may come out there, and the native
// library can print what it likes. It must be called before that library is loaded, whose C runtime
// asks for the standard output once.
func takeStdout() (*os.File, error) {
	out := os.Stdout
	which := syscall.STD_OUTPUT_HANDLE // 음수라 변수를 거쳐야 uintptr가 된다
	if ok, _, err := setStdHandle.Call(uintptr(which), os.Stderr.Fd()); ok == 0 {
		return nil, fmt.Errorf("take the standard output: %w", err)
	}
	return out, nil
}
