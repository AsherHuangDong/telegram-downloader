// Package eventprobe 提供用于验证「Go 后端 → 前端」事件动态推送链路的最小装置。
//
// 背景：Wails v3 的事件推送链路是
//
//	application.RegisterEvent[T]("name")   // 注册带类型的事件
//	app.Event.Emit("name", payload)        // 后端推送
//	Events.On("name", cb)                  // 前端订阅（TS 侧有类型）
//
// 这条链路的类型信息由绑定生成器产出，静态检查能证明「代码写对了」，
// 但只有真正跑起来才能证明「运行时确实推到了」。本包就是为这一步准备的。
//
// 本包属于 Phase 2 验证工具，不含业务逻辑，核心功能验证完成后可整体移除。
package eventprobe

import (
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// EventName 是本包注册的事件名。
//
// 必须以常量形式出现在 RegisterEvent 调用里，否则绑定生成器无法发现它
// （Wails v3 源码 pkg/application/events.go:327 的注释明确要求）。
const EventName = "dev:probe"

// Payload 是事件携带的数据结构。
//
// 字段刻意做成可观测的形式（自增序号 + 服务端时间戳），
// 前端据此判断「事件确实到达且顺序正确」，而不是只看到一条空通知。
type Payload struct {
	// Seq 是后端自增序号，从 1 开始，逐次 +1。
	Seq int64 `json:"seq"`
	// Time 是后端产生事件时的本地时间。
	Time string `json:"time"`
}

func init() {
	application.RegisterEvent[Payload](EventName)
}

// Service 是暴露给前端的 Wails 服务。
type Service struct {
	seq atomic.Int64
}

// Emit 由前端主动调用，触发一次带序号的事件推送，并回传本次序号。
//
// 用途：验证「前端调用 → 后端执行 → 后端推事件 → 前端收到」的完整闭环，
// 与模板自带的每秒 time 事件（纯后端定时推送）互为对照。
func (s *Service) Emit() (int64, error) {
	app := application.Get()
	if app == nil {
		return 0, errAppNotReady
	}

	seq := s.seq.Add(1)
	app.Event.Emit(EventName, Payload{
		Seq:  seq,
		Time: time.Now().Format(time.RFC3339Nano),
	})
	return seq, nil
}

// Count 返回到目前为止已触发的事件次数（不含本次调用）。
func (s *Service) Count() int64 {
	return s.seq.Load()
}
