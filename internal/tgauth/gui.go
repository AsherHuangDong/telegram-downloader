// Package tgauth 提供 GUI 专用的 Telegram 认证适配层。
//
// 背景：tdl 的 app/login 全部基于 survey 终端交互（纯文本菜单 + 阻塞读 stdin），
// 无法在桌面 GUI 中复用。本包基于 gotd 的 auth.UserAuthenticator 接口重新实现，
// 把「需要用户输入」的时刻与后端逻辑解耦：
//
//	后端阻塞在 channel 上 → 前端通过 Wails Event 收到提示 → 用户在界面输入
//	→ 前端调用 IPC 把值送回 channel → 后端继续推进认证流程。
//
// 认证流程入口与 tdl 保持一致：
//
//	flow := auth.NewFlow(authenticator, auth.SendCodeOptions{})
//	err := client.Auth().IfNecessary(ctx, flow)
//
// 参考：tdl 源码 app/login/code.go:46-48。
package tgauth

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-faster/errors"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
)

// Authenticator 实现 gotd 的 auth.UserAuthenticator。
//
// 三个 channel 由调用方（GUI 应用层）注入，负责把前端的用户输入送进认证流。
// channel 为 nil 时对应步骤会立即返回明确错误，而不是死等。
// Stage 表示认证流程当前等待用户输入的种类。
type Stage string

const (
	// StageCode 等待验证码。
	StageCode Stage = "code"
	// StagePassword 等待两步验证密码。
	StagePassword Stage = "password"
)

// Authenticator 实现 gotd 的 auth.UserAuthenticator。
//
// 三个 channel 由调用方（GUI 应用层）注入，负责把前端的用户输入送进认证流程。
// channel 为 nil 时对应步骤会立即返回明确错误，而不是死等。
type Authenticator struct {
	// PhoneCh 传递手机号，建议带国家码，例如 "+8613800000000"。
	PhoneCh <-chan string
	// CodeCh 传递 Telegram 下发的登录验证码。
	CodeCh <-chan string
	// PasswordCh 传递开启了两步验证账号的二次验证密码。
	PasswordCh <-chan string

	// OnStage 在进入某个等待输入的阶段之前被调用。
	//
	// 用途：GUI 需要据此把界面切换到「输入验证码」或「输入密码」，
	// 并展示附加提示（例如验证码来自哪台已登录设备）。
	// 为 nil 时不影响认证流程本身。
	OnStage func(stage Stage, hint string)
}

// Compile-time 断言：确保本实现始终满足 gotd 的接口契约。
var _ auth.UserAuthenticator = (*Authenticator)(nil)

// Phone 返回用于登录的手机号。
func (a *Authenticator) Phone(ctx context.Context) (string, error) {
	return receive(ctx, a.PhoneCh, "phone number")
}

// Code 返回 Telegram 发送的登录验证码。
//
// sentCode 携带验证码上下文，GUI 应据此渲染提示文案：
//   - Type：本次验证码的来源类型（如 AppCode 表示来自另一台已登录设备）
//   - NextType：下一步可用的验证码类型
//   - Timeout：等待验证码的超时秒数
//
// 字段依据 gotd/td v0.140.0 源码 tg/tl_auth_sent_code_gen.go:38-63。
func (a *Authenticator) Code(ctx context.Context, sentCode *tg.AuthSentCode) (string, error) {
	hint := DescribeSentCode(sentCode)
	if a.OnStage != nil {
		a.OnStage(StageCode, hint)
	}
	return receive(ctx, a.CodeCh, "login code")
}

// Password 返回两步验证密码。
func (a *Authenticator) Password(ctx context.Context) (string, error) {
	if a.OnStage != nil {
		a.OnStage(StagePassword, "")
	}
	return receive(ctx, a.PasswordCh, "2FA password")
}

// DescribeSentCode 把验证码上下文转成一句人类可读的提示。
//
// 导出供上层复用，避免同一逻辑在两处维护。
//
// AuthSentCode.Type 是接口 tg.AuthSentCodeTypeClass（TL 层是 auth.sentCodeTypeApp /
// Sms / Call 三种构造），不是枚举，故用类型断言分派。
func DescribeSentCode(sentCode *tg.AuthSentCode) string {
	if sentCode == nil {
		return ""
	}

	var parts []string
	switch sentCode.Type.(type) {
	case *tg.AuthSentCodeTypeApp:
		parts = append(parts, "验证码已推送到你已登录的其他设备")
	case *tg.AuthSentCodeTypeSMS:
		parts = append(parts, "验证码已通过短信发送")
	case *tg.AuthSentCodeTypeCall:
		parts = append(parts, "验证码将通过电话呼叫告知")
	}
	if sentCode.Timeout > 0 {
		parts = append(parts, fmt.Sprintf("有效期 %d 秒", sentCode.Timeout))
	}

	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "，"
		}
		out += p
	}
	return out
}

// SignUp 不支持注册新账号。
//
// 与 tdl 行为一致（源码 app/login/code.go:65）：本应用只服务于已存在的账号，
// 注册流程不在产品范围内。
func (a *Authenticator) SignUp(ctx context.Context) (auth.UserInfo, error) {
	return auth.UserInfo{}, errors.New("tgauth: sign up is not supported")
}

// AcceptTermsOfService 要求用户先接受服务条款。
//
// 与 tdl 行为一致（源码 app/login/code.go:69-70）：返回 SignUpRequired，
// 让上层流程按「需要接受条款」处理。
func (a *Authenticator) AcceptTermsOfService(ctx context.Context, tos tg.HelpTermsOfService) error {
	return &auth.SignUpRequired{TermsOfService: tos}
}

// receive 从 channel 读取一项用户输入。
//
// 关键约束：
//   - 尊重 ctx 取消，避免认证流程卡死后无法退出；
//   - channel 未配置 / 已关闭 / 内容为空时立即返回明确错误；
//   - 去掉首尾空白，防止前端粘贴带空格导致认证失败。
func receive(ctx context.Context, ch <-chan string, what string) (string, error) {
	if ch == nil {
		return "", errors.Errorf("tgauth: %s channel is not configured", what)
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case v, ok := <-ch:
		if !ok {
			return "", errors.Errorf("tgauth: %s channel closed", what)
		}
		v = strings.TrimSpace(v)
		if v == "" {
			return "", errors.Errorf("tgauth: %s is empty", what)
		}
		return v, nil
	}
}
