package ort

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

// golang.org/x/sys/windows에 같은 함수가 있지만 그 패키지는 net을 쓴다. 이 패키지를 쓰는 실행기에는 네트워크 코드가 없어야 한다.
var loadLibraryEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LoadLibraryExW")

// Flags of LoadLibraryEx: look for the libraries that the library needs in its own folder and in the
// folders of the system, not in the current folder.
const (
	searchLibraryFolder  = 0x100  // LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR
	searchDefaultFolders = 0x1000 // LOAD_LIBRARY_SEARCH_DEFAULT_DIRS
)

// loadLibrary loads the library at path and returns the address of its OrtGetApiBase.
func loadLibrary(path string) (uintptr, error) {
	wide, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	library, _, err := loadLibraryEx.Call(uintptr(unsafe.Pointer(wide)), 0, searchLibraryFolder|searchDefaultFolders)
	if library == 0 {
		return 0, err
	}
	return syscall.GetProcAddress(syscall.Handle(library), "OrtGetApiBase")
}

// nativePath holds path in the form that the library takes paths in, UTF-16 on Windows.
func nativePath(pin *runtime.Pinner, path string) (uintptr, error) {
	wide, err := syscall.UTF16FromString(path)
	if err != nil {
		return 0, fmt.Errorf("ort: %q: %w", path, err)
	}
	return hold(pin, &wide[0]), nil
}
