# 真实账号 E2E 验证记录（接力说明第 3–5 步）

整理日期：2026-12-12
工程：`D:\tools\telegram-downloader`（分支 master，工作区仍有未提交改动，全程未 reset / 未清理）

## 一、测试环境

| 项目 | 值 |
| --- | --- |
| tdata 来源 | `D:\Telegram Desktop\tdata`（含 `key_datas`，无需本地口令） |
| 测试账号 | `5805061762`（DC 5）；另有 `8383643692` 未使用 |
| 隔离数据目录 | `%TEMP%\TDfresh\data`（`TD_GUI_DATA_DIR`） |
| 下载目录 | `%TEMP%\TDfresh\downloads`（`TD_GUI_DOWNLOAD_DIR`） |
| 默认目录 `%APPDATA%\TelegramDownloader` | 全程未读写，mtime 保持 9:18–9:20 |
| 构建产物 | `bin\telegram-downloader.exe`，48,531,968 字节 / 11:01:37（修复后） |

认证数据（session、账号信息）未写入 Git、日志或本记录。

## 二、结论总览

| 验证项 | 结果 |
| --- | --- |
| Desktop Session 导入（读账号列表 → 选择账号 → 进入会话） | 通过 |
| 杀进程重启后 session 自动恢复直达会话列表 | 通过 |
| 频道消息分页（游标持续推进、无重复） | 通过 |
| 小文件完整下载（51.0 KB） | 通过 |
| 大文件中途取消 + `.tmp` 清理 | 通过 |
| 历史记录三种状态落库（成功 / 已取消 / 失败+原因） | 通过 |
| 下载进度、速度、剩余时间来自真实回调 | 通过 |

**本轮发现并修复一个阻断级缺陷：此前所有下载必然失败。**

## 三、缺陷：`ResolveMedia` 单条消息解析恒失败

现象：任意文件点下载，任务页立刻「失败 / 消息不存在或已被删除」，toast「下载失败：没有可下载的文件」。

根因在 `internal/telegram/resolve.go`：原实现用 `api.MessagesGetHistory` 配 `OffsetID = messageID+1`、`MaxID = messageID` 取单条消息。查 gotd v0.140.0 生成代码，`MessagesGetHistoryRequest.MaxID` 是**排他上界**（只返回 ID 严格小于 max_id 的消息），传 `MaxID = messageID` 恰好把目标消息排除在外，因此单条解析 100% 落空。

修复：改为按 ID 直接查询——频道用 `api.ChannelsGetMessages`（`Channel` 取自 `inputPeer.(*tg.InputPeerChannel)` 的 ChannelID / AccessHash），其余用 `api.MessagesGetMessages`，请求体 `ID: []tg.InputMessageClass{&tg.InputMessageID{ID: messageID}}`。

验证：`gofmt -l` 无输出、`go build ./...`、`go vet ./...`、`go test -count=1 ./internal/telegram/...` 全通过；`wails3 task build` 重新构建后 E2E 复测下载成功。

> 该改动属于打通下载的必要修复，但**尚未提交、也未获你确认**，见第七节。

## 四、逐项实测记录

### 1. 导入与恢复
走正式 UI 流程「导入桌面会话」→ 填 tdata 路径 → 读出账号列表（5805061762 / 8383643692，DC 5）→ 选 5805061762 → 直接进入真实会话列表（13 个会话，带置顶与未读计数）。结束进程后重启，无需任何输入即自动恢复到会话列表。

### 2. 分页
进入「破解站—破解软件分享通道」(`@se888888888`) 与「掘徒日記華粉紅交流群」(`@hotchinianews`)，多次滚动确认日期从 12/11 11:26 向前推进到更早消息，底部「加载更多消息」可继续拉取，未见重复条目。

### 3. 完整下载
「掘徒日記華粉紅交流群」内 `6118579258943803865.jpg`（51.0 KB）：任务页先出现 `下载中 0 B / 51.0 KB`，磁盘出现 `*.jpg.tmp`，完成后显示 `51.0 KB / 51.0 KB 100%`、toast「下载完成：1 个文件」，落盘 52,204 字节，`.tmp` 已被重命名为最终文件名。

### 4. 取消与清理
复制频道内 `多邻国6.108.3-china登录解锁永久会员.apk`（369.2 MB）：开始后任务页实时显示 `2.0 MB / 369.2 MB 1% 26.3 MB/s 剩余 14 秒`——进度、速度、ETA 均为真实回调；下载至 `83.0 MB / 369.2 MB 22%` 点「取消」，任务与文件同时变为「已取消」并显示红色「下载已取消」提示条。随后核对下载目录：**仅剩此前完成的 jpg，`.tmp` 已被删除**，无残留半成品。

注意：这是「取消即丢弃临时文件」，不是字节级断点续传；中断后需重新下载，与接力说明的定位一致。

### 5. 历史记录
历史页 3 条，状态与来源信息完整：
- `多邻国6.108.3-...apk` — 破解站频道，369.2 MB，已取消
- `6118579258943803865.jpg` — 掘徒群，51.0 KB，成功（带「定位」按钮）
- `Momi记账1.7.0....apk` — 破解站频道，0 B，失败，附红色原因「消息不存在或已被删除」（修复前那次失败）

## 五、证据截图

`docs/evidence/` 下：
- `E2E-会话列表.png` — 导入后真实会话列表
- `E2E-选择文件.png` — 勾选 369.2 MB 文件、下载目录已设置
- `E2E-下载中.png` — 真实进度 / 速度 / ETA
- `E2E-已取消.png` — 取消后状态与提示
- `E2E-下载完成.png` — 小文件 100% 完成
- `E2E-历史记录.png` — 三种状态历史

## 六、尚未验证（未做即未做）

1. 大文件（数百 MB）**完整下载到 100%**：只验证了取消路径，未跑完 369 MB 全量。
2. 文件名冲突处理（同名文件已存在时的行为）。
3. 异常路径：磁盘空间不足、网络中断、取消后立即重下的状态复用。
4. 多选批量下载（一次勾多个文件）与退出登录 / 切换账号。

## 七、待你决定

1. `internal/telegram/resolve.go` 的修复是否接受？接受则建议单独一次提交（提交信息可写 `fix(telegram): resolve single message by ID instead of history MaxID`）。
2. 工作区仍有 36 项未提交改动（含本轮新增的 `docs/`），是否现在整理成提交，还是继续往下做功能。
3. 下一阶段优先级：把上面「尚未验证」补齐，还是推进新功能（如断点续传 / 批量下载 / 按会话批量勾选）。

## 八、环境备注

本机 CU（虚拟桌面 / 主桌面接管）均不可用：Windows 账户为空密码，RDP 登录失败，PIP 虚拟桌面起不来；WebView2 窗口的 UIA 子树为空，Wails 又覆盖了 `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS`，CDP 调试端口开不出来。本轮 UI 操作改用自写 PowerShell + Win32 P/Invoke 脚本（`click / type / key / wheel / shot`）完成，脚本放在临时目录，未进入工程。