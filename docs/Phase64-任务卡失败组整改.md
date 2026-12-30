# Phase64：任务卡失败组整改（重试全部失败 / 失败原因聚合 / 进度条语义 / 150% 间距）

第八轮三件事，只动前端（`TasksPage.tsx` + `style.css`），外加 100%/150% 取证。

## 1. 失败组按钮与失败原因聚合

- 失败组的重试按钮从「只重试失败项」改成 **「重试全部失败」**，并排到「继续未完成」**前面**：只有失败项时它是主按钮（`btn-primary`），还有排队/取消项时降为次按钮，避免和「继续未完成」抢主次。
- 失败原因按 `error_code` 聚合，一行一个码 + 条数（`FileProgress.code` 由 Phase63 落库/回填）：

```
失败原因  not_found ×4   network ×1
```

条数为 0 的码不显示；码为空时统一显示 `unknown`。

## 2. 进度条语义（60% 与「失败」并存易误读）

- 有失败项时进度条改**灰底灰条**（`.has-failed` / `.is-failed`），蓝色只在「还在正常推进」时用。
- 百分比文案改成 **`已完成 60%（失败 5）`**，并把原来统计行末尾重复的 `· 失败 N` 去掉（同一个数字不出现两次）。

## 3. 150% 下头部路径与按钮间距

- `.task-actions` 以前**没有任何样式**，按钮 `inline-block` 挨着排，150% 缩放下「打开目录 / 移除」几乎贴住。现在 `display:flex; gap:8px; margin-left:16px`，实测相邻按钮间隙 **8px**（5 处全部 8）。
- `.task-dir` 加 `max-width:420px; min-width:0`：超长目录走省略号，全文留在 `title` 上悬停看。实测长目录 `scrollWidth=467 > clientWidth=420`，`truncated=true`，`title` 是完整 `D:\downloads\短剧\金鳞岂是池中物 黄果版 全集合辑\第二季 高码率 珍藏版\2026年更新`。

## 取证（无头渲染真实组件 + 真实 style.css）

截图落 `C:\Users\Public\ui-tel-r8\`：`r8-tasks-failed-dpr1.png`、`r8-tasks-failed-dpr15.png`、`r8-tasks-longpath-dpr15.png`。

度量（150%，viewport 1904×1135）：`docOverflowX=0 docOverflowY=0 overlaps=[] cut=[]`，`gaps` 全部 8px，`dirs` 三张卡都 `truncated=true` 且 `title` 完整。

## 校验

`go build ./cmd/...` 退出 0；`go vet ./...` 退出 0；`go test ./...` 全绿（tgsearch/apicheck/apperr/download/evidence/localapi/naming/service/store/telegram/tgauth + 根包）。
