//go:build !windows

package ort

import (
	"runtime"

	"github.com/ebitengine/purego"
)

// loadLibrary loads the library at path and returns the address of its OrtGetApiBase.
func loadLibrary(path string) (uintptr, error) {
	// 까닭은 실패한 그 스레드에만 남는다.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	library, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return 0, err
	}
	return purego.Dlsym(library, "OrtGetApiBase")
}

// nativePath holds path in the form that the library takes paths in.
func nativePath(pin *runtime.Pinner, path string) (uintptr, error) {
	return cString(pin, path)
}
