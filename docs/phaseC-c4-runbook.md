# Phase C 真样本 runbook（tgsearch 资源子命令，最终版）

purpose: 在真实登录态 + 真实索引库上跑一遍 v0.3.0 资源发现链路，逐条留证。本文件覆盖 C4 → R6 的全部整改与 C5 的 phase 语义，命令可直接粘。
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

**从 R5 起，`accessStatus` 是「从库里读回来的最终值」，不是内存值**——也就是说 JSON 里出现 `accessStatus:"readable"` 就证明它已经写进 `source_channels` 了（可用第 1 条交叉验证）。

## 3. 同一个源再跑一遍（R2 幂等）

```
bin\tgsearch.exe -mode resources -action crawl -source search:durov
```

预期：`inserted=0`、`resources=0`；`stats` 里 `indexedMessages`/`discoveredResources` 行数不增长（`updated` 视是否有新消息而定）。

## 4. 只读探针（不写资源，会写访问结论）

```
bin\tgsearch.exe -mode resources -action probe -source search:durov
```

预期：`{sourceId,accessStatus,lastErrorKind,peerKind,chatId,title,messages,error}`；失败时退出码 3/4/5 与 `accessStatus`（`join_required`/`invalid`/`unresolvable`）一致。

**probe 从 R5 起也落库**：它是「用户去 GUI 加入频道后重新确认」的手段，探通了就把 `access_status=readable`、`enabled=1` 写回去（否则 join_required 的源永远 enabled=0，永远没人重探）。探针只读消息、不写资源与断点。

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

## 16. 邀请链接：add / confirm 阶段就拒，且一行不写（R5-2）

```
bin\tgsearch.exe -mode resources -action add -db "%TEMP%\si-probe\index.db" -ref "t.me/+AbCdEf12345"
```
```
bin\tgsearch.exe -mode resources -action confirm -db "%TEMP%\si-probe\index.db" -ref "t.me/+AbCdEf12345"
```
```
bin\tgsearch.exe -mode resources -action candidates -db "%TEMP%\si-probe\index.db"
```

预期：两条都**exit=1**，stderr 一行 `邀请链接本期不支持：请先在 GUI 里加入该频道，再用 username 或带消息号的私有链接登记`，JSON `{"status":"INVITE_UNSUPPORTED","refKind":"invite",…}`。第三条应输出 `[]`——`candidate_channels` 与 `source_channels` 都没有新增行（不能把邀请链接收成 `username` 再等 crawl 报 `join_required`，那等于先建一个假源）。

`t.me/joinchat/<hash>` 同样是邀请链接，行为一致。

## 17. 私有链接的两种形态（R5-3）

不带消息号（以前会被当「非法链接」）：

```
bin\tgsearch.exe -mode resources -action crawl -db "%TEMP%\si-probe\index.db" -session-dir "%APPDATA%\TelegramDownloader\session" -source search:privA
```

带消息号：

```
bin\tgsearch.exe -mode resources -action crawl -db "%TEMP%\si-probe\index.db" -session-dir "%APPDATA%\TelegramDownloader\session" -source search:privB
```

两个源分别登记（先 `-action add -ref t.me/c/<chatid>` 与 `-action add -ref t.me/c/<chatid>/<msgid>`，再 `confirm`）后，预期：

- 两种形态都映射到同一个会话：`chatID = -(1000000000000 + <chatid>)`（标记 ID 口径，与 GUI 侧一致），走同一个 acquirePeer / resolvePeer；
- 解析得到 → 正常采集，`accessStatus:"readable"`、`enabled=1`；
- 解析不到 → **exit=5**、`accessStatus:"unresolvable"`、`lastErrorKind:"unresolvable"`、`retryCount=1`、`nextRetryAt` 非空；
  > 说明：v3 起 `access_status` 枚举补齐了 `unresolvable` / `stale_hash`（见第 19 节），所以状态直接落 `unresolvable`，不再退化成 `unknown`——`unknown` 只表示「还没探过」，不能用来记「探过但解析不到」。
- 只有「链接形态本身非法」（`t.me/c/abc`、`t.me/c/0`、`t.me/c/`）才 `accessStatus:"invalid"` + **exit=4**。

全程不读也不写 `source_channels.access_hash` / `candidate_channels.access_hash`（库内 hash 只做诊断）。

## 18. 访问结论确实落库（R5-1）：crawl 前后看 `-action sources`

失败样本（私有频道没加入）：

```
bin\tgsearch.exe -mode resources -action crawl -db "%TEMP%\si-probe\index.db" -session-dir "%APPDATA%\TelegramDownloader\session" -source search:privC
bin\tgsearch.exe -mode resources -action sources -db "%TEMP%\si-probe\index.db"
```

预期（这是 r3 的 R4/R5 判据，以前**根本没落库**、库里一直是 `unknown/enabled=1/retry=0`）：

| 情况 | JSON `accessStatus` | 库里 `access_status` | `enabled` | `retryCount` | `nextRetryAt` |
| --- | --- | --- | --- | --- | --- |
| 采集成功 | readable | readable | 1 | 0（清零） | 空（清空） |
| 需加入（`CHANNEL_PRIVATE`，如未加入的 megagroup） | join_required | join_required | **0** | 不动 | 空 |
| 邀请链接（crawl 防御分支，正常走不到） | invalid | invalid | 保持 | +1 | 1h/6h/24h/72h，第 4 次后空 |
| 解析不到 | unresolvable | unresolvable | 保持 | +1 | 1h/6h/24h/72h，第 4 次后空 |
| 链接非法 / 频道没了 | invalid | invalid | 保持 | +1 | 1h/6h/24h/72h，第 4 次后空 |
| FLOOD_WAIT / 网络抖动 | （不出现） | 不变 | 不变 | 不变 | 不变 |

成功那一行最值得看：先让某个源 `join_required`（enabled=0），去 GUI 加入后跑 `-action probe`，再 `-action sources`，应看到它回到 `accessStatus:"readable"`、`enabled:true`。

**写库失败不许静默（R6-2）**：任何 `access_status / last_error_* / retry_count / next_retry_at / enabled` 的更新一旦失败（例如库被锁、CHECK 不接受该值），CLI 立刻 **exit 1** 并输出 `status:"SOURCE_STATUS_NOT_PERSISTED"`，不会再用内存值假装成功。看到这个状态说明「结论没写进库」，先查库再看结论。

## 19. v3 迁移 + 三类新枚举（R6）

v0.3.0 未发布时补齐三处 CHECK，做一次 `schemaVersion 2 → 3` 的迁移（SQLite 改 CHECK 必须重建表）：

| 表 | 列 | v2 允许 | v3 允许（新增加粗） |
| --- | --- | --- | --- |
| `source_channels` | `access_status` | unknown / readable / join_required / private / invalid | unknown / readable / join_required / **unresolvable** / **stale_hash** / invalid / private |
| `indexed_messages` | `parse_status` | pending / parsed / skipped / failed | pending / parsed / skipped / failed / **needs_review** / **skipped_listing** |
| `candidate_channels` | `ref_kind` | '' / username / private_id | '' / username / private_id / **invite** |

`parse_status` 的落库映射（`parseStatusOf`，唯一一份）：

| 分类 | parse_status |
| --- | --- |
| video / audio / document / photo | `parsed` |
| unknown_text | `needs_review`（疑似清单、证据不足，待人工复核） |
| text_listing | `skipped_listing`（线索进 `listing_hints`） |
| text_note | `skipped_listing`（确认不是清单） |
| webpage | `skipped` |

`text_listing` 与 `text_note` 落库值相同，靠 `listing_hints` 有没有这一行区分：

```sql
SELECT m.message_id,
       CASE WHEN h.message_id IS NOT NULL THEN 'text_listing'
            WHEN m.parse_status = 'needs_review' THEN 'unknown_text'
            WHEN m.parse_status = 'skipped_listing' THEN 'text_note'
       END AS class
  FROM indexed_messages m
  LEFT JOIN listing_hints h
         ON h.source_id = m.source_id AND h.message_id = m.message_id;
```

迁移验证（**先复制一份库再验，不要直接拿 GUI 那份试**）：

```
copy "%APPDATA%\TelegramDownloader\search_index.db" "%TEMP%\si-probe\migrate.db"
bin\tgsearch.exe -mode resources -action stats -db "%TEMP%\si-probe\migrate.db"
bin\tgsearch.exe -mode resources -action stats -db "%TEMP%\si-probe\migrate.db"
bin\tgsearch.exe -mode resources -action sources -db "%TEMP%\si-probe\migrate.db"
```

预期：

1. 第一次 stats 的 `schemaVersion` 从 2 变 **3**，同目录多出一份 `search_index.pre-v3.<YYYYMMDD-HHMMSS>.db`（`VACUUM INTO` 快照，独立可打开，版本仍是 2）；**第二次不再生成第二份备份**（幂等）。
2. `tables` 里的各项计数与迁移前一致（行数一个不少：重建表用影子表 + `INSERT SELECT` + 改名 + 重建索引）。迁移前用任意只读工具记一份各表行数，迁移后逐个对。
3. `-action sources` / `-action stats` 行为照旧（字段没变）。
4. 新枚举能写：跑 `-action crawl` 解析不到的私有链接，`-action sources` 里能看到 `accessStatus:"unresolvable"`；文本类消息的 `parse_status` 会出现 `needs_review` / `skipped_listing`。
5. 旧二进制门禁：拿 v2 版 `tgsearch.exe` 打开这个 v3 库 → 立刻失败（`库结构版本 3，程序支持到 2`），不会半懂不懂地读写。回退只能用第 1 步那份 `pre-v3` 备份（或 GUI 自带备份）。

## 20. 采集进度 `crawl_state.phase` 怎么看（C5-1）

`phase` 记录这一轮采到哪一步，**不是**访问结论（后者在 `source_channels.access_status`）。撞上单轮上限时它落 `partial` 而不是留在 `running`——`running` 只用于「页事务正在推进」。

| `stopped` | `crawl_state.phase` | `next_offset` |
| --- | --- | --- |
| `done` | `idle` | 已到频道最早（下一轮探到底即 done） |
| `page_limit`（20 页） | `partial` | 第 21 页首条的上界，续采从这里起 |
| `msg_limit`（2000 条） | `partial` | 第 2001 条的上界 |
| `flood` / `permission` / `error`（含网络） | `error` | 不前进，下一轮重试同一页 |

想直接看库里的值（任意 SQLite 只读工具打开索引库即可，`tgsearch` 不打印这一列）：

```sql
SELECT source_id, phase, next_offset, scanned, updated_at, note FROM crawl_state;
```

判据：一条 `stopped=page_limit` 的源，跑完之后 `phase` 必须是 `partial`、`next_offset` 等于那次输出的 `nextOffset`；再跑一轮（没有新料时）应变成 `idle`，且第二次取页的 offset 等于上一次的 `nextOffset`（不从 0 重来）。



