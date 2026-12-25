package pack

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// freeBytes is the space a file in the folder dir can take.
func freeBytes(dir string) (int64, error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var free uint64
	err = windows.GetDiskFreeSpaceEx(p, &free, nil, nil)
	return int64(free), err
}

var globalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

// memoryBytes is the memory of this computer, without what the hardware keeps for itself.
func memoryBytes() (int64, error) {
	// MEMORYSTATUSEX
	st := struct {
		length, load                                                   uint32
		total, avail, totalPage, availPage, totalVirtual, availVirtual uint64
		availExtendedVirtual                                           uint64
	}{}
	st.length = uint32(unsafe.Sizeof(st))
	if ok, _, err := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&st))); ok == 0 {
		return 0, err
	}
	return int64(st.total), nil
}
