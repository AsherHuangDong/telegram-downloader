// 直连模式：下载器开着的时候，问它进程内的只读接口，不碰会话库。
//
// 这条路的意义是把「读会话库」这件事彻底交回下载器：不再复制快照、
// 不用等锁释放，也不存在副本与原库不一致的窗口期。
// 接口不可用时（没开开关 / 版本旧 / 下载器没起）一律回落到本地快照路径。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/pczx/telegram-downloader/internal/appcfg"
	"github.com/pczx/telegram-downloader/internal/evidence"
	"github.com/pczx/telegram-downloader/internal/localapi"
	"github.com/pczx/telegram-downloader/internal/version"
)

// directMode 是 -direct 的取值：auto / on / off。
var directMode = "auto"

// errLocalAPIOff 表示「用户根本没开这个接口」，与「开了但连不上」要分开：
// 前者是默认状态，不该每次搜索都刷一行提示到追更日志里。
var errLocalAPIOff = errors.New("下载器未开启本机只读接口")

const directBatchChunk = 50 // 服务端单次批量上限

type directClient struct {
	base  string
	token string
	http  *http.Client
}

// newDirect 按 -direct 取值决定能不能直连。
//
// auto：能连就直连，连不上回落到快照（默认）；
// on：必须直连，连不上直接报错（排查问题时用，避免"悄悄走了慢路径"）；
// off：不直连，始终走本地会话库。
func newDirect(mode string) (*directClient, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "off":
		return nil, fmt.Errorf("按 -direct=off 强制走本地会话库")
	case "auto", "on", "":
	default:
		return nil, fmt.Errorf("-direct 只接受 auto / on / off")
	}
	cfg, err := appcfg.Load()
	if err != nil {
		return nil, fmt.Errorf("配置加载失败: %w", err)
	}
	port, token, err := localapi.ReadDesc(cfg.DataDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, errLocalAPIOff
		}
		return nil, fmt.Errorf("读不到只读接口描述文件: %w", err)
	}
	c := &directClient{
		base:  fmt.Sprintf("http://127.0.0.1:%d", port),
		token: token,
		http:  &http.Client{Timeout: 180 * time.Second},
	}
	if err := c.ping(context.Background()); err != nil {
		return nil, fmt.Errorf("只读接口不通（127.0.0.1:%d）: %w", port, err)
	}
	return c, nil
}

func (c *directClient) ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/ping", nil)
	if err != nil {
		return err
	}
	req.Header.Set(localapi.HeaderToken, c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ping 返回 %s", resp.Status)
	}
	return nil
}

func (c *directClient) post(ctx context.Context, path string, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(localapi.HeaderToken, c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("接口返回 %s: %s", resp.Status, strings.TrimSpace(buf.String()))
	}
	return buf.Bytes(), nil
}

// search 返回的是**与服务端完全一致**的结果 JSON（字段名就是追更脚本认的那套）。
func (c *directClient) search(ctx context.Context, req searchReq) ([]byte, error) {
	return c.post(ctx, "/v1/search", req)
}

// batch 按服务端单次上限分片，多次调用拼成一个数组。
func (c *directClient) batch(ctx context.Context, reqs []batchReq) ([]byte, error) {
	out := make([]json.RawMessage, 0, len(reqs))
	for start := 0; start < len(reqs); start += directBatchChunk {
		end := start + directBatchChunk
		if end > len(reqs) {
			end = len(reqs)
		}
		part := reqs[start:end]
		send := make([]searchReq, 0, len(part))
		for _, r := range part {
			send = append(send, searchReq{Chat: r.Chat, Query: r.Query, Kind: r.Kind, Limit: r.Limit})
		}
		raw, err := c.post(ctx, "/v1/batch", send)
		if err != nil {
			return nil, err
		}
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, fmt.Errorf("批量结果解析失败: %w", err)
		}
		out = append(out, items...)
	}
	return json.Marshal(out)
}

// searchReq 是发给接口的单条请求（字段名与 localapi 一致）。
type searchReq struct {
	Chat  string `json:"chat"`
	Query string `json:"q"`
	Kind  string `json:"kind"`
	Limit int    `json:"limit"`
}

// silentDirectMiss 判断这次「没能直连」是否值得提示：默认状态（没开）不提示。
func silentDirectMiss(err error) bool {
	return errors.Is(err, errLocalAPIOff)
}

// writeResult 把结果写到文件或标准输出。
//
// 落盘走 evidence 快照：同目录临时文件 + 原子替换，SHA-256 与字节数随
// 伴随 `.meta` 一起落盘；标准输出路径不落盘、不产生伴随文件。
// 这里统一重排一次 JSON，保证直连紧凑版与本地缩进版可读性一致。
func writeResult(body []byte, outPath string, m readMeta) error {
	var pretty any
	if err := json.Unmarshal(body, &pretty); err == nil {
		if b, err := json.MarshalIndent(pretty, "", "  "); err == nil {
			body = b
		}
	}
	if outPath == "" {
		fmt.Println(string(body))
		return nil
	}
	em := evidence.Meta{
		Tool:           "tgsearch",
		Version:        version.Version,
		Status:         m.Status,
		ReadMode:       m.ReadMode,
		SourceDBMtime:  m.SourceDBMtime,
		DataAgeSeconds: m.DataAgeSeconds,
		Warnings:       m.Warnings,
	}
	if err := evidence.WriteSnapshot(outPath, body, em); err != nil {
		return fmt.Errorf("写结果失败: %w", err)
	}
	return nil
}
