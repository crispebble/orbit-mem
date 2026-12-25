package pack

import "golang.org/x/sys/unix"

// memoryBytes is the memory of this computer.
func memoryBytes() (int64, error) {
	n, err := unix.SysctlUint64("hw.memsize")
	return int64(n), err
}
