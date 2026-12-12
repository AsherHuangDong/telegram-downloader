package apperr

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

// floodWaitRe 匹配 Telegram 的限流错误，例如 FLOOD_WAIT_30。
var floodWaitRe = regexp.MustCompile(`FLOOD_WAIT_(\d+)`)

// classifyRule 是「一句话 + 一条匹配条件」的规则。
//
// 匹配优先用 errors.Is（对 context / os 错误稳定），
// 其次用子串（Telegram 的 RPC 错误只有字符串，没有类型）。
type classifyRule struct {
	code    Code
	message string
	is      error
	substrs []string
}

var classifyRules = []classifyRule{
	{code: CodeCanceled, message: "操作已取消", is: context.Canceled},
	{code: CodeNetwork, message: "操作超时，请稍后重试", is: context.DeadlineExceeded},
	{
		code:    CodeIO,
		message: "磁盘空间不足，请清理后重试",
		substrs: []string{"no space left", "not enough space", "disk full", "磁盘空间不足"},
	},
	{
		code:    CodeIO,
		message: "没有写入权限，请更换下载目录",
		substrs: []string{"permission denied", "access is denied", "拒绝访问"},
	},
	{
		code:    CodeNotLoggedIn,
		message: "登录状态已失效，请重新登录",
		substrs: []string{"AUTH_KEY_UNREGISTERED", "SESSION_REVOKED", "USER_DEACTIVATED", "AUTH_KEY_DUPLICATED"},
	},
	{
		code:    CodeInvalidArgument,
		message: "分片请求被服务端拒绝，请重试",
		substrs: []string{"LIMIT_INVALID", "OFFSET_INVALID"},
	},
	{
		code:    CodeNetwork,
		message: "文件下载引用已过期，已尝试重新获取",
		substrs: []string{"FILE_REFERENCE_EXPIRED", "FILE_REFERENCE_INVALID"},
	},
	{
		code:    CodeNetwork,
		message: "网络连接异常，请检查网络后重试",
		substrs: []string{
			"connection reset", "connection refused", "broken pipe",
			"no such host", "i/o timeout", "TLS handshake", "EOF",
			"connection timed out", "network is unreachable",
		},
	},
}

// Classify 把底层错误翻译成面向用户的错误。
//
// 已经是 *Error 的错误原样返回；未识别的错误返回 CodeUnknown 与原始文本，
// 由调用方决定是否展示。
func Classify(err error) *Error {
	if err == nil {
		return nil
	}
	var appErr *Error
	if errors.As(err, &appErr) {
		return appErr
	}

	// 限流单独处理：需要把秒数带回给用户。
	if m := floodWaitRe.FindStringSubmatch(err.Error()); m != nil {
		return Wrap(CodeNetwork, "Telegram 限流，请等待 "+m[1]+" 秒后重试", err)
	}

	msg := err.Error()
	lower := strings.ToLower(msg)
	for _, rule := range classifyRules {
		if rule.is != nil && errors.Is(err, rule.is) {
			return Wrap(rule.code, rule.message, err)
		}
		for _, sub := range rule.substrs {
			if strings.Contains(lower, strings.ToLower(sub)) {
				return Wrap(rule.code, rule.message, err)
			}
		}
	}
	return Wrap(CodeUnknown, msg, err)
}
