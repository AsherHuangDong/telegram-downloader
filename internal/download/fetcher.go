package download

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"strconv"
	"sync"
	"time"

	"github.com/go-faster/errors"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"golang.org/x/sync/errgroup"

	"github.com/iyear/tdl/core/dcpool"
)

// ChunkSize 是单次 upload.getFile 请求的最大长度。
//
// Telegram 服务端对 limit 有上限（1MB），超过会被裁剪，
// 因此分片大小固定为 1MB，进度也按分片粒度记录。
const ChunkSize = int64(1024 * 1024)

// ErrFileReferenceExpired 表示文件引用已失效，需要重新解析消息拿到新的引用。
//
// 引用有有效期（通常几十分钟到几小时），长任务或跨天续传时会遇到。
// 本包不自己刷新引用，而是把错误上抛给 manager 重新解析，避免缓存过期数据。
var ErrFileReferenceExpired = errors.New("文件引用已失效，需要重新解析")

// errReuploadRequired 表示 CDN 要求回到主 DC 换取新的文件令牌。
var errReuploadRequired = errors.New("cdn token expired")

// chunkSource 负责按偏移量取一个分片，主 DC 下载与 CDN 下载都在这里统一处理。
//
// CDN 逻辑参考 gotd/td downloader 的 cdn.go（MIT）：
// CDN 下发的是 AES-CTR 加密数据，IV 的最后 4 字节需替换为 offset/16 的大端表示，
// 再用 redirect 里的 key 解密。
type chunkSource struct {
	pool dcpool.Pool
	dc   int
	loc  tg.InputFileLocationClass

	mu  sync.Mutex
	cdn *tg.UploadFileCDNRedirect
}

// newChunkSource 创建一个分片来源。
func newChunkSource(pool dcpool.Pool, dc int, loc tg.InputFileLocationClass) *chunkSource {
	return &chunkSource{pool: pool, dc: dc, loc: loc}
}

func (s *chunkSource) cdnSnapshot() *tg.UploadFileCDNRedirect {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cdn
}

func (s *chunkSource) setCDN(redirect *tg.UploadFileCDNRedirect) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cdn = redirect
}

// Chunk 取一个分片。
//
// 重试发生在这一层：FLOOD_WAIT 按服务端要求等待后重试，
// TIMEOUT 与网络抖动做指数退避重试，引用失效则直接上抛。
func (s *chunkSource) Chunk(ctx context.Context, offset int64, limit int64) ([]byte, error) {
	var lastErr error

	for attempt := 0; attempt < 8; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		data, err := s.chunkOnce(ctx, offset, limit)
		if err == nil {
			return data, nil
		}
		lastErr = err

		if errors.Is(err, ErrFileReferenceExpired) || errors.Is(err, context.Canceled) {
			return nil, err
		}
		// 令牌过期属于正常流转，立刻重来一次，不计入退避。
		if errors.Is(err, errReuploadRequired) {
			continue
		}

		if flood, ferr := tgerr.FloodWait(ctx, err); flood {
			if ferr != nil {
				return nil, ferr
			}
			continue
		}

		if !retryable(err) {
			return nil, err
		}
		backoff(ctx, attempt)
	}

	return nil, errors.Wrap(lastErr, "分片下载重试超限")
}

func (s *chunkSource) chunkOnce(ctx context.Context, offset int64, limit int64) ([]byte, error) {
	if redirect := s.cdnSnapshot(); redirect != nil {
		data, err := s.chunkCDN(ctx, redirect, offset, limit)
		if errors.Is(err, errReuploadRequired) {
			s.setCDN(nil)
			return nil, errReuploadRequired
		}
		return data, err
	}

	client := s.pool.Client(ctx, s.dc)
	req := &tg.UploadGetFileRequest{
		Offset:   offset,
		Limit:    int(limit),
		Location: s.loc,
	}
	req.SetCDNSupported(true)
	req.SetPrecise(true)

	res, err := client.UploadGetFile(ctx, req)
	if err != nil {
		return nil, classify(err)
	}

	switch v := res.(type) {
	case *tg.UploadFile:
		return v.Bytes, nil
	case *tg.UploadFileCDNRedirect:
		s.setCDN(v)
		return nil, errReuploadRequired
	default:
		return nil, errors.Errorf("意外的上传结果类型 %T", res)
	}
}

func (s *chunkSource) chunkCDN(ctx context.Context, redirect *tg.UploadFileCDNRedirect,
	offset int64, limit int64) ([]byte, error) {
	client := s.pool.Client(ctx, redirect.DCID)
	res, err := client.UploadGetCDNFile(ctx, &tg.UploadGetCDNFileRequest{
		Offset:    offset,
		Limit:     int(limit),
		FileToken: redirect.FileToken,
	})
	if err != nil {
		return nil, classify(err)
	}

	switch v := res.(type) {
	case *tg.UploadCDNFile:
		return decryptCDN(redirect, v.Bytes, offset)
	case *tg.UploadCDNFileReuploadNeeded:
		return nil, errReuploadRequired
	default:
		return nil, errors.Errorf("意外的 CDN 结果类型 %T", res)
	}
}

// decryptCDN 解密 CDN 下发的一个分片。
func decryptCDN(redirect *tg.UploadFileCDNRedirect, src []byte, offset int64) ([]byte, error) {
	block, err := aes.NewCipher(redirect.EncryptionKey)
	if err != nil {
		return nil, errors.Wrap(err, "创建 AES 密码器")
	}
	if block.BlockSize() != len(redirect.EncryptionIv) {
		return nil, errors.Errorf("CDN 密钥与 IV 长度不匹配：block=%d iv=%d",
			block.BlockSize(), len(redirect.EncryptionIv))
	}

	iv := make([]byte, len(redirect.EncryptionIv))
	copy(iv, redirect.EncryptionIv)
	binary.BigEndian.PutUint32(iv[len(iv)-4:], uint32(offset/16))

	dst := make([]byte, len(src))
	cipher.NewCTR(block, iv).XORKeyStream(dst, src)
	return dst, nil
}

// classify 把 RPC 错误归类，引用失效单独标记，便于上层重新解析媒体。
func classify(err error) error {
	if err == nil {
		return nil
	}
	if tgerr.Is(err, "FILE_REFERENCE_EXPIRED", "FILE_REFERENCE_EMPTY", "FILE_REFERENCE_INVALID") {
		return errors.Wrap(ErrFileReferenceExpired, err.Error())
	}
	return err
}

// retryable 判断错误是否值得退避重试。
func retryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrFileReferenceExpired) {
		return false
	}
	if e, ok := tgerr.As(err); ok {
		switch e.Code {
		case 429, 500, 502, 503, 420:
			return true
		default:
			return false
		}
	}
	if tgerr.Is(err, tg.ErrTimeout) {
		return true
	}
	return false
}

// backoff 做指数退避，最长 8 秒。
func backoff(ctx context.Context, attempt int) {
	d := time.Duration(1<<uint(attempt)) * 250 * time.Millisecond
	if d > 8*time.Second {
		d = 8 * time.Second
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// prefixTracker 记录已完整落盘的前缀长度。
//
// 分片是并发写出的，完成顺序不确定，所以「文件大小」并不等于「可续传字节数」；
// 只有从头连续完成的分片才算数，否则续传会跳过空洞造成文件损坏。
type prefixTracker struct {
	mu     sync.Mutex
	part   int64
	total  int64
	done   []bool
	cursor int
	filled int
}

func newPrefixTracker(total, start int64, part int64) *prefixTracker {
	parts := int((total + part - 1) / part)
	if parts < 0 {
		parts = 0
	}
	t := &prefixTracker{part: part, total: total, done: make([]bool, parts)}
	// 续传起点之前的分片视为已完成。
	doneParts := int(start / part)
	if doneParts > parts {
		doneParts = parts
	}
	for i := 0; i < doneParts; i++ {
		t.done[i] = true
	}
	t.cursor = doneParts
	t.filled = doneParts
	return t
}

// markDone 标记某个分片完成，并推进连续前缀。
func (t *prefixTracker) markDone(index int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if index < 0 || index >= len(t.done) || t.done[index] {
		return
	}
	t.done[index] = true
	t.filled++
	for t.cursor < len(t.done) && t.done[t.cursor] {
		t.cursor++
	}
}

// Contiguous 返回从头开始连续完成的字节数。
func (t *prefixTracker) Contiguous() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := int64(t.cursor) * t.part
	if n > t.total {
		n = t.total
	}
	return n
}

// fetchFile 把一个文件从 start 偏移处下载到 f，直到完成或出错。
//
// 并发度由 threads 控制；每个 worker 领取一个未完成的分片下标，
// 写出后标记完成，主循环等待连续前缀覆盖整个文件。
// ChunkSource 是按偏移取片的只读能力。
//
// 导出它是为了让 HTTP 流式服务（serve）复用同一套主 DC / CDN / 重试逻辑，
// 不必再实现一遍 MTProto 取片。
type ChunkSource interface {
	Chunk(ctx context.Context, offset int64, limit int64) ([]byte, error)
}

// NewChunkSource 创建一个按偏移取片的数据源。
func NewChunkSource(pool dcpool.Pool, dc int, loc tg.InputFileLocationClass) ChunkSource {
	return newChunkSource(pool, dc, loc)
}

// chunkReader 是 fetchFile 依赖的取片能力，抽成接口便于用假数据做测试。
// chunkReader 是 fetchFile 需要的最小能力，等价于已导出的 ChunkSource。
// Options.ChunkSource 用的就是 ChunkSource，端到端沙箱里注入本地 HTTP Range 实现。
type chunkReader = ChunkSource

func fetchFile(ctx context.Context, src chunkReader, f writerAt, size int64,
	start int64, threads int, onProgress func(written int64)) (int64, error) {

	if size <= 0 {
		return start, nil
	}
	if start < 0 || start > size {
		start = 0
	}

	parts := int((size + ChunkSize - 1) / ChunkSize)
	tracker := newPrefixTracker(size, start, ChunkSize)

	if threads <= 0 {
		threads = 1
	}
	if threads > parts {
		threads = parts
	}
	if threads < 1 {
		threads = 1
	}

	var (
		nextIdx    int64 = int64(tracker.cursor)
		mu         sync.Mutex
		firstErr   error
		lastReport time.Time
		reported   int64 = -1
	)

	g, gctx := errgroup.WithContext(ctx)

	for w := 0; w < threads; w++ {
		g.Go(func() error {
			for {
				if gctx.Err() != nil {
					return gctx.Err()
				}

				mu.Lock()
				idx := nextIdx
				nextIdx++
				mu.Unlock()

				if idx >= int64(parts) {
					return nil
				}
				if tracker.isDone(int(idx)) {
					continue
				}

				offset := idx * ChunkSize
				// 服务端要求 limit 是 4096 的整数倍（否则 400 LIMIT_INVALID），
				// 所以最后一片也按整片请求，多取的数据截掉即可。
				limit := ChunkSize

				data, err := src.Chunk(gctx, offset, limit)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return err
				}
				if remain := size - offset; int64(len(data)) > remain {
					data = data[:remain]
				}
				if len(data) == 0 {
					// 服务端返回空块：文件已到末尾（或引用异常），按完成处理。
					tracker.markDone(int(idx))
					continue
				}
				if _, err = f.WriteAt(data, offset); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return errors.Wrap(err, "写入文件")
				}

				tracker.markDone(int(idx))

				if onProgress != nil {
					now := time.Now()
					mu.Lock()
					contiguous := tracker.Contiguous()
					shouldReport := now.Sub(lastReport) >= 120*time.Millisecond && contiguous != reported
					if shouldReport {
						lastReport = now
						reported = contiguous
					}
					mu.Unlock()
					if shouldReport {
						onProgress(contiguous)
					}
				}

				if tracker.Contiguous() >= size {
					return nil
				}
			}
		})
	}

	err := g.Wait()
	if err != nil {
		// 返回已连续完成的字节，供上层记录断点。
		if firstErr != nil {
			return tracker.Contiguous(), firstErr
		}
		return tracker.Contiguous(), err
	}
	if onProgress != nil {
		onProgress(tracker.Contiguous())
	}
	if tracker.Contiguous() < size {
		return tracker.Contiguous(), errors.New("下载未完成：仅收到 " +
			strconv.FormatInt(tracker.Contiguous(), 10) + " 字节")
	}
	return tracker.Contiguous(), nil
}

func (t *prefixTracker) isDone(index int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if index < 0 || index >= len(t.done) {
		return false
	}
	return t.done[index]
}

// writerAt 是 fetchFile 需要的写入能力，抽出接口便于测试。
type writerAt interface {
	WriteAt(p []byte, off int64) (n int, err error)
}
