# Phase41 片库对账与相册整组

## 这一版解决什么

片库（本地索引）越用越像一个「片源目录」，但有两处一直很别扭：

1. **「已下载」不可信**：记录说下完了，文件却被手动挪走、改名或删了。
   片库仍然标「已下载」，秒传仍然拿这条路径去认领，用户点下载反而什么都不发生。
2. **相册散着**：一条相册（`groupedId != 0`）在片库里是一行一张图，
   想整组下载得一张张勾；相册多的时候列表全是碎片。

## 做了什么

### 1. 本地文件对账（`file_missing`）

- 迁移 **v7**：`download_history` 追加 `file_missing INTEGER NOT NULL DEFAULT 0`。
- `HistoryRecord.FileMissing`；`History.List` 读出来，历史页据此显示「文件已不在」。
- `store.VerifyLocalFiles(ctx, limit)`（默认上限 5000）：
  - 正向扫 `status='completed'`：路径 `os.Stat` 不存在 → 标 `file_missing = 1`；
  - 反向扫 `file_missing = 1`：文件又回来了 → 标回 0（`restored`）；
  - 返回 `VerifyResult{Checked, Missing, Restored}`，同一条只计一次。
- 秒传与「已下载」都跳过丢失记录：
  - `History.PathsByDoc` 增加 `AND file_missing = 0`；
  - 片库 `Index.Search` 的 `saved_path` 子查询同样加条件。
  于是文件没了以后，这条会重新变成「未下载」，可以正常再下一次。
- 服务层 `HistoryService.VerifyFiles()`；前端 `history.verifyFiles()`。

### 2. 入口

- 片库头部「核对本地文件」；历史记录页头部同样的按钮。
- 结果用一条提示回报：`核对完成：查了 N 条，丢失 M 条，恢复 K 条`。
- 历史页对丢失记录显示黄色「文件已不在」徽标（`title` 里给原路径）。

### 3. 相册整组

片库列表不再逐条平铺相册，而是先分组再渲染（`groupRows`）：

- 同一会话、同一 `groupedId` 的条目收成一组，默认折叠成**一行**：
  `相册 N 项 · 首个文件名`，右侧显示整组总大小、时间、「已下载 k/N」。
- 点这一行 = 整组勾选/取消（`toggleMany`）；勾选框同上。
- 「展开 N / 收起」只展开成员行，展开后的成员行缩进一级、保留自己的勾选框，
  单张也能单独下。
- 只有 1 条的「相册」不折叠，就当普通行处理。
- 单条渲染抽成 `LibRow`，相册汇总行与成员行共用同一套元信息样式。

## 验证

- 单测 `internal/store/verify_test.go`（`TestVerifyLocalFilesMarksMissingAndRestores`）：
  一个存在的文件 + 一个被删的文件 → `Checked=2 Missing=1`；丢失那条 `PathsByDoc` 不命中、
  存在那条命中；把文件写回去再核对 → `Restored=1 Missing=0` 且秒传恢复命中。
  `go test ./internal/store/` 通过。
- 真机（真实库副本，`TD_GUI_DATA_DIR` 方式 + 临时 `cmd/verify41`，验完已删）：
  `核对结果: 查了=2 丢失=1 恢复=0`、丢失文件秒传命中 0、存在文件命中 1，验证记录已清理。
- 正式库启动后迁移到 v7（`schema_migrations` 1–7，`download_history` 末尾出现 `file_missing`），
  进程正常运行；`npx tsc --noEmit` 通过；`bin\telegram-downloader.exe` 已重建。

## 已知边界

- 对账上限 5000 条/次，超出的下次再跑（分两次按钮点即可覆盖）。
- 只核对 `completed` 记录；`canceled`/`failed` 本来就不代表本地有文件。
- 相册分组按「同会话 + 同 groupedId」，跨会话同一相册不会合并（Telegram 里也不会）。
- 片库「已下载」只认路径存在与否，不校验文件内容是否被替换。
