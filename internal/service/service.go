// Package service 是 Wails 服务层（控制器层）。
//
// 每个 Service 对应前端的一个功能域，方法即前端可调用的 IPC 接口。
// 服务层只做三件事：参数校验、调用领域层、把领域错误翻译成前端能懂的结构。
//
// 错误传递约定：领域层返回的 error 一律是 *apperr.Error，
// 服务层通过 apperr.CodeOf / MessageOf 提取出「错误码 + 中文提示」，
// 以统一的 Result 结构返回，前端不需要解析 Go 的错误字符串。
package service

import (
	"context"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// ErrorPayload 是返回给前端的错误结构。
type ErrorPayload struct {
	// Code 错误码，供前端分支处理。
	Code string `json:"code"`
	// Message 面向用户的中文提示。
	Message string `json:"message"`
}

// Failure 返回一个错误结果。
func Failure(err error) ErrorPayload {
	return ErrorPayload{
		Code:    string(apperr.CodeOf(err)),
		Message: apperr.MessageOf(err),
	}
}

// Failuref 返回一个带自定义文案的错误结果。
func Failuref(code apperr.Code, message string) ErrorPayload {
	return ErrorPayload{Code: string(code), Message: message}
}

// ensure 不为空断言，把内部错误转成规范化错误。
func ensure(err error) error {
	if err == nil {
		return nil
	}
	var appErr *apperr.Error
	if ok := asAppError(err, &appErr); ok {
		return err
	}
	return apperr.Wrap(apperr.CodeUnknown, err.Error(), err)
}

// asAppError 是 errors.As 的薄封装，避免在多个文件里重复写类型参数。
func asAppError(err error, target **apperr.Error) bool {
	for err != nil {
		if e, ok := err.(*apperr.Error); ok {
			*target = e
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// ctxBackground 返回一个后台上下文，用于不随请求结束而取消的长任务。
func ctxBackground() context.Context {
	return context.Background()
}
