# Phase C4 真样本 runbook（tgsearch 资源子命令）

purpose: 在真实登录态 + 真实索引库上跑一遍 v0.3.0 资源发现链路，逐条留证。
前提：`bin\tgsearch.exe` 已构建（`go build -o bin\tgsearch.exe .\cmd\tgsearch`）；命令在仓库根执行；库路径默认走 `%APPDATA%\TelegramDownloader`，不写死用户名。
纪律：除 `-action crawl/probe` 外都不连 Telegram；`-action crawl` 需要 kv.db 不被 GUI 独占（GUI 退出后再跑，或按第 9 条看 GUI 在跑时的报错样子）。

注意：会话库是 `%APPDATA%\TelegramDownloader\session\kv.db`（**多一层 session**）。`-session-dir` 要指到 `...\session` 这一层；指到上一级或别的目录会直接报 `SESSION_MISSING`，不会新建任何文件（见第 13 条）。

## 0. 帮助与退出码

```
bin\tgsearch.exe -mode resources -action help
```

预期：打印 9 个动作说明 + 退出码表（0 ok / 1 一般失败 / 2 kv.db 被占 / 3 需加入频道 / 4 频道无效 / 5 无法解析 peer），exit=0。

## 1. 列源

```
bin\tgsearch.exe -mode resources -action sources
```

预期：JSON 数组，每项含 `id/kind/ref/title/accessStatus/enabled/retryCount/nextRetryAt/lastErrorKind`。

## 2. 对某个源跑一轮采集（打真样本）

```
bin\tgsearch.exe -mode resources -action crawl -source search:durov
```

预期：`{sourceId,pages,messages,inserted,updated,resources,hints,stopped,nextOffset}`；`stopped` 是 C3 内核的真实取值：`done`（已到最早）/ `page_limit`（撞 20 页上限）/ `msg_limit`（撞 2000 条上限）/ `permission`（私有或无效）/ `flood`（FLOOD_WAIT 重试用尽）/ `error`（其它错误）。权限类失败另带 `accessStatus`/`lastErrorKind`/`error`。

## 3. 同一个源再跑一遍（R2 幂等）

```
bin\tgsearch.exe -mode resources -action crawl -source search:durov
```

预期：`inserted=0`、`resources=0`；`stats` 里 `indexedMessages`/`discoveredResources` 行数不增长（`updated` 视是否有新消息而定）。

## 4. 只读探针（不写资源，只探可读性）

```
bin\tgsearch.exe -mode resources -action probe -source search:durov
```

预期：`{sourceId,ref,chatId,chatKind,peerKind,ok,accessStatus,lastErrorKind}`；失败时退出码 3/4/5 与 `accessStatus`（`join_required`/`invalid`/`unresolvable`）一致。

## 5. 对全部启用的源跑一轮

```
bin\tgsearch.exe -mode resources -action crawl -all
```

预期：数组，每源一个 crawl 结果；某个源权限失败不影响其它源，失败项带 `error`+`accessStatus`。

## 6. 候选池：登记 → 列 → 确认

```
bin\tgsearch.exe -mode resources -action add -ref t.me/durov -note "公开广播频道"
```
```
bin\tgsearch.exe -mode resources -action candidates
```
```
bin\tgsearch.exe -mode resources -action confirm -ref t.me/durov
```

预期：`confirm` 输出 `{ref,sourceId,created,actor:"human",actorRef:<OS 用户名>}`；确认后才出现 `source_channels` 行（不变式 4），且**不写 access_hash**。`-note` 只进 `source_channels.note`，**不占 title**（title 等真 probe 拿到真频道名再写）。

## 7. 统计（含 kv.db 采样，R8 前置）

```
bin\tgsearch.exe -mode resources -action stats
```

预期：五表行数 + `unknownText.total/recent7d` + `sessionKv`。`sessionKv` 四种状态互斥：

- 正常：`size>0`、`sha256Prefix16` 非空、`locked=false`、`skipped=false`
- 被 GUI 独占：`locked=true`（能 stat 到大小，但读不出字节，不崩）
- 没给 `-session-dir` 且用了 `-db`：`skipped=true`、`reason="未指定 -session-dir，未采样"`
- 路径不存在：`skipped=true`、`reason="kv.db 不存在"`

## 8. 清理候选：dry-run → 真删

```
bin\tgsearch.exe -mode resources -action prune
```
```
bin\tgsearch.exe -mode resources -action prune -confirm
```

预期：第一次 `applied=false` + 待清理行数 + 样本；第二次 `applied=true`，并写 `maintenance_log(op='prune', actor='human')`。

## 9. GUI 在跑时的报错样子（R8）

GUI（telegram-downloader.exe）开着时：

```
bin\tgsearch.exe -mode resources -action crawl -source search:durov
```

预期：stderr 出现 `kv.db LOCKED（GUI 正在运行）`，JSON 里 `status:"RESOURCE_LOCKED"`、`error` 同句，**exit=2**；不重试、不回落快照、不建第二个 bolt 连接。GUI 关掉后同一命令应正常返回。

## 10. 备份 / 恢复校验（R7）

```
bin\tgsearch.exe -mode resources -action stats
```
```
copy "%APPDATA%\TelegramDownloader\search_index.db" "%APPDATA%\TelegramDownloader\backup\search_index-manual.db"
```
```
bin\tgsearch.exe -mode resources -action stats -db "%APPDATA%\TelegramDownloader\backup\search_index-manual.db"
```

预期：备份副本上的五表行数与源库一致（`dbPath` 指向副本）；`copy` 前后源库行数不变，说明 stats 是只读。注意这条给了 `-db` 却没给 `-session-dir`，所以 `sessionKv.skipped=true`（这是预期，不是错误）。

## 11. 用临时库完全隔离（不动 %APPDATA%）

```
bin\tgsearch.exe -mode resources -action stats -db "%TEMP%\si-probe\index.db"
```
```
bin\tgsearch.exe -mode resources -action add -db "%TEMP%\si-probe\index.db" -ref t.me/durov -note probe
```
```
bin\tgsearch.exe -mode resources -action confirm -db "%TEMP%\si-probe\index.db" -ref t.me/durov
```

预期：全程只写 `%TEMP%\si-probe\index.db`；给了 `-db` 时不读不写 `%APPDATA%`（`crawl` 还要额外给 `-session-dir`，否则报 `给了 -db 时必须同时给 -session-dir` 并 exit=1）。

## 12. 真采集但会话库另取一份（不动 GUI 那份）

```
bin\tgsearch.exe -mode resources -action crawl -db "%TEMP%\si-probe\index.db" -session-dir "%APPDATA%\TelegramDownloader\session" -source search:durov
```

预期：GUI 未运行时可正常采集，写入只发生在 `%TEMP%\si-probe\index.db`；GUI 运行时按第 9 条 exit=2。

## 13. 会话库指到上一级（不含 kv.db 的目录）：必须报 SESSION_MISSING，且不新建文件（R4-1）

```
bin\tgsearch.exe -mode resources -action crawl -db "%TEMP%\si-probe\index.db" -session-dir "%APPDATA%\TelegramDownloader" -source search:durov
```
```
dir "%APPDATA%\TelegramDownloader\kv.db"
```

预期：stderr `会话库不存在：…\TelegramDownloader\kv.db（-session-dir 应指向含 kv.db 的目录，通常是 %APPDATA%\TelegramDownloader\session）`，JSON `status:"SESSION_MISSING"`，**exit=1**；第二条 `dir` 报「找不到文件」，说明那次调用**没有**新建 `kv.db`。正确写法见第 12 条。

## 14. 会话库存在但没有登录态：必须报 AUTH_REQUIRED，且不发任何请求（R4-1）

在没用 GUI 登录过的目录上（临时空目录里放一个空 kv.db）：

```
bin\tgsearch.exe -mode resources -action crawl -db "%TEMP%\si-probe\index.db" -session-dir "%TEMP%\si-probe\session" -source search:durov
```

预期：stderr `会话库内没有 auth key：请先用 GUI 登录（登录成功后可直接重跑本命令）`，JSON `status:"AUTH_REQUIRED"`，**exit=1**，且不建 client、不发 RPC。

## 15. 旧搜索模式回归（OMIYRA 现用口）

```
bin\tgsearch.exe -global -kind media -batch "%TEMP%\req.json" -jobs 2
```
```
bin\tgsearch.exe -chat durov -q 测试 -limit 5
```

预期：与 v0.2.4 完全同形（`{chatId,chatTitle,hits,hasMore,kind,meta,query,scanned,total}`）；`-mode` 留空即老路径。
