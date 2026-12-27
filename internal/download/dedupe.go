package download

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-faster/errors"

	"github.com/pczx/telegram-downloader/internal/apperr"
)

// ExistingLookup 按内容标识查找本地已有副本。
//
// 由 store 层实现（download_history.doc_id），download 包不关心落库细节；
// 用可选接口而不是扩 HistoryWriter，避免所有历史写入实现都被迫多实现一个方法。
type ExistingLookup interface {
	// PathsByDoc 返回同一文档 ID + 同大小、已成功下载过的本地路径。
	PathsByDoc(ctx context.Context, docID int64, size int64, limit int) ([]string, error)
}

// DocIDResolver 可选能力：把一条消息解析成 Telegram 文档 ID（照片为 Photo ID）。
//
// 同一个文件在任何会话、任何转发链里 document_id 都不变，所以它是「这是不是
// 已经下过的那份字节」的判据——不需要先下回来算哈希。
type DocIDResolver interface {
	ResolveDocID(ctx context.Context, chatID int64, messageID int) (int64, error)
}

// docIDFor 取条目的内容标识：优先用调用方给的，其次问解析器。
//
// 解析失败不当成错误：秒传是加速，不是下载的前置条件。
func (m *Manager) docIDFor(ctx context.Context, item ItemSpec) int64 {
	if item.DocID > 0 {
		return item.DocID
	}
	if r, ok := m.resolver.(DocIDResolver); ok && r != nil {
		if id, err := r.ResolveDocID(ctx, item.ChatID, item.MessageID); err == nil && id > 0 {
			return id
		}
	}
	return 0
}

// existingLocalFile 在历史里找到同一份文件、并确认它还好好躺在磁盘上。
//
// 只信「大小完全一致」的记录：文件被用户改过、截断过、换成了别的内容，
// 都不该拿来做秒传，否则产出的是坏文件。哈希校验留给下载完成后的完整性检查，
// 这里用文件系统元数据换一次快速的判断。
func (m *Manager) existingLocalFile(ctx context.Context, docID, size int64) (string, bool) {
	if m.history == nil {
		return "", false
	}
	lk, ok := m.history.(ExistingLookup)
	if !ok || lk == nil {
		return "", false
	}
	paths, err := lk.PathsByDoc(ctx, docID, size, 8)
	if err != nil {
		return "", false
	}
	for _, p := range paths {
		info, serr := os.Stat(p)
		if serr != nil || info.IsDir() || info.Size() != size {
			continue
		}
		return p, true
	}
	return "", false
}

// materialize 把「本地已有的那份」变成目标位置上的文件，不走网络。
//
//   - 目标就是源文件本身：什么都不做，直接算完成。
//   - 用户用「另存为」指定了路径：复制一份过去——那是他要的一份独立文件。
//   - 普通下载：优先硬链接（同一磁盘上不额外占空间，删除任一份都不影响数据），
//     跨盘或链接失败时退回复制。
//
// 返回最终路径与一句给人看的说明。
func (m *Manager) materialize(src, targetDir, saveName, explicitPath string) (string, string, error) {
	var target string
	if explicitPath != "" {
		target = explicitPath
	} else {
		target = filepath.Join(targetDir, saveName)
	}

	if samePath(src, target) {
		return src, "本地已有同一文件，未重复下载", nil
	}

	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", "", apperr.Wrap(apperr.CodeIO, "无法创建目标目录", err)
	}

	if explicitPath != "" {
		if err := copyFile(src, target); err != nil {
			return "", "", err
		}
		return target, "秒传：从本地同一文件复制（未走网络）", nil
	}

	// 普通下载：给一个不冲突的名字，绝不覆盖目录里已有的文件。
	final := UniquePath(targetDir, saveName)
	if samePath(src, final) {
		return src, "本地已有同一文件，未重复下载", nil
	}
	if err := os.Link(src, final); err == nil {
		return final, "秒传：本地已有同一文件，硬链接（不额外占空间）", nil
	}
	if err := copyFile(src, final); err != nil {
		// 链接和复制都不成：把可能的半截目标清掉，让调用方退回正常下载。
		_ = os.Remove(final)
		return "", "", err
	}
	return final, "秒传：从本地同一文件复制（未走网络）", nil
}

// copyFile 本地复制（同盘硬链接失败时的退路，以及「另存为」）。
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return apperr.Wrap(apperr.CodeIO, "打开本地已有文件失败", err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return apperr.Wrap(apperr.CodeIO, "创建目标文件失败", err)
	}

	if _, err = io.Copy(out, in); err != nil {
		_ = out.Close()
		return apperr.Wrap(apperr.CodeIO, "复制本地文件失败", err)
	}
	if err = out.Sync(); err != nil {
		_ = out.Close()
		return apperr.Wrap(apperr.CodeIO, "写入目标文件失败", err)
	}
	if err = out.Close(); err != nil {
		return apperr.Wrap(apperr.CodeIO, "关闭目标文件失败", err)
	}
	return nil
}

// samePath 判断两个路径是否指向同一个文件（大小写不敏感 + 清理分隔符）。
func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	norm := func(p string) string {
		p = filepath.Clean(p)
		if os.PathSeparator == '\\' {
			return strings.ToLower(p)
		}
		return p
	}
	return norm(a) == norm(b)
}

// 编译期断言：可选接口在这里声明清楚，避免实现漂移。
var _ = errors.Is
