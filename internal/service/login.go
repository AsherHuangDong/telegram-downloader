package service

import (
	"context"
	"time"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// LoginService 暴露登录相关能力给前端。
type LoginService struct {
	client *telegram.Client
	login  *telegram.LoginManager
}

// NewLoginService 创建登录服务。
func NewLoginService(client *telegram.Client, login *telegram.LoginManager) *LoginService {
	return &LoginService{client: client, login: login}
}

// Status 返回当前连接与登录状态。
func (s *LoginService) Status() telegram.Status {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = s.client.Connect(ctx)
	return s.client.Status(ctx)
}

// LoginState 返回登录流程状态。
func (s *LoginService) LoginState() telegram.LoginState {
	return s.login.State()
}

// DetectDesktop 返回本机 Telegram Desktop 数据目录候选列表。
func (s *LoginService) DetectDesktop() []string {
	return telegram.DetectDesktop()
}

// DesktopAccounts 读取指定 Telegram Desktop 目录中的账号列表。
func (s *LoginService) DesktopAccounts(dir string, passcode string) ([]telegram.DesktopAccount, *ErrorPayload) {
	accounts, err := telegram.ListDesktopAccounts(dir, passcode)
	if err != nil {
		return nil, ptr(Failure(err))
	}
	return accounts, nil
}

// ImportDesktop 导入 Telegram Desktop 会话。
func (s *LoginService) ImportDesktop(dir string, userID int64, passcode string) (telegram.LoginState, *ErrorPayload) {
	state, err := s.login.ImportDesktop(context.Background(), dir, userID, passcode)
	if err != nil {
		return telegram.LoginState{}, ptr(Failure(err))
	}
	return state, nil
}

// StartPhoneLogin 启动手机号验证码登录。
func (s *LoginService) StartPhoneLogin() *ErrorPayload {
	if err := s.login.StartPhoneLogin(context.Background()); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// SubmitPhone 提交手机号。
func (s *LoginService) SubmitPhone(phone string) *ErrorPayload {
	if err := s.login.SubmitPhone(phone); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// SubmitCode 提交验证码。
func (s *LoginService) SubmitCode(code string) *ErrorPayload {
	if err := s.login.SubmitCode(code); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// SubmitPassword 提交两步验证密码。
func (s *LoginService) SubmitPassword(password string) *ErrorPayload {
	if err := s.login.SubmitPassword(password); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// CancelLogin 取消登录流程。
func (s *LoginService) CancelLogin() {
	s.login.CancelLogin()
}

// Logout 断开连接并清除本地会话。
func (s *LoginService) Logout() *ErrorPayload {
	if err := s.login.Logout(context.Background()); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// ptr 返回指针，便于在 Wails 绑定里表达「可为 nil 的错误」。
func ptr[T any](v T) *T { return &v }

// 编译期断言：确保错误码常量没被误改。
var _ = apperr.CodeAuthFailed
