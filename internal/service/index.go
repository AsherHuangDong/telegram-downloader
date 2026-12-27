package service

import (
	"context"
	"strconv"
	"strings"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/store"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// 索引同步常量。
const (
	// indexPageSize 是每次历史调用的条数（Telegram 上限 100）。
	indexPageSize = 100
	// indexDefaultPages 是一次同步默认翻几页（5 页 = 最多 500 条消息）。
	indexDefaultPages = 5
	// indexMaxPages 是一次同步最多翻几页，防止一个超大频道把界面卡住。
	indexMaxPages = 50
)

// 同步模式。
const (
	// IndexSyncHead 增量同步最新消息，遇到已索引的消息就停。
	IndexSyncHead = "head"
	// IndexSyncDeep 从已索引的最旧一条继续往前挖，补更早的历史。
	IndexSyncDeep = "deep"
)

// IndexSyncResult 是一次同步的结果汇总。
type IndexSyncResult struct {
	// ChatID 会话 ID。
	ChatID int64 `json:"chatId"`
	// Title 会话显示名。
	Title string `json:"title"`
	// ChatKind 会话类型。
	ChatKind string `json:"chatKind"`
	// Mode 本次使用的同步模式：head / deep。
	Mode string `json:"mode"`
	// Pages 实际翻了多少页。
	Pages int `json:"pages"`
	// Written 本次写入（含更新）条数。
	Written int `json:"written"`
	// Added 其中新增条数。
	Added int `json:"added"`
	// Messages 同步后该会话索引总条数。
	Messages int64 `json:"messages"`
	// Bytes 同步后该会话索引总字节数。
	Bytes int64 `json:"bytes"`
	// MaxMessageID / MinMessageID 同步后的消息区间。
	MaxMessageID int `json:"maxMessageId"`
	MinMessageID int `json:"minMessageId"`
	// Exhausted 是否已经翻到了历史尽头（再点也不会有新东西）。
	Exhausted bool `json:"exhausted"`
}

// IndexPage 是本地索引的一页查询结果。
type IndexPage struct {
	// Messages 命中的媒体条目。
	Messages []store.MsgEntry `json:"messages"`
	// Total 符合条件总数。
	Total int64 `json:"total"`
	// Kinds 当前会话（或全部）各类型条数，用于筛选条上的计数。
	Kinds map[string]int64 `json:"kinds"`
	// HasMore 是否还有下一页。
	HasMore bool `json:"hasMore"`
}

// IndexService 暴露本地片库（消息索引）能力。
type IndexService struct {
	client *telegram.Client
	index  *store.Index
}

// NewIndexService 创建索引服务。
func NewIndexService(client *telegram.Client, index *store.Index) *IndexService {
	return &IndexService{client: client, index: index}
}

// Sync 把一个会话的消息元数据同步进本地索引。
//
// mode=head 只补最新（碰到已索引的消息就停），mode=deep 从最旧一条继续往前挖。
// 每翻一页就落库一次：中途断网/关窗口，已同步的部分不会丢，再点一次接着同步。
func (s *IndexService) Sync(chatID int64, mode string, pages int) (IndexSyncResult, *ErrorPayload) {
	if chatID == 0 {
		return IndexSyncResult{}, ptr(Failuref(apperr.CodeInvalidArgument, "会话 ID 不能为空"))
	}

	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "", IndexSyncHead:
		mode = IndexSyncHead
	case IndexSyncDeep:
	default:
		return IndexSyncResult{}, ptr(Failuref(apperr.CodeInvalidArgument, "不支持的同步模式："+mode))
	}

	if pages <= 0 {
		pages = indexDefaultPages
	}
	if pages > indexMaxPages {
		pages = indexMaxPages
	}

	ctx := context.Background()
	title, chatKind, err := s.client.ChatMeta(ctx, chatID)
	if err != nil {
		return IndexSyncResult{}, ptr(Failure(err))
	}
	if title == "" {
		title = "会话 " + itoa64(chatID)
	}

	stat, has, err := s.index.ChatStat(ctx, chatID)
	if err != nil {
		return IndexSyncResult{}, ptr(Failure(err))
	}

	res := IndexSyncResult{ChatID: chatID, Title: title, ChatKind: chatKind, Mode: mode}

	// 头部同步的停止线：已索引过的最大消息 ID。
	headLine := 0
	offset := 0
	if has {
		headLine = stat.MaxMessageID
	}
	if mode == IndexSyncDeep && has && stat.MinMessageID > 0 {
		offset = stat.MinMessageID
	}

	for page := 0; page < pages; page++ {
		entries, nextID, more, sne := s.client.ScanHistory(ctx, chatID, offset, indexPageSize)
		if sne != nil {
			// 已经写进去的页不回滚：断点式同步，重试只需要接着点。
			if res.Written > 0 {
				break
			}
			return IndexSyncResult{}, ptr(Failure(sne))
		}
		res.Pages++

		fresh := make([]store.MsgEntry, 0, len(entries))
		stop := false
		for _, e := range entries {
			if mode == IndexSyncHead && headLine > 0 && e.MessageID <= headLine {
				// 消息按 ID 递减返回，碰到已索引的说明更新的都补完了。
				stop = true
				continue
			}
			fresh = append(fresh, store.MsgEntry{
				ChatID:        chatID,
				MessageID:     e.MessageID,
				Date:          e.Date,
				Kind:          e.Kind,
				DocumentID:    e.DocumentID,
				Size:          e.Size,
				Mime:          e.Mime,
				Name:          e.Name,
				Caption:       e.Caption,
				GroupedID:     e.GroupedID,
				Duration:      e.Duration,
				Width:         e.Width,
				Height:        e.Height,
				ForwardChatID: e.ForwardChatID,
				ForwardName:   e.ForwardName,
				ForwardMsgID:  e.ForwardMsgID,
			})
		}

		if len(fresh) > 0 {
			written, added, uerr := s.index.Upsert(ctx, chatID, title, chatKind, fresh)
			if uerr != nil {
				return IndexSyncResult{}, ptr(Failure(uerr))
			}
			res.Written += written
			res.Added += added
		}

		if stop {
			res.Exhausted = true
			break
		}
		if nextID == 0 || !more {
			res.Exhausted = true
			break
		}
		if nextID == offset {
			break
		}
		offset = nextID
	}

	if res.Written == 0 {
		if err = s.index.TouchChat(ctx, chatID, title, chatKind); err != nil {
			return IndexSyncResult{}, ptr(Failure(err))
		}
	}

	if stat, has, err = s.index.ChatStat(ctx, chatID); err == nil && has {
		res.Messages = stat.Messages
		res.Bytes = stat.Bytes
		res.MaxMessageID = stat.MaxMessageID
		res.MinMessageID = stat.MinMessageID
	} else if err != nil {
		return IndexSyncResult{}, ptr(Failure(err))
	}

	return res, nil
}

// Search 在本地索引里查询，ChatID 为 0 表示跨全部已索引会话。
func (s *IndexService) Search(q store.MsgQuery) (IndexPage, *ErrorPayload) {
	ctx := context.Background()

	rows, err := s.index.Search(ctx, q)
	if err != nil {
		return IndexPage{}, ptr(Failure(err))
	}
	total, err := s.index.CountQuery(ctx, q)
	if err != nil {
		return IndexPage{}, ptr(Failure(err))
	}
	kinds, err := s.index.KindCounts(ctx, q.ChatID)
	if err != nil {
		return IndexPage{}, ptr(Failure(err))
	}

	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	return IndexPage{
		Messages: rows,
		Total:    total,
		Kinds:    kinds,
		HasMore:  int64(q.Offset+len(rows)) < total && len(rows) > 0 && len(rows) >= limit,
	}, nil
}

// Chats 返回已索引的会话列表（本地，无需联网）。
func (s *IndexService) Chats() []store.IndexChat {
	chats, err := s.index.Chats(context.Background())
	if err != nil {
		return []store.IndexChat{}
	}
	return chats
}

// ClearChat 清空一个会话的本地索引。
func (s *IndexService) ClearChat(chatID int64) *ErrorPayload {
	if chatID == 0 {
		return ptr(Failuref(apperr.CodeInvalidArgument, "会话 ID 不能为空"))
	}
	if err := s.index.ClearChat(context.Background(), chatID); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// itoa64 把 int64 转字符串（服务层里已经有 itoa 处理 int）。
func itoa64(v int64) string {
	return strconv.FormatInt(v, 10)
}
