package download

import (
	"os"
	"path/filepath"
)

// baseOf 返回路径的最后一段。
func baseOf(path string) string {
	return filepath.Base(path)
}

// writeFile 创建一个空文件。
func writeFile(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	return f.Close()
}
