//go:build !windows

package pack

import "syscall"

func noWindow() *syscall.SysProcAttr { return nil }
