# Phase15：搜索补全、链接挑文件、消息发送/删除与对话订阅

## 一、能力映射

| 用户诉求 | 落点 | 状态 |
| --- | --- | --- |
| 搜索结果总是不全 | 后端改为「凑满一页」循环 + 服务端过滤器 + 真实总数；前端显示「共 N 条命中 · 已载入 M 条 · 扫描 K 条」 | 已实现 |
| 链接下载要能选文件 | 链接页预览结果加勾选，只下勾选项；单个走系统「另存为」（默认原名，可改目录与文件名） | 已实现 |
| 开始做消息发送，每个对话一个输入框 | 会话页底部常驻 composer，每个 chat 独立草稿 + 回复 + Enter 发送 | 已实现 |
| 支持订阅 | 会话页「订阅」开关：每 15 秒拉最新一页，新消息插到顶部并显示未读数 | 已实现 |
| 支持删除消息 | 每条消息「删除」，确认后按实体类型调用删除接口（频道走 channels.deleteMessages） | 已实现 |

## 二、实现结构

**搜索（`internal/telegram/search.go`、`messages.go`、`internal/service/chat.go`）**

- 根因：全局搜索翻页时用裸数字 ID 反解 offset peer，同一 ID 在 user/chat/channel 下可能解析错类型，第 2 页起游标错位 → 结果漏、乱。改为 `SearchQuery.Kind` + `OffsetPeerKind` 携带实体类型，用 `resolvePeerKind` 精确解析下一次游标。
- 只取一页就返回导致「只有这么点」：改为 `maxSearchRounds = 12` 的循环，每轮 `Limit: 100`，凑满请求条数才返回；`HasMore` 用服务端 `Count` 校正，结果按 `(chatID, msgID)` 去重。
- 过滤器交给服务端：`photo → InputMessagesFilterPhotos`、`document → InputMessagesFilterDocument`；`media`（图+视频+文件+音频）无等价过滤器，改为按页扫描本地筛 `searchMatches`；`all` 用 `InputMessagesFilterEmpty`。
- `#标签` 兜底：一条不中时去掉 `#` 再搜一次。
- 服务层 `SearchMessages(chatID, query, kind, limit, offsetID, offsetRate, offsetPeerID, offsetPeerKind)`、`ListMessages(chatID, offsetID, limit, kind, anchorID)` 同步改造，消息列表也按 kind 循环凑满。
- 前端计数条：`共 N 条命中 · 已载入 M 条 · 扫描 K 条`，N 来自服务端总数，M 随滚动增长。

**链接下载挑文件（`internal/service/source.go`、`frontend/src/pages/LinkPage.tsx`）**

- 新增 `SourceService.StartItems(dir, items []download.ItemSpec)`：只处理勾选项；任一项带 `TargetPath` 时不再要求目录（走系统另存为的显式路径分支）。
- 预览结果默认全选，行内 checkbox + 「下载」；顶部汇总「共 N 个 · 大小 · 已选 N 个（大小）」，按钮文案「下载勾选的 N 个」。
- 单个下载：`dialogs.saveFile("保存文件", 目录, 原名)` → 拆目录/文件名 → `links.startItems(folder, [{…, targetPath}])`，与消息里单个文件的逻辑一致。

**消息发送与删除（新增 `internal/telegram/compose.go`、`internal/service/send.go`、`MessagePage.tsx`）**

- `SendText`：`messages.sendMessage` + `RandomID`，支持 `ReplyTo` / `Topic`；`locateSentMessage` 从 `UpdateNewMessage` 或 `UpdateShortSentMessage` 取消息 ID 与时间。
- `DeleteMessages`：`manager.FromInputPeer` 断言 `peers.Channel` → `channels.deleteMessages`（`ID []int`），否则 `messages.deleteMessages`（`Revoke`）。
- 前端：草稿按 `td.draft.<chatId>` 存在 localStorage，切换会话自动带出；Enter 发送、Shift+Enter 换行；发送成功清草稿并刷新最新一页、滚到顶部。
- 每条消息操作区：有媒体才显示「下载」「转发」，所有行都有「回复」「删除」；删除走模态确认，成功后从消息、搜索命中、选中集里同步移除。
- `SendService` 暴露 `SendText` / `DeleteMessages`，bindings 方法数 63 → 66。

**订阅（`MessagePage.tsx`）**

- `td.sub.<chatId>` 持久化开关；开启后每 15 秒拉最新一页，取 `id > 当前首条 id` 的消息插到列表顶部并累加未读，按钮显示 `已订阅 N`。
- 搜索中或发送中跳过本轮轮询，避免打断输入。

## 三、真机自测

环境：`bin\telegram-downloader.exe`（2026/12/13 7:17:10 构建），Windows 本机，真实 Telegram 账号。

| 场景 | 操作 | 结果 |
| --- | --- | --- |
| 会话内搜索（小结果集） | `jam smith` 内搜 `测试` | 「共 2 条命中 · 已载入 2 条 · 扫描 2 条」，命中 `playtest.mp4`、`wall3.jpg` |
| 会话内搜索（大结果集） | `搜索引擎 中文导航 超级索引` 内搜 `https` | 「共 130566 条命中 · 已载入 50 条 · 扫描 100 条」，与官方客户端一样给出真实总数，滚动继续加载 |
| 全局搜索 | 左栏搜 `wall3` | 「消息命中 1 条 · 扫描 1 条」+ 会话头像卡 + 文件行；错误词 `AIwall3` → 0 条 |
| 发送消息 | `jam smith` 输入 `phase15 send test 0628` 回车 | 顶部立即出现 06:59 新消息，输入框清空，无报错 |
| 删除消息 | 点该消息「删除」→ 确认 | 模态提示将同时删除双方副本；确认后 toast「已删除」，消息消失 |
| 订阅 | 频道页点「订阅」 | 按钮变「已订阅」，toast「已订阅，新消息会自动出现」；30 秒后变为「已订阅 7」，07:19 的 7 条新消息自动插到顶部 |
| 链接挑文件 | `https://t.me/jam_smith/4820` 预览 → 勾选 → 行内「下载」 | 系统「另存为」默认 `wall3.jpg`，改名 `link-save-test.jpg` 保存 → 文件 62,849 字节，MD5 `601E1C4AA6E82760E1C9CA1EE793F5CD` 与源一致 |

证据图：`docs/evidence/F15-发送消息.png`、`F15-删除确认.png`、`F15-会话内搜索.png`、`F15-搜索总数.png`、`F15-全局搜索命中.png`、`F15-链接挑选文件.png`、`F15-订阅新消息.png`。

## 四、取舍与已知限制

- 搜索以「服务端总数 + 分页加载」为准，不一次拉全：`https` 这类十几万条的结果集一次性铺满会卡死，滚动加载是唯一稳妥做法。
- 仍是关键词搜索（服务端 `messages.search`），不是 Telegram 官方客户端的本地全文索引；排序与新消息的权重以服务端返回为准。
- 订阅是轮询（15 秒）而非推送：Telegram 的更新流需要长期连接，当前实现优先保证简单可控；轮询只在开启订阅的会话生效。
- 删除默认勾选「同时删除对方副本」（`revoke=true`），暂未在界面上提供单独开关。
- 草稿与订阅状态存在浏览器侧 localStorage，换电脑不同步。
- 链接页批量下载仍走默认目录 + 原文件名，只有单个文件才弹「另存为」。