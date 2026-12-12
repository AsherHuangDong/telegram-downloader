//go:build !windows

package download

import "syscall"

// diskFree 返回路径所在卷的可用字节数与是否取到。
//
// 非 Windows 平台用 statfs 估算；取不到时返回 (0, false)，调用方跳过预检。
func diskFree(path string) (int64, bool) {
	if path == "" {
		return 0, false
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, false
	}
	return int64(st.Bavail) * int64(st.Bsize), true
}
