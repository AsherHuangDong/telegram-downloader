# Phase50：片库两段式加载（先出第一页，后台续页补满）+ 用户名零 RPC

## 背景

Phase49 把片库统一成「服务端范围 = media」（图片 + 视频 + 音频 + 文件一次给全），
换来四个类型 chip 都有数，但代价是服务端没有等价过滤器，只能一批批扫再本地筛。
真机实测：为了凑满 60 条命中要扫 4 批（约 400 条原始消息），一次请求 3.6~4.3 秒，
点一下搜索就要盯着空白等四秒。

## 改法一：两段式加载（Round 上限可传）

- `telegram.SearchQuery` 新增 `Rounds`：本次最多向服务端要几批（每批 100 条原始消息），
  0 = 默认上限 `maxSearchRounds`（12）。`searchGlobal` / `searchInChat` / `scanMessages`
  三个循环都改用它，`ChatService.SearchMessages` 末尾新增 `rounds` 参数（bindings 已重生成）。
- 前端片库：第一页 `ROUNDS_FIRST = 1`，之后每页 `ROUNDS_PAGE = 2`。
- `LibraryPage` 的后台续页 effect 从「只补满容器高度」扩展成「不足 60 条就继续补」，
  并加 `fillTick`（每次请求结束 +1，保证这一页没添上新条目也会重新评估）
  与 `zeroGain`（连续两页没添上新条目就停，防止媒体很稀的频道空转）。
- 空态文案加 `!hasMore` 条件，避免「首屏还没扫到媒体」时闪一下「没有符合的内容」。

## 改法二：搜索命中自带的用户名，不再逐条解析

`searchGlobal` 之前每条命中都走 `chatUsernameCache.get` → `ResolveUserID` / `ResolveChatID` /
`ResolveChannelID` 三连解析。实际上 `messages.searchGlobal` 的响应里已经带回了命中所属的
`chats` / `users` 实体，直接读它们的 `Username` 是零 RPC。

新增 `chatUsernames(chats, users)`，每批结果先白拿一份；只有确实没带的才回落到解析缓存。

## 真机实测（关键词「剧」，全部已加入频道，NoAlbum）

| 写法 | 首屏耗时 | 首屏条数 |
| --- | --- | --- |
| 旧：一批扫满 60 条媒体（12 批上限） | 3.6~4.3s | 59~60 |
| 用户名改白拿 + 1 批 | **0.81s** | 21 |
| 用户名改白拿 + 2 批 | 1.22s | 12~33 |
| 用户名改白拿 + 3 批 | 2.24s | 59 |

分页连续性已验证（连取 3 页，0 重复，游标 `nextRate/nextPeer/nextOffset` 正常推进，
累计 59 条唯一命中）。用户名白拿对「一口气扫 3 批」也有收益：3.6s → 2.24s。

## 验证

- `npx tsc --noEmit` 通过
- `go build ./...` / `go test ./internal/telegram/` 通过
- `wails3 task build` 重建 exe（51,188,224 B，19:18:29），已启动新进程（PID 43196）

## 影响文件

- `internal/telegram/search.go`（`SearchQuery.Rounds`、`searchRounds`、三处循环、`chatUsernames`、`searchGlobal` 用户名白拿）
- `internal/service/chat.go`（`SearchMessages` 新增 `rounds`）
- `frontend/bindings/.../chatservice.ts`（重新生成）
- `frontend/src/api.ts`（`search` / `searchGlobal` 新增 `rounds`）
- `frontend/src/pages/LibraryPage.tsx`（`ROUNDS_FIRST` / `ROUNDS_PAGE`、后台续页、`fillTick` / `zeroGain`、空态条件）
