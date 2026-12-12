# Phase 8：消息搜索与滚动加载

本轮补两个使用层面的缺口：一是**找得到**——在会话内和全局按关键词/媒体类型搜索消息，并支持从命中
直接回到原文位置；二是**翻得顺**——会话列表、消息列表、历史记录都不再需要手点「加载更多」，
滚到底自动续页。所有结论都来自真实账号（5805061762）在真实会话上的点击操作，没有模拟数据。

## 一、功能映射

| 能力 | 入口 | 后端 | 状态 |
| --- | --- | --- | --- |
| 会话内搜索 | 消息页顶部搜索框（输入即搜） | `messages.search`（`MessagesSearchRequest`） | 完成 |
| 全局搜索 | 会话页顶部同一个搜索框（输入即搜，跨会话命中，带会话名/时间/摘要） | `messages.searchGlobal`（`MessagesSearchGlobal`） | 完成 |
| 媒体类型筛选 | 消息页右上角下拉框（全部消息 / 全部媒体 / 视频·文件 / 图片） | Go 侧按 `messageView.HasMedia` 取页，前端按 `media.kind` 精筛 | 完成 |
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
- `ChatListPage`：顶部一个搜索框（会话名称 + 全局消息命中同框），命中行显示会话名、时间、摘要与附件名。
- `MessagePage`：抽出 `MessageRow` 供历史列表与搜索结果共用；搜索条含「命中 N 条 · 扫描 M 条」；
  `locate(msg)` 退出搜索并以 `anchorId` 重新加载；底部按钮全部换成状态文案。
- `HistoryPage`：列表 `onScroll` 触发 `loadMore()`。
- `App.tsx`：新增 `jumpMessageId`，把全局命中的消息 ID 传给 `MessagePage`。

### 搜索交互：一个框、输入即搜、下拉定类型

第一版把「会话 / 消息」做成两个 tab、各带自己的搜索框和「搜索」按钮，实际用起来要来回切、还要回车，
不符合「找东西」的直觉。现在改成：

- **会话页只有一个搜索框**（`placeholder=搜索会话或消息内容…`），去掉 tab。输入 350ms 后同时做两件事：
  用关键词过滤会话列表（`chats.list(offset, 50, keyword)`），以及跑一次全局消息搜索；
  会话名称命中排在上面，下面用分隔条 `消息命中 N 条 · 扫描 M 条` 接消息命中，共用同一个滚动区。
- **没有搜索按钮，也没有回车触发**；清空输入就回到普通会话列表（消息命中清空，会话分页从第一页重来）。
- **输入框右侧带清空按钮**（有内容才出现，× 号）：点一下等于清空关键词——会话页回到全部会话，
  消息页退出搜索回到历史消息列表，Esc 效果相同。
- **消息页同一套逻辑**：会话内搜索框输入即搜，清空即回到历史消息列表；只保留「退出搜索」（Esc 同效）。
- **媒体类型改由下拉框决定**：原来的「仅看媒体」勾选框删掉了，消息页右上角的下拉框
  （`全部消息 / 全部媒体 / 视频 / 文件 / 图片`）既是列表筛选、也是「整会话下载」的类型范围；
  `全部消息` 时不过滤，其余选项按 `message.media.kind` 过滤，服务端仍按「有媒体」取，
  一次取不到就继续往后补页（最多 3 轮），避免选「图片」时一页全空。
- 连续输入时上一个请求可能还没回来，`runSearch` 在 busy 时用 200ms 间隔重试（最多 6 次），
  避免「最后一击」的结果被丢掉。

## 三、真实账号自测

会话列表滚动（`docs/evidence/F8-会话列表滚动加载.png`）：首屏 50 条，持续下滚到 2023/11 的老会话，
底部显示「已经到底了」，页面上已无任何「加载更多」按钮。

全局搜索（`F8-全局消息搜索.png`）：在唯一那个搜索框里**不按回车**输入「哥德堡变奏曲」，命中 7 条，
全部来自「古典音乐与哲学」，分隔条显示「消息命中 7 条 · 扫描 7 条」，底部「没有更多结果」。
另测「哥德堡」「古典音乐」等前缀，边打字边出结果；「古典音乐」会先把「古典音乐与哲学」这个会话排在最前，
再跟消息命中。

会话内搜索（`F8-会话内搜索.png`、`F8-搜索滚动续页.png`）：「古典音乐与哲学」输入「音乐」，无需回车，
首屏命中 50 条，滚到底自动续页后变成「命中 79 条 · 扫描 79 条」，与频道实际消息量一致。
切到「全部媒体」时因为该频道 79 条全是文本，会显示「命中 0 条 · 扫描 79 条」，
并提示「把右上角切到「全部消息」可搜文本」。

媒体类型筛选（`F8-媒体类型筛选.png`）：同一会话切到「图片」只显示 jpg 消息，切到「视频 / 文件」
显示空列表（该频道没有非图片附件），切到「全部消息」文本与媒体都在；此时点「整会话下载」，
预览按「图片」统计出「发现 41 个文件，共 6.2 MB」，说明下拉框同时作用于列表与批量下载。

命中定位（`F8-搜索命中定位.png`）：在会话内点某条命中的「点击定位到这条消息」，退出搜索、
该消息（2020/08/13 06:25）置顶高亮，下面接相邻历史消息；从全局命中跳会话同样走这条路径。

## 四、自测中修掉的四个问题

1. **搜索按钮竖排换行**——`.search-bar .btn` 被 flex 压缩成两行，改为 `flex: 0 0 auto; white-space: nowrap`
   （按钮后来整体去掉了，这条规则留给「退出搜索」）。
2. **切换筛选条件把整个搜索态清空**——原本重置 effect 依赖 `onlyMedia`，改成一个 effect 管
   `[chat.id, initialMessageId]` 重置、另一个 effect 管下拉值 `[filter]` 重载/重搜，保证切换后关键词还在。
3. **定位到的消息被「全部媒体」吃掉**——命中若是纯文本，而筛选还开着，锚点会被过滤掉，
   列表只能从更早的媒体开始（就是第一版截图里出现的现象）。现在跳转/定位时若目标没有媒体，
   自动切到「全部消息」，并用 `skipMediaReload` 标记跳过筛选变化引起的二次加载；`load()` 也带上
   显式 `media` 参数，避免闭包里读到旧的筛选值。
4. **状态文案换行、空结果没解释**——去掉按钮后「命中 0 条 · 扫描 79 条」被挤成两行，
   给 `.search-bar .muted` 加 `nowrap`；同时空结果补上「切到「全部消息」可搜文本」的提示。
5. **选「图片 / 视频」时一页可能全空**——服务端只按「有媒体」分页，前端按 `media.kind` 精筛，
   一页筛完为空就继续往后取，最多补 3 轮。

## 五、取舍与已知限制

- **搜索范围只到 Telegram 服务端能给的**：全局搜索走 `MessagesSearchGlobal`，受账号所在 DC 与
  服务端索引限制，极老的消息可能搜不到；不支持正则、不支持按日期区间筛选。
- **媒体过滤在客户端**：所以会出现「扫描 N 条、命中 0 条」，UI 已把 `Scanned` 显示出来解释差异；
  代价是选「图片 / 视频」时翻页次数变多（最多补 3 页）。
- **全局搜索不按媒体类型筛**：会话页那个搜索框只搜全部消息，类型筛选目前只在会话内提供。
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

产物 `bin/telegram-downloader.exe`（2026/12/13 01:32，50,698,240 字节，含统一搜索框版本）
即本轮自测所用二进制；运行方式为隔离数据目录（`TD_GUI_DATA_DIR` / `TD_GUI_DOWNLOAD_DIR`
指向 `D:\tools\moltbot\tmp\TDfresh`），登录态由桌面版 tdata 导入，未使用任何造假数据。