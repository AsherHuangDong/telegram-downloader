# Phase46 返回不刷新 + 搜索结果一行一条 + 底部选项

## 目标

1. 会话页返回时**不重新加载**，滚动条停在离开时的位置（用户原话：返回不要刷新页面，仍然滚动条指向上次点击的位置）。
2. 左侧搜索结果改成截图那套布局：**每条结果占一行**，底部把选项做上（最近搜索、下载所选/复制链接/全选、最新/过滤/下一页）。

## 会话常驻标签页（返回不刷新）

原来右栏只挂一个 `MessagePage` 实例，切换会话就换 `chat` → 组件内 effect 重新拉消息、滚动条回顶、已载入的分页全丢。

改成 **常驻标签数组**：

- `ChatTab{chat, init, nonce, seed}`，最多 6 个，超出丢最老的一个。
- 渲染成 `.chat-tabs` 下的多个 `.chat-tab`；非当前页 `display:none`，DOM、已载入消息、滚动位置全部保留。
- 返回只是切 `display`，不碰任何加载逻辑 → 天然不刷新、滚动条原位。
- `activate(next, messageId, seed)` 只在「显式定位（messageId>0）」或「换搜索关键词」时才 `nonce++`，触发该标签重载；普通切换不动 `nonce`。
- `goBack` 若目标会话已被挤出标签区，才重新 `activate` 并用 `from.messageId` 定位。
- `MessagePage` 新增 `active` prop：隐藏页不再跑轮询/订阅，但内容与滚动位置保留。

## 左栏搜索结果（一行一条）

`ChatListPage` 重写命中渲染：

- 每行：勾选框 + `[HH:MM]` + 会话名（最长 96px 省略）+ 文本或文件名（`flex:1` 单行省略）+ `N 个文件` 角标。
- 相册命中把整个相册合成一行，`N 个文件` 直接提示数量。
- 点击行 → 打开该会话并定位到这条消息（沿用 Phase45 的返回栈）。

## 底部选项

| 控件 | 行为 |
| --- | --- |
| 最近搜索 | 本地 `localStorage` 记最近 10 个关键词，点一下即重搜；搜索成功才记，翻页不重复记 |
| ⬇ 下载所选 | 把勾选命中的媒体（含相册）按 `ItemSpec` 直接加入下载队列，目标目录取设置的默认下载目录；勾选里没有媒体会明确提示 |
| 🔗 复制链接 | 勾选消息的公开链接，多行一次复制；`@username` 有则 `t.me/<name>/<id>`，否则 `t.me/c/<chatId>/<id>` |
| 全选 / 取消全选 | 只作用于当前过滤后可见的命中 |
| 最新 / 最早 | 已载入结果的排序切换（不动服务端） |
| 全部 / 含媒体 / 带链接 | 已载入结果的过滤 |
| 下一页 | 手动续页；滚到底也会自动续页 |

后端配合：`SearchHit` 增加 `ChatUsername`（`chatUsernameOf` 分别走 `ResolveUserID/ResolveChatID/ResolveChannelID` 取 `Username()`，因为三者返回的具体类型不同，不能塞进同一个函数切片），用于拼公开链接。

## 验证

- `go build ./...`、`go test ./internal/telegram/` 通过（ok, cached）。
- `wails3 generate bindings -clean -ts -i` 重生成。
- `npx tsc --noEmit` → 0。
- `wails3 task build` → `bin\telegram-downloader.exe` 51,181,568 B / 07:11:45；启动进程 PID 23828。
- 界面点击验收交给用户（本机桌面自动化不可用）。
