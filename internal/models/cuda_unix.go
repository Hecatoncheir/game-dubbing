//go:build linux || darwin

package models

/*
#cgo linux LDFLAGS: -ldl
#include <stdlib.h>
#include <dlfcn.h>
*/
import "C"

import (
	"fmt"
	"path/filepath"
	"unsafe"
)

func libraryHandle(path string) unsafe.Pointer {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	return C.dlopen(name, C.RTLD_LAZY|C.RTLD_LOCAL)
}

func libraryAvailable(name string) bool {
	handle := libraryHandle(name)
	if handle == nil {
		return false
	}
	C.dlclose(handle)
	return true
}

// Библиотека должна оставаться загруженной, пока работают сессии CUDA.
func LoadCUDNN(root string) (func(), error) {
	handle := libraryHandle(cudnnLib)
	if handle == nil {
		handle = libraryHandle(filepath.Join(root, "runtime-cuda", cudnnLib))
	}
	if handle == nil {
		return nil, fmt.Errorf("%w: не удалось загрузить cuDNN 9 для CUDA 13", ErrDeviceUnavailable)
	}
	return func() { C.dlclose(handle) }, nil
}
