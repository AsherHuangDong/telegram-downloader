//go:build windows

package download

import (
	"syscall"
	"unsafe"
)

var (
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	getDiskFreeSpaceExW = kernel32.NewProc("GetDiskFreeSpaceExW")
)

// diskFree 返回路径所在卷的可用字节数与是否取到。
//
// 取不到时返回 (0, false)，调用方据此跳过预检，避免因为环境问题误拦下载。
func diskFree(path string) (int64, bool) {
	if path == "" {
		return 0, false
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, false
	}

	var freeToCaller, total, freeAll uint64
	r1, _, _ := getDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeToCaller)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&freeAll)),
	)
	if r1 == 0 {
		return 0, false
	}
	return int64(freeToCaller), true
}
