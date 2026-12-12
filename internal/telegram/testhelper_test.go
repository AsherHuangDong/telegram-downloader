package telegram

import "os"

// writeFile 是测试里写临时文件的小工具。
func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o644)
}