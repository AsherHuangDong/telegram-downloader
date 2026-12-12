# Phase 7：对齐 tdl（从「只能下载」扩成「tdl 能做的都能做」）

目标是把客户端从「会话里点选文件下载」扩成 tdl 那样的通用工具：模板命名、扩展名过滤、
同名跳过、消息链接下载、导出 JSON 导入、消息导出、上传、转发、相册整组、反序、本地 HTTP
服务。判据来自 tdl 的命令与文档（`tdl download/upload/forward/chat export/chat ls`、全局
`-l/-t/--pool/--delay/--proxy`），逐条对着做，做完在真实账号（5805061762）与真实会话上跑
一遍，不拿模拟数据充当结果。

## 一、功能映射

| tdl 命令 / 参数 | 客户端入口 | 状态 |
| --- | --- | --- |
| `download -u <链接>` | 链接与导出 → 从链接下载 | 完成 |
| `download -f <JSON>` | 链接与导出 → 从 JSON 下载 | 完成 |
| `--template` | 设置 → 文件名模板 | 完成 |
| `--rewrite-ext` | 设置 → 按内容纠正扩展名 | 实现 + 单测，未构造真实错扩展名样本 |
| `-i/--include`、`-e/--exclude` | 设置 → 扩展名过滤 | 完成 |
| `--skip-same` | 设置 → 跳过同名同大小 | 完成 |
| `--group` | 链接页 / JSON 页 / 会话页「整组下载相册」 | 完成 |
| `--desc` | 下载顺序：新→旧（默认）/ 旧→新 | 完成 |
| `--continue` / `--restart` | Phase 3 的断点续传 / 继续下载 / 删除断点 | 早前完成 |
| `--serve --port` | 发送与上传 → 本地 HTTP 服务 | 完成 |
| `-l/--limit`、`-t/--threads` | 设置 → 全局限速 / 单文件分片数 | Phase 6 完成 |
| `upload -p -e -c` | 发送与上传 → 上传文件 | 完成 |
| `forward --from --to` | 发送与上传 → 转发消息 | 完成 |
| `chat export -c -T -i --all --with-content --reply --topic --raw -o -f` | 链接与导出 → 导出消息 | 完成 |
| `chat ls` | 会话页 | 早前完成 |
| `backup` / `recover` / `migrate` / `takeout` | — | 不纳入，理由见第五节 |
| `--pool` / `--delay` / `--proxy` | — | 不单独暴露，理由见第五节 |

## 二、实现结构

新增的包与文件：

- `internal/naming/template.go`：文件名模板。用 Go `text/template` 渲染，`FuncMap` 提供
  `filenamify`、`formatDate`、`upper` 等函数；数据里给 `DialogID / MessageID / MessageDate /
  FileName / FileCaption / FileSize / DownloadDate`。模板里没写扩展名时自动补原扩展名，
  避免渲染成 `2578-囚香` 这种没有后缀的文件。
- `internal/download/advanced.go`：`AdvancedOptions{Template,Include,Exclude,SkipSame,RewriteExt}`
  与 `FilterItems`（扩展名白/黑名单）、`saveNameFor`（自定义名 > 模板 > 原始名）、
  `FindSameFile`（同名去扩展 + 同大小；`a (1).mp4` 也算同名）、`rewriteExt`（mimetype 读文件
  头纠正后缀）。
- `internal/telegram/link.go`：消息链接解析。支持 `t.me/name/123`、`t.me/c/1234567890/123`、
  `?thread=` / `?comment=`、`t.me/name/123?single`，也支持把一整段聊天记录粘进来批量挑链接。
- `internal/telegram/export.go`：消息导出与导出文件解析。导出格式与 tdl 对齐（顶层 `id /
  chat_name / exported_at / count / messages[]`，每条带 `raw`），同时能读官方客户端
  `result.json` 与本应用自己的导出。
- `internal/telegram/upload.go`：`CollectUploadFiles`（目录递归 + 扩展名过滤）与
  `UploadFiles`（分片上传、进度回调、`{name}/{mime}/{size}` 说明文字占位符）。
- `internal/telegram/forward.go`：`ForwardMessages`。`forward` 模式走
  `messages.forwardMessages` 批量转发；`copy` 模式用 `InputMedia` 引用原文件重发，不重复传
  输；目标留空即收藏夹。
- `internal/telegram/groups.go`：相册整组。用 `grouped_id` 在消息 ID 邻域内补齐同组文件。
- `internal/telegram/filter.go`：导出过滤表达式（`ID / Date / Message / MediaName / MediaSize /
  MediaDC`，支持 `contains / startsWith / endsWith / && / || / !`）。
- `internal/serve/serve.go`：本地 HTTP 服务。`/` 返回清单 JSON，`/dl/{chat}/{msg}/{name}` 直连
  DC 拉流，支持 Range（206 + Content-Range），供 aria2 / IDM / 迅雷续传。
- `internal/service/source.go`、`export.go`、`send.go`、`servelocal.go`：把上面这些能力包成
  Wails 绑定，`main.go` 注册四个新服务。
- 前端新增「链接与导出」「发送与上传」两页，设置页加模板与过滤四项。

## 三、真实账号自测

| 场景 | 结果 |
| --- | --- |
| 链接下载 `t.me/xck999/2578` | 预览 1 个文件 37.1 MB；落盘 `3093833132_2578_囚香：摄政王的嗜血毒姬1.mp4`，38,932,442 字节，历史 completed |
| 导出消息（`@mtdjai8`，last 5，含全部选项） | 写出 `tdl-export-20261213-000215.json`，57,758 字节，5 条，含 `chat_name` 与 `raw` |
| 从 JSON 下载（用上一步的 JSON） | 预览「1 个会话 · 4 条消息」；因开相册整组，实际入队 9 个文件，全部 completed，合计 840,947,308 字节 |
| 转发到收藏夹（目标留空） | 演练先输出「会话 3093833132 → jam smith：转发 1 条消息」；实跑成功 1 条，收藏夹里出现原视频 37.1 MB，保留原说明与原始时间 |
| 复制到收藏夹（copy 模式，`t.me/xck999/2601`） | 成功 1 条，计划行写「消息 2601 → jam smith：复制图片」；收藏夹里是一条新消息（图片 123.6 KB，原始时间 2025/11/02），没有「转发自」标记 |
| 上传 `td-f1.png`（43.3 KB，目标留空） | 进度 43.3 KB / 43.3 KB 100%，成功 1 个；收藏夹里说明文字渲染为 `<code>td-f1.png</code>` |
| 本地 HTTP 服务（8080） | `/` 返回 1 条清单；`HEAD` → 200 + `Content-Length: 38932442` + `Accept-Ranges: bytes`；`Range: bytes=0-1048575` → 206 + `Content-Range: bytes 0-1048575/38932442` |
| 模板 `{{ .MessageID }}-{{ .FileName }}` | 落盘 `2578-囚香：摄政王的嗜血毒姬1.mp4`，38,932,442 字节 |
| `--skip-same`（同目录重复下同一链接） | 历史记录 `status=completed`、`error=同名同大小，已跳过`，目录里仍只有 1 个文件 |
| 扩展名过滤（包含 `jpg` 时下 mp4） | 直接拦住并提示「所有文件都被扩展名过滤规则排除，请检查包含/排除设置」，不产生空任务 |

截图在 `docs/evidence/`：`F7-链接下载预览.png`、`F7-链接下载完成.png`、`F7-导出消息JSON.png`、
`F7-JSON导入相册整组9文件.png`、`F7-转发到收藏夹.png`、`F7-收藏夹已收到转发与上传.png`、
`F7-上传完成.png`、`F7-HTTP服务启动.png`、`F7-模板命名与跳过同名.png`、`F7-扩展名过滤排除全部.png`、
`F7-复制模式到收藏夹.png`。

## 四、自测中修掉的两个问题

1. **转发目标留空被拒**。原实现要求必须填目标会话，而 tdl 的默认目标是收藏夹。改成
   `ToRef` 为空时取 `manager.Self()`，前端也去掉了「目标为空禁用按钮」的判断，提示语改成
   「留空 = 发送到收藏夹（与 tdl 一致）」。
2. **导入自己的导出文件时丢了会话名**。导出写的是 `chat_name`，导入只认 `name`，于是历史
   记录里会话名是空的。解析结构补上 `chat_name` 字段（`name` 仍然兼容官方客户端导出）。

## 五、取舍与已知限制

- `backup` / `recover`：依赖 bot token 与远端存储（tdl 自己的备份服务），与「本机 GUI 下载
  管理器」的定位不符，不做。
- `migrate`：迁移的是 tdl 早期版本的 bot 存储与配置，本应用没有这套历史数据，不做。
- `takeout`：需要 takeout 会话，Telegram 对其有额外限速与账号条件，且 GUI 里已有整会话批量
  与断点续传，收益低，不做。
- `--proxy`：gotd 支持 SOCKS5，但要做成一栏配置就要处理凭据保存与登录态耦合，本轮不做，
  留作后续。
- `--pool`：本应用直接用 tdl core 的 `dcpool` 默认策略，没有暴露选择。
- `--delay`：批量下载已有并发数（同时文件数 / 分片数）控制，未单独做「每条之间等 N 秒」。
- 转发 `copy` 模式已验证单张图片：走 `InputMedia` 引用原文件，不重复传输，落库为一条不带
  「转发自」的新消息。
- `rewrite-ext` 只有单元测试；真实「扩展名与内容不符」的样本不好刻意构造，等遇到再验。
- 本地 HTTP 服务只监听 `127.0.0.1` 且无鉴权，与 `tdl --serve` 行为一致，不要拿它当公网服务。

## 六、验证命令与结果

```
go build ./...          # 通过
go vet ./...            # 无输出
go test ./...           # internal/{naming,download,store,telegram,apperr,apicheck,tgauth} 全 ok
npx tsc --noEmit        # 无类型错误
wails3 task build       # 产出 bin/telegram-downloader.exe
```