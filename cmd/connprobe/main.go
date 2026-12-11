// connprobe 是一个独立的最小连接探针，验证 tclient.New 构造的 Telegram 客户端
// 能否完成 MTProto 握手并 Ping 成功。不登录账号、不读写真实 session 文件。
// 用法: go run ./cmd/connprobe
package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/go-faster/errors"
	"github.com/iyear/tdl/core/storage"
	"github.com/iyear/tdl/core/tclient"
)

// memKV 是 storage.Storage 的内存实现，仅用于探针，避免写入真实 session。
type memKV struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (k *memKV) Get(_ context.Context, key string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.m[key]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return v, nil
}

func (k *memKV) Set(_ context.Context, key string, value []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.m[key] = value
	return nil
}

func (k *memKV) Delete(_ context.Context, key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.m, key)
	return nil
}

func run() error {
	kvd := &memKV{m: map[string][]byte{}}

	// 使用 tdl 内置的 Telegram Desktop 公开凭证（AppID 2040），不硬编码用户凭证
	c, err := tclient.New(context.Background(), tclient.Options{
		AppID:   2040,
		AppHash: "b18441a1ff607e10a989891a5462e627",
		Session: storage.NewSession(kvd, true), // login=true 表示允许创建新 session
		Proxy:   os.Getenv("TDL_PROXY"),
	})
	if err != nil {
		return errors.Wrap(err, "tclient.New")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	fmt.Println("[connprobe] 客户端构造成功，开始 MTProto 连接与握手...")
	start := time.Now()
	err = c.Run(ctx, func(ctx context.Context) error {
		fmt.Println("[connprobe] MTProto 握手成功，执行 Ping...")
		if err := c.Ping(ctx); err != nil {
			return errors.Wrap(err, "ping")
		}
		fmt.Printf("[connprobe] Ping 成功，耗时 %s\n", time.Since(start).Round(time.Millisecond))
		return nil
	})
	if err != nil {
		return errors.Wrap(err, "client.Run")
	}
	fmt.Println("[connprobe] 连接测试完成")
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Println("[connprobe] 失败:", err)
		os.Exit(1)
	}
}
