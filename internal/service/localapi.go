// 只读查询接口的服务层：给界面开关与状态，给设置变化做启停。
package service

import (
	"log"

	"github.com/pczx/telegram-downloader/internal/localapi"
)

// LocalApiService 把进程内只读查询接口暴露给界面。
//
// 它自己不做业务：真正的搜索走 telegram.Client，与界面搜索是同一条路径，
// 所以两边结果不会出现「命令行和界面说法不一样」。
type LocalApiService struct {
	server    *localapi.Server
	lastError string
}

// NewLocalApiService 创建服务。
func NewLocalApiService(server *localapi.Server) *LocalApiService {
	return &LocalApiService{server: server}
}

// Status 返回当前状态。前端设置页用它显示「是否在跑 / 端口 / 已响应多少次」。
func (s *LocalApiService) Status() localapi.Status {
	if s == nil || s.server == nil {
		return localapi.Status{}
	}
	st := s.server.Status()
	if st.LastError == "" {
		st.LastError = s.lastError
	}
	return st
}

// Apply 按设置启停（实现 SettingsService 的回调）。错误只记录不阻断保存：
// 设置已经落盘，界面在状态行里如实显示「开启失败」即可，不必把用户挡回去。
func (s *LocalApiService) Apply(enabled bool) error {
	if s == nil || s.server == nil {
		return nil
	}
	if enabled {
		_, err := s.server.Start()
		if err != nil {
			s.lastError = err.Error()
			log.Printf("[localapi] 启动失败: %v", err)
			return err
		}
		s.lastError = ""
		return nil
	}
	s.server.Stop()
	s.lastError = ""
	return nil
}
