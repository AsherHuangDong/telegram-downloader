# Phase22 暂停/继续：即时响应 + 只留一条进度条

## 问题

1. 点「继续」后，任务卡和断点卡同时出现，界面上闪一下两条进度条。
2. 点「暂停」「继续」要愣一会儿才有反应，低速或大分片时更明显。

## 根因

**两条进度条**：`Pause` 原来只置 `task.pausing = true` 再 `cancel()`，任务状态要等当前分片写完、`run` 走到收尾才变成 `paused`。而 `ResumeTask` 会把 `task.Files` 清空重建，重建前按「文件列表」算出来的断点占用集是空的，断点卡里的 `.tmp` 记录就露出来了 —— 任务卡一条进度条、断点卡每个文件各一条，就是用户看到的「闪一下」。文件下完断点记录被删，卡片又消失，于是它只闪一下。

**延迟**：`Pause` 要等分片收尾，`ResumeTask` 要先扫一遍磁盘断点才把状态切到「排队中」，第一条进度事件还得等第一个分片落盘。三处叠加，按钮点下去界面没反馈。

## 改动

后端 `internal/download/manager.go`

- `Pause`：置 `pausing` 后立刻把任务状态写成 `paused`、速度清零、ETA 置 -1、清空 `error`，未完成的文件状态改成 `paused`，`cloneTask` 快照后解锁、`cancel()`、`notifyWithFile` 推一次。界面立刻拿到「已暂停」，分片收尾在后台继续。
- `ResumeTask`：校验通过就立刻把状态切到 `running`（原来是 `pending`）、清空错误与完成时间、推快照，然后才去扫磁盘断点。断点扫完再重建 `items/files` 并 `go run`，重建期间界面显示「正在接着上次的位置续传…」。

前端 `frontend/src/pages/TasksPage.tsx`

- 新增 `overrides` 乐观状态 + `statusOf(task)`：点暂停/继续先把 chip 和按钮组改掉，后端状态到位后由 `useEffect` 自动撤掉；6 秒兜底清理，出错则撤销。
- 任务卡、页头三个按钮的 disabled 判断全部改用 `statusOf()`，不再直接读 `task.status`。
- 断点占用集 `ownedKeys` 从「`running/pending/paused` 任务的文件」改为「文件 ∪ items」：重建文件列表的空窗期靠 items 兜住，断点卡不再冒出来。
- `lastKnown` 记住上一次的字节数/文件列表，续传空窗期继续显示原百分比而不是 `0 B / 0 B`。
- 暂停时文件行从「只有大小」改成「已下载 / 总大小 + 百分比 + 已暂停」，暂停后仍看得到每个文件停在哪。

顺带：`frontend/src/App.tsx` 的提示条 4 秒自动消失、`style.css` 把它从 `bottom: 22px` 抬到 `78px`（原来会一直挂在那儿，正好压住会话底部的「开始下载」按钮），`index.html` 的样式版本号 `?v=22`。

## 验证（真机，破解站频道 抖阴浏览器.apk + 黄油圈.apk，限速 512 KB/s 便于观察）

- 点「暂停」：同帧内 chip 变「已暂停」、按钮变「继续」，任务卡只剩一条进度条，文件行显示 `3.0 MB / 13.1 MB 23% 已暂停`。`docs/evidence/F22-暂停立即生效.png`
- 点「继续」：同帧内 chip 变「下载中」，**没有断点卡**，进度条保持 10%，文案变成「正在接着上次的位置续传…」。`docs/evidence/F22-继续只有一条进度条.png`
- 「全部暂停」「全部继续」同样即时生效。`docs/evidence/F22-全部暂停全部继续.png`
- 续传到 100%：只剩一张「已完成 2 个文件」卡，断点卡消失。`docs/evidence/F22-续传完成只剩一张卡.png`
- 磁盘最终为 `抖阴浏览器.apk` 17354243 字节、`黄油圈.apk` 13688203 字节，与原始大小一致。
- `go build ./...`、`npx tsc --noEmit`、`go test ./internal/download/ ./internal/telegram/` 全通过。