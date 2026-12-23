# Phase36：「清理已结束」不再连已暂停的任务一起删

## 现象

任务页点「清理已结束」后，已暂停（含重启还原的 `resume-*` 卡）的任务也一起没了。

## 根因

`Manager.ClearFinished` 只保留 `running` / `pending`，其余一律从 `m.tasks`、`m.order` 里删掉——
`paused` 被当成「已结束」。前端按钮的可用条件也是「存在非 running/pending 的任务」，所以只有暂停任务时按钮仍然可点。

## 改法

1. 后端 `ClearFinished` 改为只删 `completed` / `failed` / `canceled`（新增 `isFinishedStatus`），
   `running` / `pending` / **`paused` 全部保留**——暂停卡带着断点，点「全部继续」还能接着下。
2. 任务卡真被删掉时，顺手清掉它残留的断点记录与 `.tmp`（新增 `dropPartialsOf`）。
   否则重启后 `RestoreResumable` 又会按断点还原出一张同名「已暂停」的空卡，变成新的困惑。
   还原卡的 ID 是 `resume-<shortHash(TaskID)>`，所以比对时两种形式都认；没有 `TaskID` 的老断点不碰。
3. 前端「清理已结束」按钮：只存在 `completed` / `failed` / `canceled` 时才可用，
   并加了 tooltip 说明「只清结束的，暂停的会留着」。

## 测试

`TestClearFinishedKeepsPausedTasks`（`go test ./internal/download` 全绿）：

- 两张还原卡，一张改成 `failed`，一张保持 `paused`；
- `ClearFinished()` 返回 1；
- 剩余任务 = 1 张 `paused` 卡；断点表只剩 `task-paused`；
- 暂停任务的 `.tmp` 还在，已失败任务的 `.tmp` 被清掉。

## 对已经误删的任务

被旧版本误删的只是内存里的任务卡，断点记录当时并没有被删；更新后重启客户端，
`RestoreResumable` 会把这些断点重新还原成「已暂停」卡，点「全部继续」即可接着下。
