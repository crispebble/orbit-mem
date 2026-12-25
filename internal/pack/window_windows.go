//go:build windows

package pack

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// noWindow starts the encoder without a console window: a fill runs in the background without a console of its own,
// and Windows would open one for the encoder.
func noWindow() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW, HideWindow: true}
}
