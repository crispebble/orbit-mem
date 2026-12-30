package main

import (
	"bytes"
	"os"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// terminalPair is a new pseudo terminal: what is written to the first is typed at the second.
func terminalPair(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	keyboard, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("가상 터미널이 없다:", err)
	}
	t.Cleanup(func() { keyboard.Close() })
	var name [128]byte
	for req, arg := range map[uint]uintptr{unix.TIOCPTYGRANT: 0, unix.TIOCPTYUNLK: 0, unix.TIOCPTYGNAME: uintptr(unsafe.Pointer(&name[0]))} {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, keyboard.Fd(), uintptr(req), arg); errno != 0 {
			t.Fatal(errno)
		}
	}
	screen, err := os.OpenFile(string(name[:bytes.IndexByte(name[:], 0)]), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { screen.Close() })
	return keyboard, screen
}

func TestFlushInput_Enter를_누르지_않은_글자도_버린다(t *testing.T) {
	keyboard, screen := terminalPair(t)
	if _, err := keyboard.WriteString("1"); err != nil {
		t.Fatal(err)
	}
	// 되울림을 받으면 터미널이 그 글자를 받은 것이다
	if _, err := keyboard.Read(make([]byte, 8)); err != nil {
		t.Fatal(err)
	}
	flushInput(screen)
	if _, err := keyboard.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 8)
	n, err := screen.Read(b)
	if err != nil || string(b[:n]) != "\n" {
		t.Errorf("%q %v", b[:n], err)
	}
}
