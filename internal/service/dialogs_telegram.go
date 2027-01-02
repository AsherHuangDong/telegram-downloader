package service

// dialogs_telegram.go 负责「点开一条 t.me 链接 → 在 Telegram 客户端里跳到那条消息」。
//
// 为什么不让它走浏览器（真机反馈，2027-01-02）：资源发现页的线索卡里全是一串
// t.me 链接，点开却在浏览器里打开网页版预览——用户要的是「跳到那个频道/那条消息」
// 接着看、接着下，而不是网页。
//
// 做法：把 t.me 链接翻成 Telegram 自己的深链协议（tg://），交给系统协议处理器。
// 公开频道用 tg://resolve?domain=<name>&post=<id>，私有频道用
// tg://privatepost?channel=<internal>&post=<id>；两者都被官方客户端支持。
// 唤起失败（多半是没装 Telegram 客户端）时退回浏览器并把原因报给界面，
// 不静默假装跳过去了。

import (
	"net/url"
	"runtime"
	"strings"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// OpenTelegram 把一条 Telegram 消息链接在 Telegram 客户端里打开。
func (s *DialogService) OpenTelegram(raw string) *ErrorPayload {
	link := strings.TrimSpace(raw)
	if link == "" {
		return ptr(Failuref(apperr.CodeInvalidArgument, "链接不能为空"))
	}

	deep, web, err := telegramDeepLink(link)
	if err != nil {
		return ptr(Failuref(apperr.CodeInvalidArgument, err.Error()))
	}

	if deep != "" {
		if terr := launchProtocol(deep); terr == nil {
			return nil
		} else if web == "" {
			return ptr(Failuref(apperr.CodeIO, "唤起 Telegram 失败（可能未安装客户端）："+terr.Error()))
		}
	}

	// 没装 Telegram（或协议没注册）时退回浏览器，但把原因说清楚，
	// 免得用户以为「跳转成功」。
	if berr := launch(web); berr != nil {
		return ptr(Failuref(apperr.CodeIO, "打开链接失败："+berr.Error()))
	}
	return ptr(Failuref(apperr.CodeIO,
		"没能唤起 Telegram 客户端（可能未安装），已改用浏览器打开"))
}

// telegramDeepLink 把 t.me 链接翻成 tg:// 深链与 https 兜底链接。
//
// 返回：deep 深链（可为空表示这条链接不是消息/频道链接）、web 兜底用的 https 链接。
func telegramDeepLink(raw string) (deep, web string, err error) {
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "tg://") {
		return raw, "", nil
	}

	// 统一成 https://t.me/... 再解析，省得手写一堆前缀分支。
	normalized := raw
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		normalized = "https://" + strings.TrimPrefix(raw, "//")
	}
	u, perr := url.Parse(normalized)
	if perr != nil {
		return "", "", errInvalidLink(raw, perr)
	}
	host := strings.ToLower(u.Host)
	switch host {
	case "t.me", "telegram.me", "www.t.me", "www.telegram.me":
	default:
		return "", "", errInvalidLink(raw, nil)
	}

	parts := splitPath(u.Path)
	web = "https://t.me" + u.Path
	if u.RawQuery != "" {
		web += "?" + u.RawQuery
	}
	if len(parts) == 0 {
		return "", "", errInvalidLink(raw, nil)
	}

	// t.me/c/<internal>/<msg>
	if strings.EqualFold(parts[0], "c") {
		if len(parts) < 3 {
			return "", web, nil
		}
		return "tg://privatepost?channel=" + parts[1] + "&post=" + parts[2], web, nil
	}
	// /s/<name>/<msg> 是网页预览形态，语义与公开链接一致。
	if strings.EqualFold(parts[0], "s") && len(parts) >= 2 {
		parts = parts[1:]
	}
	// invite 链接（+hash）无法转深链，交给网页/客户端自行处理。
	if strings.HasPrefix(parts[0], "+") || strings.HasPrefix(parts[0], "joinchat") {
		return "", web, nil
	}

	domain := parts[0]
	post := ""
	// t.me/<name>/<msg> 或 t.me/<name>/<thread>/<msg>：深链只认最后一个数字，话题 ID 由客户端自己接。
	if len(parts) >= 2 {
		if id := lastNumeric(parts[1:]); id != "" {
			post = id
		}
	}
	deep = "tg://resolve?domain=" + url.QueryEscape(domain)
	if post != "" {
		deep += "&post=" + post
	}
	return deep, web, nil
}

// splitPath 把 URL path 切成非空段。
func splitPath(p string) []string {
	raw := strings.Split(strings.Trim(p, "/"), "/")
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// lastNumeric 取最后一个纯数字段（消息 ID）。
func lastNumeric(parts []string) string {
	for i := len(parts) - 1; i >= 0; i-- {
		s := parts[i]
		if s == "" {
			continue
		}
		ok := true
		for _, r := range s {
			if r < '0' || r > '9' {
				ok = false
				break
			}
		}
		if ok {
			return s
		}
	}
	return ""
}

// errInvalidLink 统一「这不是可跳转的 Telegram 链接」的错误。
func errInvalidLink(raw string, cause error) error {
	msg := "不是可跳转的 Telegram 链接：" + raw
	if cause != nil {
		msg += "（" + cause.Error() + "）"
	}
	return &linkError{msg: msg}
}

type linkError struct{ msg string }

func (e *linkError) Error() string { return e.msg }

// launchProtocol 用系统协议处理器打开一个自定义 scheme（tg://）。
func launchProtocol(target string) error {
	switch runtime.GOOS {
	case "windows":
		// rundll32 会走注册表里的协议处理器；explorer 对自定义 scheme 不可靠。
		return launchRaw("rundll32", "url.dll,FileProtocolHandler", target)
	case "darwin":
		return launchRaw("open", target)
	default:
		return launchRaw("xdg-open", target)
	}
}
