// Package store 提供本地持久化：session/peers 的 bbolt 键值库，
// 以及下载历史记录的 SQLite 仓储。
//
// 分工说明：
//   - bbolt 存 Telegram 会话与 peer 缓存——这部分完全复用 tdl 的
//     core/storage 键值语义（Get/Set/Delete + ErrNotFound），
//     这样 core/storage.NewSession 与 core/storage.NewPeers 可以直接使用；
//   - SQLite 存下载历史——需要按时间排序、分页、聚合查询，
//     键值库不适合，故用关系库。
package store

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/go-faster/errors"
	bolt "go.etcd.io/bbolt"

	"github.com/iyear/tdl/core/storage"
)

// BucketName 是 bbolt 中存放键值的 bucket 名称。
//
// tdl 的 kv 实现按 namespace 分文件分 bucket；桌面端只有一个账号空间，
// 用单文件单 bucket 更简单，也避免了 namespace 切换带来的心智负担。
const BucketName = "tdgui"

// KV 是基于 bbolt 的键值存储，实现 tdl core/storage.Storage 接口。
//
// 线程安全：bbolt 的事务本身是并发安全的，这里额外用 RWMutex 保护
// open/close 状态，避免关闭过程中被新的事务使用。
type KV struct {
	db   *bolt.DB
	path string
	mu   sync.RWMutex
}

// OpenKV 打开（或创建）指定路径的 bbolt 数据库。
func OpenKV(path string) (*KV, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, errors.Wrap(err, "create dir")
	}

	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, errors.Wrap(err, "open bolt")
	}

	if err = db.Update(func(tx *bolt.Tx) error {
		_, err := tx.CreateBucketIfNotExists([]byte(BucketName))
		return err
	}); err != nil {
		_ = db.Close()
		return nil, errors.Wrap(err, "create bucket")
	}

	return &KV{db: db, path: path}, nil
}

// Get 读取键值。键不存在时返回 storage.ErrNotFound。
func (k *KV) Get(_ context.Context, key string) ([]byte, error) {
	k.mu.RLock()
	defer k.mu.RUnlock()

	var val []byte
	err := k.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte(BucketName))
		if bucket == nil {
			return storage.ErrNotFound
		}
		v := bucket.Get([]byte(key))
		if v == nil {
			return storage.ErrNotFound
		}
		// bbolt 返回的切片只在事务存活期间有效，必须拷贝出去。
		val = make([]byte, len(v))
		copy(val, v)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return val, nil
}

// Set 写入键值。
func (k *KV) Set(_ context.Context, key string, value []byte) error {
	k.mu.RLock()
	defer k.mu.RUnlock()

	return k.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.CreateBucketIfNotExists([]byte(BucketName))
		if err != nil {
			return err
		}
		return bucket.Put([]byte(key), value)
	})
}

// Delete 删除键。删除不存在的键不算错误。
func (k *KV) Delete(_ context.Context, key string) error {
	k.mu.RLock()
	defer k.mu.RUnlock()

	return k.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte(BucketName))
		if bucket == nil {
			return nil
		}
		return bucket.Delete([]byte(key))
	})
}

// Close 关闭数据库。
func (k *KV) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()

	if k.db == nil {
		return nil
	}
	err := k.db.Close()
	k.db = nil
	return err
}

// 编译期断言：KV 必须满足 tdl 的键值接口。
//
// 这条断言的价值在于——一旦 tdl 升级改了 storage.Storage 的方法集，
// 编译立刻失败，而不是等到运行时才发现 session 读写莫名其妙不工作。
var _ storage.Storage = (*KV)(nil)
