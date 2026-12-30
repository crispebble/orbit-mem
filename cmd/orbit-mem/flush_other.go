//go:build !darwin && !linux && !windows

package main

import "os"

// flushInput discards what was typed at the terminal f and not yet read. It does nothing for another file.
var flushInput = func(*os.File) {}
