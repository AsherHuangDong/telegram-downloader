# Phase55：不指定频道也能搜（`-global` / `-chat` 留空）

日期：2026-12-29　版本：0.2.3

## 背景

下载器前端早就能「不指定频道搜」：片库搜索里 `chatId = 0` 走
`messages.searchGlobal`（官方客户端那套，跨全部已加入的会话）。但这条能力只活在
前端和 `internal/telegram/search.go` 里，命令行侧没露出来：

- `cmd/tgsearch/main.go`：`-chat` 为空直接 `exit 2`（「必须给 -chat（或用 -batch）」）；
- `internal/localapi/server.go`：`handleSearch` 先 `ResolveChatRef(chat)`，空串必然失败；
- `outHit` 只有 `id/text/date/groupedId/album`，跨会话搜出来也不知道命中属于哪个会话。

结果：追更脚本（OMIYRA）只能要求「每条 Telegram 条目必填频道」。

## 改了什么

1. **`cmd/tgsearch`**
   - 新增 `-global`；`-chat` 留空也按全局处理（stderr 提示一行，不再退出 2）。
   - 空 `-chat` 不做 `ResolveChatRef`，直接 `SearchMessages{ChatID: 0}`；payload 顶层
     `chatId=0`、`chatTitle="全部会话"`。
   - `outHit` 补 `chatId / chatTitle / chatUsername / chatKind`（单频道同样照填，形状统一）。
   - `-batch` 里 `chat=""` 的请求同样走全局；`refs` 缓存用空串键，解析结果 id=0、title=全部会话。
2. **`internal/localapi`**
   - `searchPayload` 的 `chat` 留空或 `"0"` → 全局；不再 `ResolveChatRef`；`outHit` 同步补四个会话字段。
3. **版本**：`internal/version` → `0.2.3`（`README.md`、`docs/SKILL.md` 的 tgsearch 参数表同步）。

## 实测（本机真会话，2026-12-29 15:0x）

| 场景 | 命令 | 结果 |
| --- | --- | --- |
| 全局命中 | `bin\tgsearch.exe -global -q "有五个姐姐" -limit 10 -out x.json` | rc=0、8s、`chatId=0`、`chatTitle=全部会话`，每条带 `chatId/chatTitle/chatUsername` |
| 全局 100 条分布 | 同上 `-limit 100` | 100 条来自 8 个会话（含 `ai短剧漫剧电影小镇` 的《有五个姐姐的我第三季》EP4 整组 8 个视频） |
| 全局 + document | 同上 `-kind document` | **0 条**、`scanned=0`（服务端不给结果；全局搜请用默认 `all` 或 `media`） |
| 全局 + media | 同上 `-kind media` | 30 条、7s、`scanned=200` |
| 单频道回归 | `-chat 't.me/huangguamanju' -q …` | 与旧版一致（`ResolveChatRef` 仍走、payload `chatId` 是该频道） |
| 接口层 | `go test ./internal/localapi/ -run TestSearchGlobalWhenChatEmpty` | PASS：`""` / `"  "` / `"0"` 三种写法都 `chatId=0`，且 `ResolveChatRef` 调用次数为 0 |
| 全量 | `go build ./...`、`go test ./internal/localapi/ ./internal/telegram/`、`go vet ./cmd/tgsearch ./internal/localapi` | 全绿 |

## 注意

- 全局搜索按效果是「服务端相关性排序」，短剧关键词会被广告号大量占位；调用方要按
  「剧名 + 集数」二次过滤，别指望前几条就是目标频道。
- `-kind document` 配全局没有结果（实测），这是服务端行为，不是本地筛的 bug。
- GUI 侧本轮没有改动，窗口里的版本号要等下一次 `scripts\build.ps1` 才会显示 0.2.3；
  消费这次能力的是 `bin\tgsearch.exe`（已重建）与 `internal/localapi`（随 GUI 构建生效）。
