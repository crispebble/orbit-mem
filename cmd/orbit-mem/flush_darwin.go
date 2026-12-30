package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// flushInput discards what was typed at the terminal f and not yet read. It does nothing for another file.
var flushInput = func(f *os.File) {
	const fread = 1 // <sys/file.h>의 FREAD: 입력 쪽
	_ = unix.IoctlSetPointerInt(int(f.Fd()), unix.TIOCFLUSH, fread)
}
