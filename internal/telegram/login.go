package telegram

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/go-faster/errors"
	"github.com/gotd/td/session"
	tdtdesktop "github.com/gotd/td/session/tdesktop"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"

	"github.com/iyear/tdl/core/storage"
	"github.com/iyear/tdl/core/storage/keygen"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/tgauth"
)

// LoginStage 表示登录流程当前所处的阶段。
type LoginStage string

const (
	// StageIdle 空闲，尚未开始登录。
	StageIdle LoginStage = "idle"
	// StagePhone 等待用户输入手机号。
	StagePhone LoginStage = "phone"
	// StageCode 等待用户输入验证码。
	StageCode LoginStage = "code"
	// StagePassword 等待用户输入两步验证密码。
	StagePassword LoginStage = "password"
	// StageSuccess 登录成功。
	StageSuccess LoginStage = "success"
	// StageFailed 登录失败。
	StageFailed LoginStage = "failed"
)

// LoginState 是登录状态快照，供前端渲染。
type LoginState struct {
	// Stage 当前阶段。
	Stage LoginStage `json:"stage"`
	// Message 面向用户的说明文案。
	Message string `json:"message"`
	// Hint 附加提示（如验证码来自哪台设备、超时时间）。
	Hint string `json:"hint"`
	// UserID 登录成功后的用户 ID。
	UserID int64 `json:"userId"`
	// Username 登录成功后的用户名。
	Username string `json:"username"`
}

// DesktopAccount 是从 Telegram Desktop 目录中解析出的一个账号。
type DesktopAccount struct {
	// UserID 是 Telegram 用户 ID。
	UserID int64 `json:"userId"`
	// MainDC 是该账号的主数据中心 ID。
	MainDC int `json:"mainDc"`
}

// loginSession 管理一次进行中的登录流程。
type loginSession struct {
	mu sync.Mutex

	stage      LoginStage
	hint       string
	phoneCh    chan string
	codeCh     chan string
	passwordCh chan string
	cancel     context.CancelFunc
	done       chan struct{}
}

func (s *loginSession) currentStage() LoginStage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stage
}

func (s *loginSession) setStage(stage LoginStage) {
	s.mu.Lock()
	s.stage = stage
	s.mu.Unlock()
}

// LoginManager 管理 Telegram 登录。
//
// 支持两种登录方式：
//   - Desktop Session 导入：读取本机 Telegram Desktop 的 tdata，直接导入已有会话，
//     无需验证码，最省事；
//   - 手机号 + 验证码 + 两步验证：标准流程。
type LoginManager struct {
	client *Client
	kv     storage.Storage

	mu      sync.RWMutex
	session *loginSession
	state   LoginState
}

// NewLoginManager 创建登录管理器。
func NewLoginManager(client *Client, kv storage.Storage) *LoginManager {
	return &LoginManager{
		client: client,
		kv:     kv,
		state:  LoginState{Stage: StageIdle},
	}
}

// State 返回当前登录状态。
func (m *LoginManager) State() LoginState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.state
}

func (m *LoginManager) setState(stage LoginStage, message, hint string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = LoginState{Stage: stage, Message: message, Hint: hint}
}

func (m *LoginManager) setSessionState(sess *loginSession, stage LoginStage, message, hint string) {
	sess.setStage(stage)
	m.setState(stage, message, hint)
}

func (m *LoginManager) setSuccess(userID int64, username string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = LoginState{
		Stage:    StageSuccess,
		Message:  "登录成功",
		UserID:   userID,
		Username: username,
	}
}

// DetectDesktop 探测本机 Telegram Desktop 数据目录，返回候选路径列表。
//
// 常见位置：
//   - %APPDATA%\Telegram Desktop\tdata
//   - %APPDATA%\Telegram Desktop UWP\tdata
//
// 返回的路径若不存在 tdata 子目录则被过滤掉。
func DetectDesktop() []string {
	candidates := make([]string, 0, 4)

	appData := os.Getenv("APPDATA")
	if appData != "" {
		candidates = append(candidates,
			filepath.Join(appData, "Telegram Desktop", "tdata"),
			filepath.Join(appData, "Telegram Desktop UWP", "tdata"),
		)
	}

	// macOS / Linux 下的常见位置，作为跨平台兜底。
	home, err := os.UserHomeDir()
	if err == nil {
		candidates = append(candidates,
			filepath.Join(home, "Library", "Application Support", "Telegram Desktop", "tdata"),
			filepath.Join(home, ".local", "share", "TelegramDesktop", "tdata"),
		)
	}

	found := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			found = append(found, c)
		}
	}
	return found
}

// ListDesktopAccounts 读取指定 Telegram Desktop 目录中的账号列表。
//
// passcode 是本地口令（若用户设置过）。传 nil 表示无口令。
func ListDesktopAccounts(dir string, passcode string) ([]DesktopAccount, error) {
	if dir == "" {
		return nil, apperr.New(apperr.CodeInvalidArgument, "请指定 Telegram Desktop 数据目录")
	}

	// 允许用户直接指向 Telegram Desktop 根目录或 tdata 目录。
	root := dir
	if filepath.Base(root) != "tdata" {
		root = filepath.Join(root, "tdata")
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return nil, apperr.New(apperr.CodeInvalidArgument,
			"目录不存在或不是有效的 Telegram Desktop 数据目录："+root)
	}

	var pass []byte
	if passcode != "" {
		pass = []byte(passcode)
	}

	accounts, err := tdtdesktop.Read(root, pass)
	if err != nil {
		// 口令错误是这个接口最常见的失败原因，单独提示更友好。
		if errors.Is(err, tdtdesktop.ErrKeyInfoDecrypt) {
			return nil, apperr.Wrap(apperr.CodeAuthFailed, "Telegram Desktop 本地口令不正确", err)
		}
		return nil, apperr.Wrap(apperr.CodeAuthFailed, "读取 Telegram Desktop 会话失败："+err.Error(), err)
	}

	res := make([]DesktopAccount, 0, len(accounts))
	for _, acc := range accounts {
		res = append(res, DesktopAccount{
			UserID: int64(acc.Authorization.UserID),
			MainDC: acc.Authorization.MainDC,
		})
	}
	sort.Slice(res, func(i, j int) bool { return res[i].UserID < res[j].UserID })

	if len(res) == 0 {
		return nil, apperr.New(apperr.CodeNotFound, "该 Telegram Desktop 目录中没有找到账号")
	}
	return res, nil
}

// ImportDesktop 从 Telegram Desktop 导入会话。
//
// dir 是 Telegram Desktop 数据目录，userID 是要导入的账号 ID，passcode 是本地口令。
//
// 导入后立即用该会话连接 Telegram，验证 session 确实可用——
// 「导入成功」必须意味着真的能连上，而不是仅仅写文件成功。
func (m *LoginManager) ImportDesktop(ctx context.Context, dir string, userID int64, passcode string) (LoginState, error) {
	m.mu.Lock()
	if m.session != nil {
		m.mu.Unlock()
		return LoginState{}, apperr.New(apperr.CodeBusy, "已有登录流程正在进行中")
	}
	m.mu.Unlock()

	root := dir
	if filepath.Base(root) != "tdata" {
		root = filepath.Join(root, "tdata")
	}

	var pass []byte
	if passcode != "" {
		pass = []byte(passcode)
	}

	accounts, err := tdtdesktop.Read(root, pass)
	if err != nil {
		if errors.Is(err, tdtdesktop.ErrKeyInfoDecrypt) {
			return LoginState{}, apperr.Wrap(apperr.CodeAuthFailed, "Telegram Desktop 本地口令不正确", err)
		}
		return LoginState{}, apperr.Wrap(apperr.CodeAuthFailed, "读取 Telegram Desktop 会话失败："+err.Error(), err)
	}

	var target *tdtdesktop.Account
	for i := range accounts {
		if int64(accounts[i].Authorization.UserID) == userID {
			target = &accounts[i]
			break
		}
	}
	if target == nil {
		return LoginState{}, apperr.New(apperr.CodeNotFound,
			"在 Telegram Desktop 中未找到用户 ID 为 "+strconv.FormatInt(userID, 10)+" 的账号")
	}

	// The app may have started a connection with an older or empty session.
	// Drop that client before replacing the stored session so Connect reloads it.
	m.client.Disconnect()

	data, err := session.TDesktopSession(*target)
	if err != nil {
		return LoginState{}, apperr.Wrap(apperr.CodeAuthFailed, "转换 Telegram Desktop 会话失败", err)
	}

	// 写入 session 存储。login=true 表示覆盖写入新会话。
	loader := &session.Loader{Storage: storage.NewSession(m.kv, true)}
	if err = loader.Save(ctx, data); err != nil {
		return LoginState{}, apperr.Wrap(apperr.CodeStorage, "保存会话到本地存储失败", err)
	}

	// 用导入的会话实际连接一次，确认可用。
	if err = m.client.Connect(ctx); err != nil {
		return LoginState{}, err
	}
	status, err := m.client.client.Auth().Status(ctx)
	if err != nil {
		return LoginState{}, apperr.Wrap(apperr.CodeNetwork, "验证导入的会话失败", err)
	}
	if !status.Authorized {
		return LoginState{}, apperr.New(apperr.CodeAuthFailed, "导入的会话未通过鉴权，请确认账号正确")
	}

	self, err := m.client.Self(ctx)
	if err != nil {
		return LoginState{}, err
	}

	m.setSuccess(self.ID, self.Username)
	return m.State(), nil
}

// StartPhoneLogin 启动手机号验证码登录流程。
//
// 流程分为多个阶段，通过 SubmitPhone / SubmitCode / SubmitPassword 推进。
// 每个方法都是幂等的：重复提交只会覆盖待处理的值，不会启动第二个流程。
func (m *LoginManager) StartPhoneLogin(ctx context.Context) error {
	loginCtx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	if m.session != nil {
		m.mu.Unlock()
		cancel()
		return apperr.New(apperr.CodeBusy, "已有登录流程正在进行中")
	}

	sess := &loginSession{
		stage:      StagePhone,
		phoneCh:    make(chan string, 1),
		codeCh:     make(chan string, 1),
		passwordCh: make(chan string, 1),
		cancel:     cancel,
		done:       make(chan struct{}),
	}
	m.session = sess
	m.mu.Unlock()

	m.setState(StagePhone, "请输入手机号（含国家区号，如 +8613800000000）", "")

	// 登录上下文独立于调用方 ctx：一次登录可能跨越多次前端交互。
	go m.runPhoneLogin(loginCtx, sess)

	return nil
}

// SubmitPhone 提交手机号。
func (m *LoginManager) SubmitPhone(phone string) error {
	m.mu.RLock()
	sess := m.session
	m.mu.RUnlock()

	if sess == nil {
		return apperr.New(apperr.CodeInvalidArgument, "没有正在进行的登录流程")
	}
	if sess.currentStage() != StagePhone {
		return apperr.New(apperr.CodeInvalidArgument, "当前阶段不接受手机号")
	}

	select {
	case sess.phoneCh <- phone:
		return nil
	case <-sess.done:
		return apperr.New(apperr.CodeInvalidArgument, "登录流程已结束")
	case <-time.After(5 * time.Second):
		return apperr.New(apperr.CodeBusy, "提交手机号超时，请重试")
	}
}

// SubmitCode 提交验证码。
func (m *LoginManager) SubmitCode(code string) error {
	m.mu.RLock()
	sess := m.session
	m.mu.RUnlock()

	if sess == nil {
		return apperr.New(apperr.CodeInvalidArgument, "没有正在进行的登录流程")
	}
	if sess.currentStage() != StageCode {
		return apperr.New(apperr.CodeInvalidArgument, "当前阶段不接受验证码")
	}

	select {
	case sess.codeCh <- code:
		return nil
	case <-sess.done:
		return apperr.New(apperr.CodeInvalidArgument, "登录流程已结束")
	case <-time.After(5 * time.Second):
		return apperr.New(apperr.CodeBusy, "提交验证码超时，请重试")
	}
}

// SubmitPassword 提交两步验证密码。
func (m *LoginManager) SubmitPassword(password string) error {
	m.mu.RLock()
	sess := m.session
	m.mu.RUnlock()

	if sess == nil {
		return apperr.New(apperr.CodeInvalidArgument, "没有正在进行的登录流程")
	}
	if sess.currentStage() != StagePassword {
		return apperr.New(apperr.CodeInvalidArgument, "当前阶段不接受密码")
	}

	select {
	case sess.passwordCh <- password:
		return nil
	case <-sess.done:
		return apperr.New(apperr.CodeInvalidArgument, "登录流程已结束")
	case <-time.After(5 * time.Second):
		return apperr.New(apperr.CodeBusy, "提交密码超时，请重试")
	}
}

// CancelLogin 取消当前登录流程。
func (m *LoginManager) CancelLogin() {
	m.mu.Lock()
	sess := m.session
	m.session = nil
	m.mu.Unlock()

	if sess != nil && sess.cancel != nil {
		sess.setStage(StageIdle)
		sess.cancel()
	}
	m.setState(StageIdle, "登录已取消", "")
}

// Logout 断开连接并清除本地会话。
//
// 清除会话是「下次启动需重新登录」的确定行为，
// 不能只断开连接——否则下次启动又会自动用旧会话连上，用户会以为没退出。
func (m *LoginManager) Logout(ctx context.Context) error {
	// 先取消进行中的登录流程。
	m.CancelLogin()

	// 删除 session 与 app 标记。
	// key 与 tdl 一致：core/storage/keygen.New("session")、keygen.New("app")。
	if err := m.kv.Delete(ctx, keygen.New("session")); err != nil {
		return apperr.Wrap(apperr.CodeStorage, "清除本地会话失败", err)
	}
	if err := m.kv.Delete(ctx, keygen.New("app")); err != nil {
		return apperr.Wrap(apperr.CodeStorage, "清除本地会话失败", err)
	}

	m.client.Disconnect()
	m.setState(StageIdle, "已退出登录", "")
	return nil
}

// runPhoneLogin 在后台执行完整的手机号登录流程。
func (m *LoginManager) runPhoneLogin(ctx context.Context, sess *loginSession) {
	defer func() {
		m.mu.Lock()
		if m.session == sess {
			m.session = nil
		}
		m.mu.Unlock()
		close(sess.done)
	}()

	// 确保连接可用。
	if err := m.client.Connect(ctx); err != nil {
		m.setSessionState(sess, StageFailed, "连接失败："+apperr.MessageOf(err), "")
		return
	}

	// 认证器在需要输入时阻塞等待 channel 值。
	authenticator := &tgauth.Authenticator{
		PhoneCh:    sess.phoneCh,
		CodeCh:     sess.codeCh,
		PasswordCh: sess.passwordCh,
	}

	// 用钩子感知阶段切换：tgauth.Authenticator 在等待每个输入前调用对应钩子。
	authenticator.OnStage = func(stage tgauth.Stage, hint string) {
		switch stage {
		case tgauth.StageCode:
			m.setSessionState(sess, StageCode, "请输入 Telegram 验证码", hint)
		case tgauth.StagePassword:
			m.setSessionState(sess, StagePassword, "请输入两步验证密码", hint)
		}
	}

	flow := auth.NewFlow(authenticator, auth.SendCodeOptions{})
	if err := m.client.client.Auth().IfNecessary(ctx, flow); err != nil {
		if ctx.Err() != nil {
			m.setSessionState(sess, StageIdle, "登录已取消", "")
			return
		}
		m.setSessionState(sess, StageFailed, "登录失败："+apperr.MessageOf(err), "")
		return
	}

	self, err := m.client.Self(ctx)
	if err != nil {
		m.setSessionState(sess, StageFailed, "登录后获取用户信息失败："+apperr.MessageOf(err), "")
		return
	}

	sess.setStage(StageSuccess)
	m.setSuccess(self.ID, self.Username)
}

// LoginPrompt 是等待用户输入时的提示信息。
//
// 保留此类型是为了让前端能拿到明确的文案与附加提示（如验证码来自哪台设备）。
type LoginPrompt struct {
	// Stage 当前阶段。
	Stage LoginStage `json:"stage"`
	// Hint 附加提示。
	Hint string `json:"hint"`
}

// FormatHint 把 tg.AuthSentCode 的上下文格式化为人类可读的提示。
//
// 实际文案由 tgauth.describeSentCode 生成（同一份逻辑，避免两处维护）。
func FormatHint(sentCode *tg.AuthSentCode) string {
	return tgauth.DescribeSentCode(sentCode)
}
