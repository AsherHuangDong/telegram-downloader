package service

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/download"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// SourceService 提供「从链接下载」与「从 JSON 下载」两个入口。
//
// 对应 tdl download 的 -u/--url 与 -f/--file 参数。
type SourceService struct {
	client  *telegram.Client
	manager *download.Manager
}

// NewSourceService 创建来源服务。
func NewSourceService(client *telegram.Client, manager *download.Manager) *SourceService {
	return &SourceService{client: client, manager: manager}
}

// LinkPreview 是链接下载前的预览结果。
type LinkPreview struct {
	// Items 可下载的文件。
	Items []telegram.LinkItem `json:"items"`
	// Missing 无法解析的链接。
	Missing []string `json:"missing"`
	// Count 文件条数。
	Count int `json:"count"`
	// Bytes 总字节数。
	Bytes int64 `json:"bytes"`
}

// SplitLinks 把用户粘贴的多行文本拆成链接列表。
//
// 支持整段聊天记录直接粘贴：只挑出 t.me / telegram.me 开头的片段。
func SplitLinks(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ' ' || r == '\t' || r == ',' || r == '，'
	})
	out := make([]string, 0, len(fields))
	seen := map[string]struct{}{}
	for _, f := range fields {
		link := strings.TrimSpace(strings.Trim(f, "()<>[]\"'"))
		if link == "" {
			continue
		}
		low := strings.ToLower(link)
		if !strings.Contains(low, "t.me/") && !strings.Contains(low, "telegram.me/") &&
			!strings.Contains(low, "telegram.dog/") && !strings.HasPrefix(low, "tg://") {
			continue
		}
		if _, ok := seen[link]; ok {
			continue
		}
		seen[link] = struct{}{}
		out = append(out, link)
	}
	return out
}

// PreviewLinks 解析链接并读出媒体信息。
func (s *SourceService) PreviewLinks(raw string, expandGroup bool) (LinkPreview, *ErrorPayload) {
	links := SplitLinks(raw)
	if len(links) == 0 {
		return LinkPreview{}, ptr(Failuref(apperr.CodeInvalidArgument,
			"没有识别到 Telegram 消息链接，请粘贴形如 https://t.me/name/123 的链接"))
	}

	ctx := context.Background()
	preview := LinkPreview{Items: make([]telegram.LinkItem, 0, len(links))}
	for _, link := range links {
		item, err := s.client.PreviewLink(ctx, link)
		if err != nil {
			preview.Missing = append(preview.Missing, link+"："+apperr.MessageOf(err))
			continue
		}
		if item.MediaKind == "" {
			preview.Missing = append(preview.Missing, link+"：该消息没有可下载的媒体")
			continue
		}
		preview.Items = append(preview.Items, item)
	}

	if expandGroup {
		expanded, err := s.expandLinkItems(ctx, preview.Items)
		if err != nil && len(expanded) == 0 {
			return LinkPreview{}, ptr(Failure(err))
		}
		preview.Items = expanded
	}

	for _, item := range preview.Items {
		preview.Bytes += item.Size
	}
	preview.Count = len(preview.Items)

	if preview.Count == 0 {
		msg := "没有可下载的文件"
		if len(preview.Missing) > 0 {
			msg = "全部链接都无法下载：" + preview.Missing[0]
		}
		return preview, ptr(Failuref(apperr.CodeNotFound, msg))
	}
	return preview, nil
}

// StartLinks 直接把链接里的媒体加入下载队列。
func (s *SourceService) StartLinks(raw string, dir string, expandGroup bool, newestFirst bool) (BatchResult, *ErrorPayload) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return BatchResult{}, ptr(Failuref(apperr.CodeInvalidArgument, "请先选择下载目录"))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return BatchResult{}, ptr(Failuref(apperr.CodeIO, "创建下载目录失败："+err.Error()))
	}

	preview, perr := s.PreviewLinks(raw, expandGroup)
	if perr != nil {
		return BatchResult{}, perr
	}

	items := s.itemsFromLinkItems(preview.Items)
	if len(items) == 0 {
		return BatchResult{}, ptr(Failuref(apperr.CodeNotFound, "没有可下载的文件"))
	}
	sortByMessageID(items, newestFirst)

	taskID, err := s.manager.Start(context.Background(), dir, items)
	if err != nil {
		return BatchResult{}, ptr(Failure(err))
	}

	var total int64
	for _, item := range preview.Items {
		total += item.Size
	}
	return BatchResult{TaskID: taskID, Count: len(items), Bytes: total}, nil
}

// JSONInspect 是 JSON 导入的检查结果。
type JSONInspect struct {
	// Files 每个文件的解析结果。
	Files []telegram.ImportedChat `json:"files"`
	// Count 待下载消息总数。
	Count int `json:"count"`
}

// InspectJSON 解析官方客户端导出 / 本应用导出的 JSON 文件。
func (s *SourceService) InspectJSON(paths []string) (JSONInspect, *ErrorPayload) {
	if len(paths) == 0 {
		return JSONInspect{}, ptr(Failuref(apperr.CodeInvalidArgument, "请选择 JSON 文件"))
	}

	out := JSONInspect{Files: make([]telegram.ImportedChat, 0, len(paths))}
	var firstErr error
	for _, path := range paths {
		chats, err := telegram.ParseExportFile(path)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		out.Files = append(out.Files, chats...)
		for _, chat := range chats {
			out.Count += len(chat.Messages)
		}
	}
	if len(out.Files) == 0 {
		if firstErr != nil {
			return out, ptr(Failure(firstErr))
		}
		return out, ptr(Failuref(apperr.CodeNotFound, "没有解析到可下载的文件记录"))
	}
	return out, nil
}

// StartFromJSON 把 JSON 里记录的消息批量加入下载队列。
func (s *SourceService) StartFromJSON(paths []string, dir string, expandGroup bool, newestFirst bool) (BatchResult, *ErrorPayload) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return BatchResult{}, ptr(Failuref(apperr.CodeInvalidArgument, "请先选择下载目录"))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return BatchResult{}, ptr(Failuref(apperr.CodeIO, "创建下载目录失败："+err.Error()))
	}

	inspect, perr := s.InspectJSON(paths)
	if perr != nil {
		return BatchResult{}, perr
	}

	ctx := context.Background()
	items := make([]download.ItemSpec, 0, inspect.Count)
	for _, file := range inspect.Files {
		ids := make([]int, 0, len(file.Messages))
		names := make(map[int]string, len(file.Messages))
		for _, m := range file.Messages {
			ids = append(ids, m.ID)
			names[m.ID] = m.File
		}

		if expandGroup {
			msgs, err := s.client.ExpandGroups(ctx, file.ChatID, ids)
			if err == nil && len(msgs) > 0 {
				for _, m := range msgs {
					if m.Media == nil {
						continue
					}
					items = append(items, download.ItemSpec{
						ChatID:       file.ChatID,
						ChatName:     file.ChatName,
						MessageID:    m.ID,
						OriginalName: mediaName(m.Media.Name, m.ID, m.Media.Ext),
						Caption:      m.Text,
					})
				}
				continue
			}
		}

		for _, id := range ids {
			items = append(items, download.ItemSpec{
				ChatID:       file.ChatID,
				ChatName:     file.ChatName,
				MessageID:    id,
				OriginalName: names[id],
			})
		}
	}

	if len(items) == 0 {
		return BatchResult{}, ptr(Failuref(apperr.CodeNotFound, "没有可下载的文件"))
	}
	sortByMessageID(items, newestFirst)

	taskID, err := s.manager.Start(ctx, dir, items)
	if err != nil {
		return BatchResult{}, ptr(Failure(err))
	}

	// 体积要等解析媒体后才知道，这里只报条数，任务页会显示真实总量。
	return BatchResult{TaskID: taskID, Count: len(items)}, nil
}

// StartItems 把界面上勾选好的条目直接加入下载队列。
//
// dir 为默认保存目录；items 里带 TargetPath 的条目按用户指定的完整路径落盘
// （单个文件「另存为」走这条路），其余条目仍按 dir + 原名保存。
func (s *SourceService) StartItems(dir string, items []download.ItemSpec) (BatchResult, *ErrorPayload) {
	clean := make([]download.ItemSpec, 0, len(items))
	needsDir := false
	for _, item := range items {
		if item.ChatID == 0 || item.MessageID <= 0 {
			continue
		}
		if strings.TrimSpace(item.TargetPath) == "" {
			needsDir = true
		}
		clean = append(clean, item)
	}
	if len(clean) == 0 {
		return BatchResult{}, ptr(Failuref(apperr.CodeNotFound, "没有勾选要下载的文件"))
	}

	dir = strings.TrimSpace(dir)
	if needsDir && dir == "" {
		return BatchResult{}, ptr(Failuref(apperr.CodeInvalidArgument, "请先选择下载目录"))
	}
	if needsDir {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return BatchResult{}, ptr(Failuref(apperr.CodeIO, "创建下载目录失败："+err.Error()))
		}
	}

	taskID, err := s.manager.Start(context.Background(), dir, clean)
	if err != nil {
		return BatchResult{}, ptr(Failure(err))
	}
	return BatchResult{TaskID: taskID, Count: len(clean)}, nil
}

// expandLinkItems 把相册里的单条链接扩展成整组。
func (s *SourceService) expandLinkItems(ctx context.Context, items []telegram.LinkItem) ([]telegram.LinkItem, error) {
	byChat := make(map[int64][]telegram.LinkItem)
	order := make([]int64, 0, 4)
	for _, item := range items {
		if item.GroupedID == 0 {
			continue
		}
		if _, ok := byChat[item.ChatID]; !ok {
			order = append(order, item.ChatID)
		}
		byChat[item.ChatID] = append(byChat[item.ChatID], item)
	}
	if len(order) == 0 {
		return items, nil
	}

	out := make([]telegram.LinkItem, 0, len(items))
	expanded := make(map[int64]map[int]struct{})
	var lastErr error

	for _, chatID := range order {
		ids := make([]int, 0, len(byChat[chatID]))
		chatName := byChat[chatID][0].ChatName
		for _, it := range byChat[chatID] {
			ids = append(ids, it.MessageID)
		}
		msgs, err := s.client.ExpandGroups(ctx, chatID, ids)
		if err != nil {
			lastErr = err
			continue
		}
		seen := make(map[int]struct{}, len(msgs))
		for _, m := range msgs {
			seen[m.ID] = struct{}{}
			if m.Media == nil {
				continue
			}
			out = append(out, telegram.LinkItem{
				LinkTarget: telegram.LinkTarget{
					ChatID:    chatID,
					ChatName:  chatName,
					MessageID: m.ID,
				},
				Caption:   m.Text,
				FileName:  m.Media.Name,
				Size:      m.Media.Size,
				MediaKind: m.Media.Kind,
				GroupedID: int64(m.GroupedID),
			})
		}
		expanded[chatID] = seen
	}

	// 没参与分组的条目原样保留。
	for _, item := range items {
		if item.GroupedID == 0 {
			out = append(out, item)
			continue
		}
		if seen, ok := expanded[item.ChatID]; ok {
			if _, ok := seen[item.MessageID]; ok {
				continue
			}
		}
		out = append(out, item)
	}

	if len(out) == 0 && lastErr != nil {
		return nil, lastErr
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ChatID != out[j].ChatID {
			return out[i].ChatID < out[j].ChatID
		}
		return out[i].MessageID > out[j].MessageID
	})
	return out, nil
}

// itemsFromLinkItems 把链接预览结果转换成下载条目。
func (s *SourceService) itemsFromLinkItems(items []telegram.LinkItem) []download.ItemSpec {
	out := make([]download.ItemSpec, 0, len(items))
	for _, item := range items {
		out = append(out, download.ItemSpec{
			ChatID:       item.ChatID,
			ChatName:     item.ChatName,
			MessageID:    item.MessageID,
			OriginalName: mediaName(item.FileName, item.MessageID, extOfKind(item.MediaKind)),
			Caption:      item.Caption,
		})
	}
	return out
}

// mediaName 在服务端没给文件名时造一个可读的名字。
func mediaName(name string, messageID int, ext string) string {
	name = strings.TrimSpace(filepath.Base(name))
	if name != "" && name != "." {
		return name
	}
	if ext == "" {
		ext = "bin"
	}
	return "file_" + strconv.Itoa(messageID) + "." + ext
}

func extOfKind(kind telegram.MediaKind) string {
	if kind == telegram.MediaPhoto {
		return "jpg"
	}
	return ""
}

// sortByMessageID 按会话 + 消息 ID 排序；newestFirst=true 表示从新到旧（默认）。
func sortByMessageID(items []download.ItemSpec, newestFirst bool) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].ChatID != items[j].ChatID {
			return items[i].ChatID < items[j].ChatID
		}
		if newestFirst {
			return items[i].MessageID > items[j].MessageID
		}
		return items[i].MessageID < items[j].MessageID
	})
}