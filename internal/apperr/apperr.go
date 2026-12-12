// Package apperr 定义跨层传递的类型化错误。
//
// 桌面端虽然没有 HTTP 状态码，但前端仍需要区分「该怎么提示用户」：
// 是让它重试、是提示去设置下载目录、还是弹验证码输入框。
//
// 因此这里用「错误码 + 中文提示」的方式规范化错误，前端按 code 分支处理，
// message 只用于兜底展示，绝不把 Go 的堆栈或内部细节暴露给用户。
package apperr

import (
	"errors"
	"fmt"
)

// Code 是错误码。前端按此做分支处理。
type Code string

const (
	// CodeUnknown 未分类错误。
	CodeUnknown Code = "unknown"
	// CodeNotLoggedIn 未登录 / session 失效。
	CodeNotLoggedIn Code = "not_logged_in"
	// CodeAuthFailed 登录流程失败（验证码错误、密码错误等）。
	CodeAuthFailed Code = "auth_failed"
	// CodeAuthCancelled 用户主动取消登录。
	CodeAuthCancelled Code = "auth_cancelled"
	// CodeNetwork 网络或 Telegram 服务端错误。
	CodeNetwork Code = "network"
	// CodeNotFound 目标不存在（聊天、消息、任务）。
	CodeNotFound Code = "not_found"
	// CodeInvalidArgument 入参非法。
	CodeInvalidArgument Code = "invalid_argument"
	// CodeIO 文件读写失败。
	CodeIO Code = "io"
	// CodeBusy 操作正在进行中（例如登录流程尚未结束又发起登录）。
	CodeBusy Code = "busy"
	// CodeCanceled 操作被取消。
	CodeCanceled Code = "canceled"
	// CodeStorage 本地存储（session / 数据库）失败。
	CodeStorage Code = "storage"
)

// Error 是带错误码的应用错误。
type Error struct {
	// Code 供前端分支处理。
	Code Code
	// Message 面向用户的中文提示。
	Message string
	// cause 内部错误，仅用于 Go 侧日志与 Unwrap，不返回给前端。
	cause error
}

// Error 实现 error 接口。
func (e *Error) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Unwrap 返回底层错误，供 errors.Is / errors.As 使用。
func (e *Error) Unwrap() error { return e.cause }

// New 创建一个带错误码的错误。
func New(code Code, message string) *Error {
	return &Error{Code: code, Message: message}
}

// Wrap 创建一个带错误码的错误并包装底层原因。
//
// 底层原因只进入日志，不会传给前端；前端拿到的是 message。
func Wrap(code Code, message string, cause error) *Error {
	return &Error{Code: code, Message: message, cause: cause}
}

// CodeOf 提取错误码，非应用错误一律返回 CodeUnknown。
func CodeOf(err error) Code {
	if err == nil {
		return ""
	}
	var appErr *Error
	if errors.As(err, &appErr) {
		return appErr.Code
	}
	return CodeUnknown
}

// MessageOf 提取面向用户的中文提示。
//
// 已知的底层错误（取消、超时、磁盘满、限流、网络断开等）会被翻译成人话；
// 仍然无法识别的错误才附带「未知错误」前缀，避免把 Go 内部错误当成权威提示。
func MessageOf(err error) string {
	if err == nil {
		return ""
	}
	classified := Classify(err)
	if classified.Code != CodeUnknown {
		return classified.Message
	}
	var appErr *Error
	if errors.As(err, &appErr) {
		return appErr.Message
	}
	return "发生未知错误：" + err.Error()
}
