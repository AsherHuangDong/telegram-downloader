package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gotd/td/tg"

	"github.com/iyear/tdl/core/tmedia"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// 导出区间类型，取值与 tdl 的 -T/--type 一致。
const (
	// ExportTypeTime 按时间戳区间导出。
	ExportTypeTime = "time"
	// ExportTypeID 按消息 ID 区间导出。
	ExportTypeID = "id"
	// ExportTypeLast 导出最近 N 条。
	ExportTypeLast = "last"
)

// ExportOptions 是消息导出参数，字段与 tdl chat export 一一对应。
type ExportOptions struct {
	// Type 区间类型：time / id / last。
	Type string `json:"type"`
	// ChatID 会话 ID（0 表示收藏夹）。
	ChatID int64 `json:"chatId"`
	// Thread 话题 ID / 频道帖 ID（tdl 的 --topic 与 --reply 共用一个字段）。
	Thread int `json:"thread"`
	// Input 区间参数：time/id 是两个整数，last 是一个整数。
	Input []int `json:"input"`
	// Filter 过滤表达式，空或 "true" 表示全匹配。
	Filter string `json:"filter"`
	// Output 输出文件路径。
	Output string `json:"output"`
	// WithContent 是否导出文本与时间。
	WithContent bool `json:"withContent"`
	// Raw 是否导出 MTProto 原始结构。
	Raw bool `json:"raw"`
	// All 是否包含非媒体消息（仍受 filter 与区间约束）。
	All bool `json:"all"`
}

// ExportMessage 是导出文件里的一条消息。
//
// 结构对齐 tdl 的导出格式，保证导出的 JSON 能直接喂给
// `tdl download -f`（以及本应用的「从 JSON 下载」）。
type ExportMessage struct {
	ID   int    `json:"id"`
	Type string `json:"type"`
	File string `json:"file,omitempty"`
	Date int64  `json:"date,omitempty"`
	Text string `json:"text,omitempty"`
	Raw  any    `json:"raw,omitempty"`
}

// ExportFile 是导出文件的根结构。
type ExportFile struct {
	// ID 会话 ID（tdl 用这个字段定位下载来源）。
	ID int64 `json:"id"`
	// ChatName 会话名称（tdl 不读，给人看）。
	ChatName string `json:"chat_name,omitempty"`
	// ExportedAt 导出时间（tdl 不读，给人看）。
	ExportedAt int64 `json:"exported_at,omitempty"`
	// Count 实际导出条数。
	Count int `json:"count"`
	// Messages 消息列表（按时间倒序，与聊天一致）。
	Messages []ExportMessage `json:"messages"`
}

// ExportResult 是导出结果。
type ExportResult struct {
	// Path 导出文件路径。
	Path string `json:"path"`
	// Count 导出的消息条数。
	Count int `json:"count"`
}

// 导出时的翻页上限，防止异常账号无限翻页。
const exportMaxPages = 5000

// ExportMessages 导出会话消息为 JSON。
func (c *Client) ExportMessages(ctx context.Context, opts ExportOptions) (ExportResult, error) {
	if c.API() == nil {
		return ExportResult{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	exportType := strings.ToLower(strings.TrimSpace(opts.Type))
	switch exportType {
	case "":
		exportType = ExportTypeLast
		opts.Input = []int{1000}
	case ExportTypeTime, ExportTypeID:
		switch len(opts.Input) {
		case 0:
			opts.Input = []int{0, 1 << 30}
		case 1:
			opts.Input = append(opts.Input, 1<<30)
		}
		if len(opts.Input) != 2 {
			return ExportResult{}, apperr.New(apperr.CodeInvalidArgument,
				"区间类型 "+exportType+" 需要两个整数（起始, 结束）")
		}
		if opts.Input[0] > opts.Input[1] {
			opts.Input[0], opts.Input[1] = opts.Input[1], opts.Input[0]
		}
	case ExportTypeLast:
		if len(opts.Input) != 1 || opts.Input[0] <= 0 {
			return ExportResult{}, apperr.New(apperr.CodeInvalidArgument,
				"last 类型需要一个正整数（导出最近多少条）")
		}
	default:
		return ExportResult{}, apperr.New(apperr.CodeInvalidArgument, "未知的导出类型："+opts.Type)
	}

	filter, err := CompileFilter(opts.Filter)
	if err != nil {
		return ExportResult{}, apperr.New(apperr.CodeInvalidArgument, err.Error())
	}

	manager := c.Peers(ctx)
	if manager == nil {
		return ExportResult{}, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	var inputPeer tg.InputPeerClass
	chatName := "收藏夹"
	if opts.ChatID == 0 {
		self, selfErr := manager.Self(ctx)
		if selfErr != nil {
			return ExportResult{}, apperr.Wrap(apperr.CodeNotFound, "无法定位收藏夹", selfErr)
		}
		inputPeer = self.InputPeer()
		chatName = self.VisibleName()
	} else {
		peer, peerErr := resolvePeer(ctx, manager, opts.ChatID)
		if peerErr != nil {
			return ExportResult{}, peerErr
		}
		inputPeer = peer
		if view, viewErr := manager.FromInputPeer(ctx, inputPeer); viewErr == nil {
			chatName = view.VisibleName()
		}
	}

	out := ExportFile{
		ID:         opts.ChatID,
		ChatName:   chatName,
		ExportedAt: time.Now().Unix(),
		Messages:   make([]ExportMessage, 0, 256),
	}
	if out.ID == 0 {
		if self, selfErr := manager.Self(ctx); selfErr == nil {
			out.ID = self.ID()
		}
	}

	offsetID := 0
	for page := 0; page < exportMaxPages; page++ {
		if ctx.Err() != nil {
			return ExportResult{}, ctx.Err()
		}

		raw, err := c.fetchHistoryPage(ctx, inputPeer, opts.Thread, offsetID, 100)
		if err != nil {
			if len(out.Messages) > 0 {
				break
			}
			return ExportResult{}, err
		}
		if len(raw) == 0 {
			break
		}

		stop := false
		oldest := 0
		for _, item := range raw {
			m, ok := item.(*tg.Message)
			if !ok {
				continue
			}
			if oldest == 0 || m.ID < oldest {
				oldest = m.ID
			}

			switch exportType {
			case ExportTypeTime:
				if m.Date < opts.Input[0] {
					stop = true
					continue
				}
				if m.Date > opts.Input[1] {
					continue
				}
			case ExportTypeID:
				if m.ID < opts.Input[0] {
					stop = true
					continue
				}
				if m.ID > opts.Input[1] {
					continue
				}
			case ExportTypeLast:
				if len(out.Messages) >= opts.Input[0] {
					stop = true
					continue
				}
			}

			media, hasMedia := tmedia.ExtractMedia(rawMediaOf(m))
			if !hasMedia && !opts.All {
				continue
			}

			env := FilterEnv{ID: m.ID, Date: m.Date, Message: m.Message}
			if hasMedia {
				env.MediaName = media.Name
				env.MediaSize = media.Size
				env.MediaDC = media.DC
			}
			if !filter.Match(env) {
				continue
			}

			record := ExportMessage{ID: m.ID, Type: "message"}
			if hasMedia {
				record.File = media.Name
			}
			if opts.WithContent {
				record.Date = int64(m.Date)
				record.Text = m.Message
			}
			if opts.Raw {
				record.Raw = m
			}
			out.Messages = append(out.Messages, record)
		}

		if stop || len(raw) < 100 || oldest == 0 || oldest == offsetID {
			break
		}
		offsetID = oldest

		if exportType == ExportTypeLast && len(out.Messages) >= opts.Input[0] {
			break
		}
	}

	out.Count = len(out.Messages)

	target := strings.TrimSpace(opts.Output)
	if target == "" {
		return ExportResult{}, apperr.New(apperr.CodeInvalidArgument, "导出文件路径不能为空")
	}
	if dir := filepath.Dir(target); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return ExportResult{}, apperr.Wrap(apperr.CodeIO, "创建导出目录失败", err)
		}
	}

	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return ExportResult{}, apperr.Wrap(apperr.CodeIO, "序列化导出内容失败", err)
	}
	if err = os.WriteFile(target, data, 0o644); err != nil {
		return ExportResult{}, apperr.Wrap(apperr.CodeIO, "写入导出文件失败", err)
	}

	return ExportResult{Path: target, Count: out.Count}, nil
}

// fetchHistoryPage 取一页历史消息；Thread 非 0 时取该话题/帖子的回复。
func (c *Client) fetchHistoryPage(ctx context.Context, peer tg.InputPeerClass,
	thread int, offsetID int, limit int) ([]tg.MessageClass, error) {
	api := c.API()
	if api == nil {
		return nil, apperr.New(apperr.CodeNotLoggedIn, "尚未连接到 Telegram，请先登录")
	}

	var (
		result tg.MessagesMessagesClass
		err    error
	)

	if thread != 0 {
		// 话题消息 / 频道帖的回复：getReplies 的 MsgID 就是话题（或帖子）ID。
		result, err = api.MessagesGetReplies(ctx, &tg.MessagesGetRepliesRequest{
			Peer:     peer,
			MsgID:    thread,
			OffsetID: offsetID,
			Limit:    limit,
		})
	}
	if thread == 0 {
		result, err = api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
			Peer:     peer,
			OffsetID: offsetID,
			Limit:    limit,
		})
	}
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeNetwork, "读取消息历史失败", err)
	}

	return rawMessages(result), nil
}

// rawMediaOf 取出消息里的原始媒体对象（可能是 nil）。
func rawMediaOf(m *tg.Message) tg.MessageMediaClass {
	raw, ok := m.GetMedia()
	if !ok {
		return nil
	}
	return raw
}

// ImportedMessage 是从 JSON 文件里读出的一条待下载消息。
type ImportedMessage struct {
	// ID 消息 ID。
	ID int `json:"id"`
	// File 导出文件里记录的文件名。
	File string `json:"file"`
}

// ImportedChat 是一个导出文件对应的会话与消息集合。
type ImportedChat struct {
	// Path 来源文件。
	Path string `json:"path"`
	// ChatID 会话 ID。
	ChatID int64 `json:"chatId"`
	// ChatName 会话名（导出文件里有就带上）。
	ChatName string `json:"chatName"`
	// Messages 待下载消息。
	Messages []ImportedMessage `json:"messages"`
}

// importRaw 是兼容两种导出格式的中间结构。
//
// 同时支持：
//   - tdl / 本应用的导出：{"id":123,"messages":[{"id":1,"file":"a.mp4"}]}
//   - 官方客户端导出：{"id":123,"messages":[{"id":1,"file":"files/...","file_name":"a.mp4"}]}
//     以及 {"chats":{"list":[{"id":123}]},"messages":[...]} 的多会话形态。
type importRaw struct {
	ID   json.Number `json:"id"`
	Name string      `json:"name"`
	// ChatName 是本应用「导出消息」写出的会话名，导入时同样要认。
	ChatName string `json:"chat_name"`
	Type     string `json:"type"`
	Messages []struct {
		ID       int    `json:"id"`
		Type     string `json:"type"`
		File     string `json:"file"`
		FileName string `json:"file_name"`
		MediaTyp string `json:"media_type"`
	} `json:"messages"`
	Chats struct {
		List []struct {
			ID   json.Number `json:"id"`
			Name string      `json:"name"`
		} `json:"list"`
	} `json:"chats"`
}

// ParseExportFile 读取一个导出 JSON 文件，返回其中的会话与消息 ID。
func ParseExportFile(path string) ([]ImportedChat, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeIO, "读取文件失败："+path, err)
	}

	var raw importRaw
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	if err = dec.Decode(&raw); err != nil {
		return nil, apperr.New(apperr.CodeInvalidArgument,
			fmt.Sprintf("%s 不是有效的 Telegram 导出 JSON：%v", filepath.Base(path), err))
	}

	chatID, chatName := 0, ""
	if id, convErr := raw.ID.Int64(); convErr == nil {
		chatID = int(id)
	}
	chatName = raw.Name
	if chatName == "" {
		chatName = raw.ChatName
	}
	if chatID == 0 && len(raw.Chats.List) > 0 {
		if id, convErr := raw.Chats.List[0].ID.Int64(); convErr == nil {
			chatID = int(id)
		}
		if chatName == "" {
			chatName = raw.Chats.List[0].Name
		}
	}
	if chatID == 0 {
		return nil, apperr.New(apperr.CodeInvalidArgument,
			filepath.Base(path)+" 里没有会话 ID，无法定位要下载的对话")
	}

	out := ImportedChat{Path: path, ChatID: int64(chatID), ChatName: chatName}
	for _, m := range raw.Messages {
		if m.ID <= 0 {
			continue
		}
		// 只挑有文件记录的条目：没有 file 的通常是纯文本消息。
		file := strings.TrimSpace(m.FileName)
		if file == "" {
			file = strings.TrimSpace(m.File)
		}
		if file == "" {
			continue
		}
		out.Messages = append(out.Messages, ImportedMessage{ID: m.ID, File: filepath.Base(file)})
	}
	if len(out.Messages) == 0 {
		return nil, apperr.New(apperr.CodeNotFound,
			filepath.Base(path)+" 里没有可下载的文件记录")
	}
	return []ImportedChat{out}, nil
}