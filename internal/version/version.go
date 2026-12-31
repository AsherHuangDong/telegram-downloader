// Package version 保存对外版本号，只在这一处维护。
//
// 用途：只读接口的 ping/描述文件、关于信息、README 与 Release 对齐同一个数字。
package version

// Version 是当前发布版本，与 git tag（v0.3.0）保持一致。
//
// 0.3.0 起带「资源发现」页与 search_index.db（schema v4）：采集落库的剧集/图片/线索
// 可以在客户端里直接看、行内播、一键入队未下载的集；旧版二进制打开 v4 库会被明确拒绝。
const Version = "0.3.0"
