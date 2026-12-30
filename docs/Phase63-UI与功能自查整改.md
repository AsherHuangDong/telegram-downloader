# Phase63：UI 与功能自查整改（五项目标）

本轮目标：把这个客户端做到「没有明显的 UI 和功能问题」。按五项自查并修，全部结论都带实测数字。
约束：只改本工具；开窗只在隔离环境（PIP 桌面 / 无头渲染）跑，不抢用户桌面。

## 1. 高 DPI（100% / 125% / 150%）

`omni_device_use`（CU 操作权）本轮被其它 agent 占用，返回 `BUSY`，真实窗口截图这条路走不通；仓库里也没有任何窗口截图设施。
因此改用**无头渲染真实组件 + 真实 `style.css`** 取证：把 `@wailsio/runtime` 换成夹具替身，用 vite 打包仓库里真实的 React 页面，headless Chrome 按三档 DPR 出图，同时在页面里跑度量（文档溢出、元素矩形、非祖孙重叠对、按钮/标题被裁）。

结果（9 张图，落 `C:\Users\Public\ui-tel-2026-12-31\`）：

| 场景 | dpr=1 viewport | dpr=1.25 | dpr=1.5 | overflowX | overlap | cut |
| --- | --- | --- | --- | --- | --- | --- |
| 主窗（会话列表 + 会话区） | 1264×725 | 1586×931 | 1904×1135 | 0 | 0 | 0 |
| 搜索面板（命中条 + 分页） | 1264×725 | 1586×931 | 1904×1135 | 0 | 0 | 0 |
| 下载队列（任务卡） | 1264×725 | 1586×931 | 1904×1135 | 0 | 0 | 0 |

三档都无重叠、无裁切，**不需要改 CSS**。（search/tasks 各 1 条 `outside=1` 经核对是列表滚动区自身内容，不是裁切。）

## 2. 异常展示（四类注入 → 明确文案 + 错误码 + 详情/日志）

后端新增 `Task.ErrorCode`（三处调用点：prepare 失败、磁盘预检失败、执行失败）与 `FileProgress.Code`（单文件解析失败也带码，任务级错误码沿用第一个失败文件的码）。前端新增 `ErrorAlert`：文案 + 可复制错误码标签 + 「详情 / 日志」展开（错误码、原始文案、按码给的处置建议、日志路径、打开日志目录、复制全文），替换了原来 20 处纯文字提示条。

| 注入 | 实测 | 结果 |
| --- | --- | --- |
| 源文件不存在（消息已删，404 等价） | `RESULT status=failed failed=1/1 err="1 个文件全部失败：消息不存在或已被删除" errCode=not_found` | 任务卡显示文案 + `not_found` |
| 目标盘不可写（磁盘写满等价） | `START_FAIL code=io msg=创建下载目录失败：Z:\td\disk_full` | 文案 + `io` |
| 会话库被独占（kv.db 独占） | 启动重试 20s 后放弃 → 原生弹框（错误码 storage / 原因 / 怎么办 / 数据目录）；`TestFatalText*`、`TestOpenKVWithRetryGivesUpWhenLocked` 通过 | 不再静默退出 |
| 断网 | 未真注入（需断网环境）；错误分类已有 `network`，列表页实测渲染出 `network` 文案 + 码 | 文案 + `network` |

顺带修掉两个「等于空白」的真 bug：

1. 首屏列表加载失败（会话库被占 / 断网）时，左栏只显示「没有会话」——错误条刚写上去就被首轮关键词 effect 的 `setError("")` 抹掉。改成只在关键词真的变化时才清错误条。
2. 启动时 kv.db 被独占，以前是 `log.Fatalf` 静默退出（GUI 下 stderr 没人看，用户只看到「双击没反应」）。现在弹原生框：错误码 + 原因 + 怎么办 + 数据目录，然后退出码 1。

截图：`ui-tasks-err404-dpr1.png`、`ui-tasks-errdetail-dpr1.png`、`ui-main-errkvbusy-dpr1.png`。

## 3. 长任务（连续 10 分钟下载/搜索 + 取消收敛）

搜索长跑（`tgsearch -global -q 金鳞 -limit 5 -direct off`，每次间隔 2s，数据目录用副本）：

```
SUMMARY runs=147 fail=0 avgMs=2067
```

取消链路（真实 405 MB 视频，下载 8 秒后取消，连跑两次）：

```
CANCEL  call_ms=0  err=<nil>  at_bytes=16777216/405843274
RESULT  status=canceled  completed=0/1  failed=0  err="下载已取消"
GOROUTINE before=14 after_immediate=38
GOROUTINE_AFTER_3S 38 / GOROUTINE_AFTER_12S 38
LEFTOVER_TMP 0   （目录残留文件 0 个）
```

第二轮同样 `LEFTOVER_TMP 0`、协程数同为 38（不随取消次数累积；14→38 的差是 tdl 连接池，两次一致）。

修掉的缺陷：取消时以前会**留下 60,817,408 B 的 `.tmp` 半截文件**（`LEFTOVER_TMP 1`）。现在取消=明确放弃：删 `.tmp` 并删对应断点记录；暂停/失败仍保留断点（那两类是有意义的续传）。

## 4. 中文 / 空格 / 超长路径

真实下载（频道 «AI短剧 | 黄果短剧» 图片消息 40216，214,358 B），目标目录长度为 **210 字符**，含中文与空格，文件名按「剧名-集数」：

```
DIR_LEN=210
RESULT  status=completed  completed=1/1  failed=0  totalBytes=214358  downloaded=214358
FILE    金鳞岂是池中物-1.jpg  214358/214358  status=completed
LEFTOVER_TMP 0
```

落盘路径：`D:\tools\_td_r7\超长 路径 测试\第一层 剧集名 含空格\…\层24 补充\金鳞岂是池中物-1.jpg`（214,358 B，一字不差）。

## 5. 启动退出 20 次

每轮：`kvcheck` 预检 → 记录 kv sha256 → 隐藏启动 → 等 5.5s → 对该 pid 的所有窗口发 `WM_CLOSE` → 等退出（超时才强杀并计数）→ 查残留进程 → 再 `kvcheck` + 记录 sha256。

```
#19 exit=True handles=4 6069ms kv=OPEN_OK keys=183 2ms hash BFC0CEF8DA70 -> 41C1EAA9FA43
#20 exit=True handles=4 6043ms kv=OPEN_OK keys=183 1ms hash F761142D8359 -> DB80FE429D25
SUMMARY ok=20/20 forced=0 kvBad=0 residual=0
```

20/20 全部优雅退出（强杀 0），每轮 kv.db 都能重新打开并 `Verify()` 通过（183 keys），哈希每轮变化是正常写入。

## 改动文件

- `internal/download/manager.go`：`Task.ErrorCode` + `setCode`；取消即删 `.tmp`/断点；批量失败沿用首个失败文件的码。
- `internal/download/download.go`：`FileProgress.Code`。
- `main.go`：启动致命错误改原生弹框（`fatalText` / `fatalDialog`），kv 等待 90s→20s。
- `main_test.go`（新增）：弹框文案断言、被独占时必须按时放弃。
- `frontend/src/components/ErrorAlert.tsx`（新增）、`utils.ts`、`ChatListPage.tsx`、`TasksPage.tsx`、`MessagePage.tsx`、`public/style.css`、`index.html`（`?v=45`）。
- `frontend/bindings/...`：重新生成（`errorCode` / `code`）。
