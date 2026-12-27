package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/pczx/telegram-downloader/internal/apperr"
	"github.com/pczx/telegram-downloader/internal/download"
	"github.com/pczx/telegram-downloader/internal/store"
	"github.com/pczx/telegram-downloader/internal/telegram"
)

// RulesEvent 是规则运行完成事件名（前端据此刷新规则页与任务页）。
const RulesEvent = "rules:run"

// RuleRun 是一次规则运行的结果。
type RuleRun struct {
	RuleID    int64  `json:"ruleId"`
	RuleName  string `json:"ruleName"`
	Scanned   int    `json:"scanned"`
	Matched   int    `json:"matched"`
	NewHits   int    `json:"newHits"`
	TaskID    string `json:"taskId"`
	Baseline  int    `json:"baseline"`
	IncludeOld bool  `json:"includeOld"`
	Message   string `json:"message"`
	At        int64  `json:"at"`
}

func init() {
	application.RegisterEvent[RuleRun](RulesEvent)
}

// RuleScanner 是规则引擎需要的扫描能力（便于单测替换）。
type RuleScanner interface {
	ScanHistory(ctx context.Context, chatID int64, offsetID, limit int) ([]telegram.IndexEntry, int, bool, error)
}

// RuleStore 是规则引擎需要的持久化能力。
type RuleStore interface {
	ListRules(ctx context.Context) ([]store.Rule, error)
	GetRule(ctx context.Context, id int64) (store.Rule, bool, error)
	SaveRule(ctx context.Context, r store.Rule) (int64, error)
	DeleteRule(ctx context.Context, id int64) error
	TouchRule(ctx context.Context, id int64, lastSeenID int, lastRun int64, addHits int64) error
	AddRuleHit(ctx context.Context, hit store.RuleHit) (bool, error)
	ListRuleHits(ctx context.Context, ruleID int64, limit int) ([]store.RuleHit, error)
}

// RulesService 是「规则触发引擎」的服务层入口。
//
// 调度不放在前端：前端只管增删改和手动试跑，真正的增量巡检在后台 Loop 里跑，
// 关掉页面也继续追新。
type RulesService struct {
	rules   RuleStore
	scanner RuleScanner
	manager *download.Manager
	dirFn   func() string

	mu      sync.Mutex
	running map[int64]bool

	// Notify 在每次规则跑完后回调（main 里接成 Wails 事件）。
	// 用字段而不是 Setter：Wails 会把导出的方法都绑给前端，
	// 函数类型既不支持序列化，也不该让前端调用。
	Notify func(RuleRun)
}

// NewRulesService 创建规则服务。
func NewRulesService(rules RuleStore, scanner RuleScanner, manager *download.Manager, dirFn func() string) *RulesService {
	return &RulesService{
		rules:   rules,
		scanner: scanner,
		manager: manager,
		dirFn:   dirFn,
		running: make(map[int64]bool),
	}
}

// List 返回全部规则。
func (s *RulesService) List() ([]store.Rule, *ErrorPayload) {
	list, err := s.rules.ListRules(ctxBackground())
	if err != nil {
		return nil, ptr(Failure(err))
	}
	return list, nil
}

// Save 新建或更新一条规则。
func (s *RulesService) Save(r store.Rule) (int64, *ErrorPayload) {
	if strings.TrimSpace(r.Name) == "" {
		return 0, ptr(Failuref(apperr.CodeInvalidArgument, "规则名不能为空"))
	}
	if r.ChatID == 0 {
		return 0, ptr(Failuref(apperr.CodeInvalidArgument, "先选一个会话：规则只盯一个会话"))
	}
	switch r.Action {
	case "", store.RuleActionDownload, store.RuleActionNotify:
	default:
		return 0, ptr(Failuref(apperr.CodeInvalidArgument, "动作只能是 download 或 notify"))
	}
	if r.MinSize < 0 {
		r.MinSize = 0
	}
	if r.MaxSize > 0 && r.MinSize > r.MaxSize {
		return 0, ptr(Failuref(apperr.CodeInvalidArgument, "最小大小不能大于最大大小"))
	}
	id, err := s.rules.SaveRule(ctxBackground(), r)
	if err != nil {
		return 0, ptr(Failure(err))
	}
	return id, nil
}

// Delete 删除一条规则（连带命中记录）。
func (s *RulesService) Delete(id int64) *ErrorPayload {
	if err := s.rules.DeleteRule(ctxBackground(), id); err != nil {
		return ptr(Failure(err))
	}
	return nil
}

// Hits 返回命中记录。
func (s *RulesService) Hits(ruleID int64, limit int) ([]store.RuleHit, *ErrorPayload) {
	list, err := s.rules.ListRuleHits(ctxBackground(), ruleID, limit)
	if err != nil {
		return nil, ptr(Failure(err))
	}
	return list, nil
}

// Run 手动跑一次规则。includeOld=true 时忽略水位，扫描最近一页「试跑」。
func (s *RulesService) Run(ruleID int64, includeOld bool) (RuleRun, *ErrorPayload) {
	out, err := s.runRule(context.Background(), ruleID, includeOld)
	if err != nil {
		return RuleRun{}, ptr(Failure(err))
	}
	return out, nil
}

// RunAll 把所有启用的规则各跑一次（增量）。
func (s *RulesService) RunAll() ([]RuleRun, *ErrorPayload) {
	ctx := context.Background()
	list, err := s.rules.ListRules(ctx)
	if err != nil {
		return nil, ptr(Failure(err))
	}
	out := make([]RuleRun, 0, len(list))
	for _, r := range list {
		if !r.Enabled {
			continue
		}
		one, err := s.runRule(ctx, r.ID, false)
		if err != nil {
			continue
		}
		out = append(out, one)
	}
	return out, nil
}

// WaitLoop 是给 main 用的巡检函数：每 60 秒把启用的规则跑一遍。
//
// 这里不导出成服务方法（Wails 会把导出的方法都算成前端可调接口），
// 由 main 在自己的 goroutine 里循环调用 RunAll。
func RuleLoopInterval() time.Duration {
	return 60 * time.Second
}

// runRule 是引擎主体：按水位取新消息 → 条件匹配 → 动作 → 落命中 → 推进水位。
func (s *RulesService) runRule(ctx context.Context, ruleID int64, includeOld bool) (RuleRun, error) {
	rule, ok, err := s.rules.GetRule(ctx, ruleID)
	if err != nil {
		return RuleRun{}, apperr.Wrap(apperr.CodeUnknown, "读取规则失败", err)
	}
	if !ok {
		return RuleRun{}, apperr.New(apperr.CodeNotFound, "规则不存在")
	}

	// 同一个规则不允许并发跑两次（手动点击 + 后台巡检撞车）。
	s.mu.Lock()
	if s.running[ruleID] {
		s.mu.Unlock()
		return RuleRun{}, apperr.New(apperr.CodeBusy, "这条规则正在运行，稍等")
	}
	s.running[ruleID] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.running, ruleID)
		s.mu.Unlock()
	}()

	entries, topID, err := s.collect(ctx, rule, includeOld)
	if err != nil {
		return RuleRun{}, err
	}

	hits := make([]telegram.IndexEntry, 0, len(entries))
	for _, e := range entries {
		if MatchRule(rule, e) {
			hits = append(hits, e)
		}
	}

	out := RuleRun{
		RuleID:     rule.ID,
		RuleName:   rule.Name,
		Scanned:    len(entries),
		Matched:    len(hits),
		IncludeOld: includeOld,
		At:         time.Now().Unix(),
	}

	// 动作：下载 = 这一轮命中的条目合成一个任务卡（同一规则同一轮），
	// 只记录 = 不下载，只写命中日志。
	detail := ""
	taskID := ""
	if len(hits) > 0 && rule.Action != store.RuleActionNotify {
		dir := strings.TrimSpace(rule.TargetDir)
		if dir == "" {
			dir = s.defaultDir()
		}
		if dir == "" {
			detail = "没有可用的下载目录，先设置下载目录或给规则指定目录"
		} else {
			items := make([]download.ItemSpec, 0, len(hits))
			for _, e := range hits {
				items = append(items, download.ItemSpec{
					ChatID:       rule.ChatID,
					ChatName:     rule.ChatName,
					MessageID:    e.MessageID,
					DocID:        e.DocumentID,
					OriginalName: e.Name,
					Caption:      e.Caption,
				})
			}
			id, startErr := s.manager.Start(ctx, dir, items)
			if startErr != nil {
				detail = "入队失败：" + apperr.MessageOf(startErr)
			} else {
				taskID = id
			}
		}
	}
	out.TaskID = taskID

	// 命中日志：下载入队失败时把状态记成 failed，方便看出哪条没下成功。
	status := store.RuleHitOK
	if detail != "" {
		status = store.RuleHitFailed
	}
	newHits := 0
	for _, e := range hits {
		added, addErr := s.rules.AddRuleHit(ctx, store.RuleHit{
			RuleID:    rule.ID,
			ChatID:    rule.ChatID,
			ChatName:  rule.ChatName,
			MessageID: e.MessageID,
			FileName:  e.Name,
			Size:      e.Size,
			Action:    rule.Action,
			Status:    status,
			Detail:    detail,
		})
		if addErr == nil && added {
			newHits++
		}
	}
	out.NewHits = newHits

	// 水位只升不降：试跑用了 includeOld 也不把水位往回拉。
	baseline := topID
	if includeOld {
		baseline = rule.LastSeenID
	}
	out.Baseline = baseline
	if err = s.rules.TouchRule(ctx, rule.ID, baseline, out.At, int64(newHits)); err != nil {
		return out, apperr.Wrap(apperr.CodeUnknown, "更新规则状态失败", err)
	}

	out.Message = fmt.Sprintf("扫了 %d 条，命中 %d 条", out.Scanned, out.Matched)
	if taskID != "" {
		out.Message += "，已入队"
	}
	if detail != "" {
		out.Message += "（" + detail + "）"
	}
	if s.Notify != nil {
		s.Notify(out)
	}
	return out, nil
}

// collect 取规则会话里的新消息。
//
// 增量模式：从最新往前翻，遇到不比水位新的消息就停（最多 3 页，防止一次扫太多）。
// 试跑模式：只看最近一页，方便验证条件写得对不对。
func (s *RulesService) collect(ctx context.Context, rule store.Rule, includeOld bool) ([]telegram.IndexEntry, int, error) {
	const pageLimit = 100
	maxPages := 1
	if !includeOld {
		maxPages = 3
	}

	entries := make([]telegram.IndexEntry, 0, pageLimit)
	topID := 0
	offsetID := 0
	for page := 0; page < maxPages; page++ {
		got, lastID, hasMore, err := s.scanner.ScanHistory(ctx, rule.ChatID, offsetID, pageLimit)
		if err != nil {
			return nil, 0, ensure(err)
		}
		if page == 0 {
			// 水位盯的是「最新一条媒体消息」的 ID：规则只处理媒体，
			// 纯文字消息往前走没意义，没必要让它拽着水位。
			for _, e := range got {
				if e.MessageID > topID {
					topID = e.MessageID
				}
			}
		}
		stop := false
		for _, e := range got {
			if !includeOld && e.MessageID <= rule.LastSeenID {
				stop = true
				break
			}
			entries = append(entries, e)
		}
		if stop || !hasMore || lastID == 0 {
			break
		}
		offsetID = lastID
	}
	return entries, topID, nil
}

// defaultDir 返回当前默认下载目录（设置里改过就以设置为准）。
func (s *RulesService) defaultDir() string {
	if s.dirFn != nil {
		if dir := strings.TrimSpace(s.dirFn()); dir != "" {
			return dir
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, "Downloads")
}

// MatchRule 判断一条媒体消息是否命中规则。
//
// 关键词匹配「文件名 + 文案」，类型与大小都是硬条件；规则没填的条件视为不限。
func MatchRule(rule store.Rule, e telegram.IndexEntry) bool {
	if rule.MinSize > 0 && e.Size < rule.MinSize {
		return false
	}
	if rule.MaxSize > 0 && e.Size > rule.MaxSize {
		return false
	}
	if kinds := strings.TrimSpace(rule.Kinds); kinds != "" {
		want := false
		for _, k := range strings.Split(kinds, ",") {
			if strings.EqualFold(strings.TrimSpace(k), e.Kind) {
				want = true
				break
			}
		}
		if !want {
			return false
		}
	}
	words := store.SplitRuleKeywords(rule.Keyword)
	if len(words) == 0 {
		return true
	}
	hay := strings.ToLower(e.Name + "\n" + e.Caption)
	for _, w := range words {
		if strings.Contains(hay, strings.ToLower(w)) {
			return true
		}
	}
	return false
}

// ParseSizeText 把「500MB」「1.5G」这类输入转成字节数，0 表示不限。
func ParseSizeText(s string) int64 {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" || s == "0" {
		return 0
	}
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "gb"), strings.HasSuffix(s, "g"):
		mult = 1024 * 1024 * 1024
		s = strings.TrimSuffix(strings.TrimSuffix(s, "gb"), "g")
	case strings.HasSuffix(s, "mb"), strings.HasSuffix(s, "m"):
		mult = 1024 * 1024
		s = strings.TrimSuffix(strings.TrimSuffix(s, "mb"), "m")
	case strings.HasSuffix(s, "kb"), strings.HasSuffix(s, "k"):
		mult = 1024
		s = strings.TrimSuffix(strings.TrimSuffix(s, "kb"), "k")
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v <= 0 {
		return 0
	}
	return int64(v * float64(mult))
}
