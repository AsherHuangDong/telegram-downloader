package store

import (
	"context"
	"testing"

	"github.com/iyear/tdl/core/storage"
)

type memSettings struct {
	data map[string][]byte
}

func (m *memSettings) Get(_ context.Context, key string) ([]byte, error) {
	v, ok := m.data[key]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return v, nil
}

func (m *memSettings) Set(_ context.Context, key string, value []byte) error {
	m.data[key] = value
	return nil
}

func TestSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	def := Settings{DownloadDir: `D:\dl`, Threads: 4, FileLimit: 3}
	s := &memSettings{data: map[string][]byte{}}

	got, err := LoadSettings(ctx, s, def)
	if err != nil {
		t.Fatal(err)
	}
	if got != def {
		t.Fatalf("未保存时应返回默认值，得到 %+v", got)
	}

	want := Settings{DownloadDir: `E:\media`, Threads: 8, FileLimit: 5, SpeedLimitKBps: 2048,
		SubfolderByChat: true, GovernanceIntervalHours: 6}
	if err = SaveSettings(ctx, s, want); err != nil {
		t.Fatal(err)
	}
	got, err = LoadSettings(ctx, s, def)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("往返后不一致：%+v != %+v", got, want)
	}
}

func TestSettingsCorruptedFallsBack(t *testing.T) {
	ctx := context.Background()
	def := Settings{DownloadDir: `D:\dl`, Threads: 4, FileLimit: 3}
	s := &memSettings{data: map[string][]byte{SettingsKey: []byte("{not json")}}

	got, err := LoadSettings(ctx, s, def)
	if err != nil {
		t.Fatal(err)
	}
	if got != def {
		t.Fatalf("损坏数据应回退默认值，得到 %+v", got)
	}
}

func TestSettingsNormalize(t *testing.T) {
	var s Settings
	s.normalize(Settings{DownloadDir: `D:\dl`, Threads: 4, FileLimit: 3})
	if s.DownloadDir != `D:\dl` || s.Threads != 4 || s.FileLimit != 3 {
		t.Fatalf("normalize 未补默认值：%+v", s)
	}

	s = Settings{Threads: 999, FileLimit: -1, SpeedLimitKBps: -5}
	s.normalize(Settings{DownloadDir: `D:\dl`, Threads: 4, FileLimit: 3})
	if s.Threads != 4 || s.FileLimit != 3 || s.SpeedLimitKBps != 0 {
		t.Fatalf("normalize 未纠正越界值：%+v", s)
	}
}