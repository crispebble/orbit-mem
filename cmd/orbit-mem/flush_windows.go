package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// flushInput discards what was typed at the terminal f and not yet read. It does nothing for another file.
var flushInput = func(f *os.File) { _ = windows.FlushConsoleInputBuffer(windows.Handle(f.Fd())) }
