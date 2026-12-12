# Phase 8：消息搜索与滚动加载

本轮补两个使用层面的缺口：一是**找得到**——在会话内和全局按关键词/媒体类型搜索消息，并支持从命中
直接回到原文位置；二是**翻得顺**——会话列表、消息列表、历史记录都不再需要手点「加载更多」，
滚到底自动续页。所有结论都来自真实账号（5805061762）在真实会话上的点击操作，没有模拟数据。

## 一、功能映射

| 能力 | 入口 | 后端 | 状态 |
| --- | --- | --- | --- |
| 会话内搜索 | 消息页顶部「搜索本会话消息」（回车或点搜索） | `messages.search`（`MessagesSearchRequest`） | 完成 |
| 全局搜索 | 会话页「消息」模式（跨会话命中，带会话名/时间/摘要） | `messages.searchGlobal`（`MessagesSearchGlobal`） | 完成 |
| 仅看媒体过滤 | 两处搜索条各一个勾选框 | Go 侧按 `messageView.HasMedia` 过滤 | 完成 |
| 命中定位 | 搜索结果行「点击定位到这条消息」 | `MessageQuery.AnchorID` → `offset_id = anchor+1` | 完成 |
| 全局命中跳会话 | 点命中行直接进对应会话并定位 | `ChatListPage.onSelect(chat, messageId)` | 完成 |
| 会话列表滚动加载 | 会话页列表滚到底 | `chats.list` 分页 | 完成 |
| 消息列表滚动加载 | 消息页 / 搜索结果滚到底 | `chats.messages` / 搜索分页 | 完成 |
| 历史记录滚动加载 | 历史记录页滚到底 | 本地 `history.db` 分页 | 完成 |

## 二、实现结构

后端：

- `internal/telegram/search.go`（新增）——`SearchQuery` / `SearchHit` / `SearchPage`，
  两条通道：`ChatID != 0` 走 `MessagesSearch`，`ChatID == 0` 走 `MessagesSearchGlobal`
  （游标 `OffsetRate` / `OffsetPeer` / `OffsetID`，`NextRate` 取自 `*tg.MessagesMessagesSlice`）。
- 关键取舍：服务端统一用 `InputMessagesFilterEmpty`，**媒体过滤放在客户端侧**，与历史列表
  `HasMedia` 语义保持一致；因此加了 `fillRounds = 4` 的补页循环——本页过滤后为空且还有下一页就继续翻，
  避免「关键词命中一堆纯文本、勾了仅看媒体后一页全空」。`Scanned` 记录服务端原始条数，用于
  UI 解释「命中少但扫描多」。
- `internal/telegram/messages.go`——`MessageQuery.AnchorID`，`AnchorID > 0` 时
  `offset_id = AnchorID + 1`（让锚点消息排在最上面），否则沿用 `offsetID - 1`。
- `internal/service/chat.go`——`SearchMessages(chatID, query, onlyMedia, limit, offsetID, offsetRate, offsetPeerID)`
  用**标量参数**而非结构体入参，避免 Wails 的结构体绑定歧义；`ListMessages` 增加 `anchorID`。

前端：

- `api.ts` 增加 `SearchHit` / `SearchPage` 类型与 `chats.search` / `chats.searchGlobal`，
  `chats.messages` 增加 `anchorId`；`utils.ts` 增加 `isNearBottom(el, 160)`。
- `ChatListPage`：顶部「会话 / 消息」模式切换。会话模式保留名称过滤 + 滚动自动加载；
  消息模式是全局搜索（关键词 + 仅看媒体 + 搜索按钮），命中行显示会话名、时间、摘要与附件名；
  切换「仅看媒体」会自动用当前关键词重搜首页。
- `MessagePage`：抽出 `MessageRow` 供历史列表与搜索结果共用；搜索条含「命中 N 条 · 扫描 M 条」；
  `locate(msg)` 退出搜索并以 `anchorId` 重新加载；底部按钮全部换成状态文案。
- `HistoryPage`：列表 `onScroll` 触发 `loadMore()`。
- `App.tsx`：新增 `jumpMessageId`，把全局命中的消息 ID 传给 `MessagePage`。

## 三、真实账号自测

会话列表滚动（`docs/evidence/F8-会话列表滚动加载.png`）：首屏 50 条，持续下滚到 2023/11 的老会话，
底部显示「已经到底了」，页面上已无任何「加载更多」按钮。

全局搜索（`F8-全局消息搜索.png`）：搜「哥德堡变奏曲」命中 7 条，全部来自「古典音乐与哲学」，
底部「命中 7 条 · 扫描 7 条 · 没有更多结果」。另测「短剧」「知乎」「截图」「巴赫」均能跨会话命中；
勾上「仅看媒体」后自动重搜，结果只剩带附件的命中。

会话内搜索（`F8-会话内搜索.png`、`F8-搜索滚动续页.png`）：「古典音乐与哲学」搜「音乐」首屏
命中 50 条，滚到底自动续页后变成「命中 79 条 · 扫描 79 条」，与频道实际消息量一致；
「知乎B站小红书截图」搜「知乎」首屏 50 条、续页后 100 条。

命中定位（`F8-搜索命中定位.png`）：从全局搜索点「哥德堡变奏曲」其中一条，进入「古典音乐与哲学」，
目标消息（2025/09/17 04:55）置顶高亮，下接相邻历史消息。

## 四、自测中修掉的三个问题

1. **搜索按钮竖排换行**——`.search-bar .btn` 被 flex 压缩成两行，改为 `flex: 0 0 auto; white-space: nowrap`。
2. **切换「仅看媒体」把整个搜索态清空**——原本重置 effect 依赖 `onlyMedia`，改成一个 effect 管
   `[chat.id, initialMessageId]` 重置、另一个 effect 管 `[onlyMedia]` 重载/重搜，保证切换后关键词还在。
3. **定位到的消息被「仅看媒体」吃掉**——命中若是纯文本，而筛选还开着，锚点会被过滤掉，
   列表只能从更早的媒体开始（就是第一版截图里出现的现象）。现在跳转/定位时若目标没有媒体，
   自动取消「仅看媒体」，并用 `skipMediaReload` 标记跳过筛选变化引起的二次加载；`load()` 也带上
   显式 `media` 参数，避免闭包里读到旧的筛选值。

## 五、取舍与已知限制

- **搜索范围只到 Telegram 服务端能给的**：全局搜索走 `MessagesSearchGlobal`，受账号所在 DC 与
  服务端索引限制，极老的消息可能搜不到；不支持正则、不支持按日期区间筛选。
- **媒体过滤在客户端**：所以会出现「扫描 N 条、命中 0 条」，UI 已把 `Scanned` 显示出来解释差异；
  代价是勾了「仅看媒体」时翻页次数变多（最多补 4 页）。
- **定位不是「跳到消息中间」**：锚点消息固定置顶，往下才是更新的消息，不做滚动居中。
- **滚动加载无虚拟列表**：消息页一次性渲染已加载的 DOM 节点，单个会话翻几百页后会变慢，
  暂未引入虚拟滚动。

## 六、验证命令与结果

```
go build ./...                                  # 通过
wails3 generate bindings -clean -ts -i          # 11 services / 56 methods（含 SearchMessages）
cd frontend && npm run build                    # tsc + vite 通过
wails3 task build                               # 产出 bin/telegram-downloader.exe
```

产物 `bin/telegram-downloader.exe`（2026/12/13 01:02，50,698,240 字节）即本轮自测所用二进制；
运行方式为隔离数据目录（`TD_GUI_DATA_DIR` / `TD_GUI_DOWNLOAD_DIR` 指向 `D:\tools\moltbot\tmp\TDfresh`），
登录态由桌面版 tdata 导入，未使用任何造假数据。