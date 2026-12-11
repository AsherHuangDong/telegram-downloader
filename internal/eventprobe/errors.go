package eventprobe

import "errors"

// errAppNotReady 表示 application.Get() 返回 nil，
// 即服务方法在 Wails 应用实例创建之前被调用。这属于编程错误。
var errAppNotReady = errors.New("eventprobe: wails application is not initialised yet")
