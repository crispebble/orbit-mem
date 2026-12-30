package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// flushInput discards what was typed at the terminal f and not yet read. It does nothing for another file.
var flushInput = func(f *os.File) { _ = unix.IoctlSetInt(int(f.Fd()), unix.TCFLSH, unix.TCIFLUSH) }
