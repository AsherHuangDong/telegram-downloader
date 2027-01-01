// Package version 保存对外版本号，只在这一处维护。
//
// 用途：只读接口的 ping/描述文件、关于信息、README 与 Release 对齐同一个数字。
package version

// Version 是当前发布版本，与 git tag（v0.3.4）保持一致。
//
// 0.3.0 起带「资源发现」页与 search_index.db（schema v4）：采集落库的剧集/图片/线索
// 可以在客户端里直接看、行内播、一键入队未下载的集；旧版二进制打开 v4 库会被明确拒绝。
//
// 0.3.1 是 CLI 契约收口版，对外行为只加不改：旧模式搜索支持游标翻页（`-pages`/`-cursor`，
// 正文多 `pages`/`nextCursor`，到底给空串），翻页内核抽出后可单测，
// `schemacheck -check-contract` 把 flag 与 JSON 字段钉成基线（发版门禁跑它）。
//
// 0.3.2 是体验补齐版：CLI flag、对外 JSON 字段、库结构（schema v4）一字未动。
// 资源列表行补大小/缺集/来源频道，剧集详情给缺集条；退避计数改按「客户端可达时长」——
// 断网、DNS 失败、dial 被拒记为 last_error_kind=offline，不推进 retry_count/next_retry_at。
//
// 0.3.3 只修一处取值：快照兜底（PARTIAL_SUCCESS）时 meta.errorCode 由 null 改为同值字符串
// "PARTIAL_SUCCESS"，与「非成功态 errorCode 必须与 status 同值」的既有口径对齐；
// 其余状态、其余字段、库结构均未动。
//
// 0.3.4 修「暂停→继续丢进度」：暂停时文件层看到的是 context.Canceled，收尾把断点当成
// 「用户取消了」删掉，点继续就整文件重下。现在暂停保留 .tmp 与断点记录，继续从断点续传，
// 且「继续」那一刻的行字节基线取断点值，界面不再先掉到 0%。对外 CLI/JSON 与库结构未动。
const Version = "0.3.4"
