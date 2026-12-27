# Phase43 治理定时巡检 + 巡检提醒

本次把 Phase42 的「库治理」从「用户想起来才点一下」变成常驻体检：客户端自己按间隔扫一遍，结果落库留痕，一旦发现比以前更糟（多出重复副本、多出孤儿文件、多出丢失记录）就在界面上提醒一次。

## 为什么要做

Phase42 的治理页是一次性的：点「开始体检」才有结论，关掉窗口就没了。实际使用里盘上出问题都是慢慢积累的——秒传留下的副本、下载目录里手动改名剩下的孤儿、被挪走的成片。用户不会每天主动去点，所以体检必须自己跑，并且只在「变差」时打扰人。

## 后端

### 表结构（迁移 v8）

```sql
CREATE TABLE governance_runs (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    at                INTEGER NOT NULL,
    manual            INTEGER NOT NULL,   -- 1=用户手动点，0=定时巡检
    index_entries     INTEGER NOT NULL,
    downloaded_files  INTEGER NOT NULL,
    downloaded_bytes  INTEGER NOT NULL,
    missing_files     INTEGER NOT NULL,
    dup_groups        INTEGER NOT NULL,
    reclaimable_bytes INTEGER NOT NULL,
    orphans           INTEGER NOT NULL,
    orphan_bytes      INTEGER NOT NULL,
    scanned           INTEGER NOT NULL,
    dir               TEXT    NOT NULL
);
CREATE INDEX idx_governance_runs_at ON governance_runs(at);
```

`AppendGovRun` 写入后只保留最近 50 条，避免这张表无限长大。

### 设置项

`store.Settings` 新增 `GovernanceAuto *bool`（缺失视为开启）与 `GovernanceIntervalHours int`（默认 6，超过 168 或 ≤0 回落 6）。取值走 `GovernanceAutoOn()` / `GovernanceInterval()`，`normalize` 里做同样修正，所以老配置文件不需要迁移。

### 服务

`GovernanceService` 拆成两层：

- `analyze()`：只扫盘算结果，不落库不回调（Phase42 的逻辑原样搬过来）。
- `run(manual)`：`analyze()` → 读上一条巡检记录当基线 → `AppendGovRun` → 缓存结果 → `Notify` 事件 → 仅在**非手动**且**有上一条基线**且重复组/孤儿/丢失任一项有正增量时 `Alert`。

对外的入口是 `Analyze()`（手动）、`RunAuto()`（定时）、`Last()`（拿缓存，页面重进不用重扫）、`Runs(limit)`。事件有两个：`governance:run`（每次巡检后刷新页面数据）、`governance:alert`（只在变差时发）。

### 启动后的定时循环

`main.go` 里起一个 goroutine：启动后先睡 45 秒（避开启动时扫盘的 IO 高峰），之后每轮「读设置 → 开着就 `RunAuto()` → 睡 `GovernanceInterval()`」。改设置下一轮生效，不需要重启。

## 前端

- 治理页顶部加「定时巡检」勾选 + 间隔下拉（3/6/12/24 小时）+ 说明「只读，不会动任何文件」；改动先本地生效再写设置，写失败回读。
- 底部加「巡检记录」列表：时间、手动/定时徽标、重复组数、可回收字节、孤儿、丢失、扫了多少文件。
- 进页面时先问 `governance.last()`：有缓存就直接铺上次结果，没有才真扫，避免每次切页都扫一遍盘。
- 页面订阅 `governance:run`，开着的时候巡检完自动刷新。
- App 级订阅 `governance:alert`，屏幕底部弹一条横幅：`库巡检：<message>`，带「去治理」和「知道了」。

## 验证

- 单测 `TestRunAutoAlertsOnlyWhenWorse`：第一次无异常不提醒；放入一个孤儿文件 + 一组重复副本后第二次提醒，增量 `NewOrphans=1 / NewDupGroups=1` 且文案非空；第三次无变化不再提醒；`Last()` 有缓存；`Runs(10)` 落 3 条且最近一条 `Manual=false`。
- `TestSettingsRoundTrip` 补充 `GovernanceIntervalHours: 6` 的默认修正。
- `go test ./internal/store/ ./internal/service/` 全绿；`go build ./...`、`wails3 generate bindings -clean -ts -i`、`npx tsc --noEmit` 均通过。
- 真机：重建 `bin\telegram-downloader.exe`（51,146,240 B）启动后**不做任何点击**，等 46 秒只读查 `history.db`：
  - `schema_migrations` = 1…8；
  - `governance_runs` 出现 1 行 `manual=0`，`index_entries=5516`，`downloaded_files=0`，`scanned=0`（下载目录当前为空）。

  说明定时循环真的跑了、`v8` 迁移真的落了、结果真的落了库。

## 已知边界

- 巡检只读，不会自动删任何东西；删除仍然只能在治理页手动确认。
- 孤儿判定只比路径字符串（Phase42 遗留），用户手动改名的那份仍会被当成孤儿——先跑「核对本地文件」再清理。
- 提醒只在「变差」时弹，且每次运行最多一条，不会刷屏；关掉开关后定时巡检停，手动体检照旧。
