# Phase22.1 任务页能滚动了，任务卡排到断点卡上面

## 问题

用户反馈：点「继续下载」像是没反应，页面也滚不动。

## 根因

`.page` 是 `display:flex; flex-direction:column; height:100%; overflow:hidden`，里面的 `.task-list` 靠 `flex:1; overflow-y:auto` 自己滚。断点卡（`.partial-card`）是它的兄弟节点，且没有设 `flex`，默认 `flex: 0 1 auto` —— 26 条断点把它撑到一屏多高，`.task-list` 被挤成 0 高度，`overflow:hidden` 又把超出的部分裁掉：

- 滚不动：真正能滚的 `.task-list` 高度是 0，页面本身不允许滚。
- 点不动：点「继续下载」确实建了任务，任务卡落在被裁掉的 `.task-list` 里，界面上什么都没变。

## 改动

`frontend/public/style.css`（Phase22.1 段落）

- `.page.tasks-page` 改成 `overflow-y: auto`，子项 `flex: 0 0 auto`，`.task-list` 取消内滚（`overflow: visible`）—— 整页一个滚动容器，断点卡和任务卡都在里面。
- `.task-list` 设 `order: 1`、`.partial-card` 设 `order: 2`：正在下载的排最上面，断点卡垫底。
- `.tasks-page > .empty` 设 `order: 1`，空提示跟着任务列表走。

`frontend/src/pages/TasksPage.tsx`

- 页面挂 `pageRef`，`resume()` 成功后把这个容器 `scrollTo({top:0, behavior:"smooth"})`，新任务立刻进视野。
- 有断点时不再显示「还没有下载任务」，避免和断点卡打架。

## 验证

- 断点卡 26 条时，鼠标滚轮能正常滚动，右侧出现滚动条。
- 点某条断点的「继续下载」：任务卡出现在最上方并自动滚回顶部，断点条数 26 → 25。
- 该任务从 23% 涨到 31%，速度 839.8 KB/s、剩余 4 分 34 秒，续传确实在跑。