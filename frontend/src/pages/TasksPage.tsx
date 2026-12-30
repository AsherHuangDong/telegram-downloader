// 下载任务页：实时展示任务与逐文件进度。
import {useEffect, useRef, useState} from "react";
import {dialogs, downloads} from "../api";
import type {Task} from "../api";
import {ErrorAlert} from "../components/ErrorAlert";
import {errorMessage, formatEta, formatSize, formatSpeed} from "../utils";

const STATUS_TEXT: Record<string, string> = {
    pending: "排队中",
    downloading: "下载中",
    running: "下载中",
    completed: "已完成",
    failed: "失败",
    canceled: "已取消",
    paused: "已暂停",
};

export function TasksPage({
    tasks,
    onRefresh,
}: {
    tasks: Task[];
    onRefresh: () => void;
}) {
    const [error, setError] = useState("");
    // 单文件重试的两份行内状态：正在请求的按钮、上一次请求失败的原因。
    // 之前只把错误放进页头那条提示里，用户视线在任务卡中间时根本看不到，
    // 点了没变化，体感就是「重试这个按钮坏了」。
    const [retrying, setRetrying] = useState<Record<string, boolean>>({});
    // 「重试全部失败」在请求途中：按钮禁用并显示「重试中…」。
    // 后端重试是一瞬间把整组行重置成排队中，这期间连点会排进两次重试，
    // 界面上表现为失败数忽上忽下，所以这里直接挡住第二次点击。
    const [retryingAll, setRetryingAll] = useState<Record<string, boolean>>({});
    const clearRetryingAll = (taskId: string) => {
        setRetryingAll((prev) => {
            if (!prev[taskId]) {
                return prev;
            }
            const next = {...prev};
            delete next[taskId];
            return next;
        });
    };
    const [rowError, setRowError] = useState<Record<string, string>>({});
    const rowKey = (taskId: string, chatId: number, messageId: number) =>
        `${taskId}:${chatId}:${messageId}`;
    // 本地乐观状态：点了暂停/继续立刻改界面，不等后端把当前分片写完再推事件。
    const [overrides, setOverrides] = useState<Record<string, string>>({});
    const statusOf = (t: Task) => overrides[t.id] ?? t.status;

    // 续传的一瞬间后端会把文件列表和字节数清零重算，界面别跟着跳成 0 B / 0 B，
    // 先拿上一次的数值顶着，等新数据到了自然覆盖。
    const lastKnown = useRef<
        Record<string, {downloaded: number; total: number; files: Task["files"]}>
    >({});
    useEffect(() => {
        for (const t of tasks) {
            if (t.totalBytes > 0) {
                lastKnown.current[t.id] = {
                    downloaded: t.downloadedBytes,
                    total: t.totalBytes,
                    files: t.files,
                };
            }
        }
    }, [tasks]);

    // 乐观值兜底：后端状态若迟迟对不上（比如刚好自己结束了），限时撤掉，免得界面卡住。
    const setOverride = (ids: string[], status: string) => {
        if (ids.length === 0) {
            return;
        }
        setOverrides((prev) => {
            const next = {...prev};
            for (const id of ids) {
                next[id] = status;
            }
            return next;
        });
        window.setTimeout(() => {
            setOverrides((prev) => {
                let changed = false;
                const next = {...prev};
                for (const id of ids) {
                    if (next[id] === status) {
                        delete next[id];
                        changed = true;
                    }
                }
                return changed ? next : prev;
            });
        }, 6000);
    };

    // 后端状态一到就撤掉对应的乐观值。
    useEffect(() => {
        setOverrides((prev) => {
            let changed = false;
            const next = {...prev};
            for (const t of tasks) {
                if (!next[t.id]) {
                    continue;
                }
                if (
                    t.status === next[t.id] ||
                    ["completed", "failed", "canceled"].includes(t.status)
                ) {
                    delete next[t.id];
                    changed = true;
                }
            }
            return changed ? next : prev;
        });
    }, [tasks]);

    useEffect(() => {
        // 页面挂载时拉一次全量，实时更新靠事件推送。
        downloads.list().catch((err) => setError(errorMessage(err)));
    }, []);

    // 后端已经把这一组切成「下载中/排队中」就解锁重试按钮：此时行与计数都已重置，
    // 卡片走的是正常的下拉进度，不需要再挂着「重试中…」。
    useEffect(() => {
        setRetryingAll((prev) => {
            let changed = false;
            const next = {...prev};
            for (const t of tasks) {
                if (!next[t.id]) {
                    continue;
                }
                if (t.status === "running" || t.status === "pending") {
                    delete next[t.id];
                    changed = true;
                }
            }
            return changed ? next : prev;
        });
    }, [tasks]);

    const cancel = async (taskId: string) => {
        try {
            await downloads.cancel(taskId);
            onRefresh();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const pause = async (taskId: string) => {
        setOverride([taskId], "paused");
        try {
            await downloads.pause(taskId);
            onRefresh();
        } catch (err) {
            setOverrides((prev) => {
                const next = {...prev};
                delete next[taskId];
                return next;
            });
            setError(errorMessage(err));
        }
    };

    const resumeTask = async (taskId: string) => {
        setOverride([taskId], "running");
        try {
            await downloads.resumeTask(taskId);
            onRefresh();
        } catch (err) {
            setOverrides((prev) => {
                const next = {...prev};
                delete next[taskId];
                return next;
            });
            setError(errorMessage(err));
        }
    };

    const pauseAll = async () => {
        const ids = tasks
            .filter((t) => statusOf(t) === "running" || statusOf(t) === "pending")
            .map((t) => t.id);
        setOverride(ids, "paused");
        try {
            const n = await downloads.pauseAll();
            if (n === 0) {
                setError("没有正在下载的任务");
            }
            onRefresh();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const resumeAll = async () => {
        const ids = tasks
            .filter((t) => statusOf(t) === "paused")
            .map((t) => t.id);
        setOverride(ids, "running");
        try {
            const n = await downloads.resumeAll();
            if (n === 0) {
                setError("没有已暂停的任务");
            } else if (n < ids.length) {
                // 漏掉的任务会一直停在「已暂停」，直接说出来，别让人以为点过了。
                setError(`还有 ${ids.length - n} 个任务没能继续，请再点一次「全部继续」`);
            }
            onRefresh();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const remove = async (taskId: string) => {
        try {
            await downloads.remove(taskId);
            onRefresh();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    // 继续任务里所有没下完的文件。
    //
    // 这是兜底入口：不管任务卡停在「失败」还是「已取消」，只要还有没下完的行，
    // 点它就从磁盘断点接着下，不用重新挑文件。之前任务被打成「已取消」后，
    // 行内按钮只认「失败」，界面上就再也找不到继续的办法了。
    const resumeUnfinished = async (taskId: string) => {
        delete lastKnown.current[taskId];
        setOverride([taskId], "running");
        try {
            await downloads.resumeUnfinished(taskId);
            onRefresh();
        } catch (err) {
            setOverrides((prev) => {
                const next = {...prev};
                delete next[taskId];
                return next;
            });
            setError(errorMessage(err));
        }
    };

    const retryFailed = async (taskId: string) => {
        if (retryingAll[taskId]) {
            return;
        }
        // 原地重试：还是这张卡，进度从 0 重新累计，记住的旧百分比要清掉，
        // 否则会显示上一轮失败前的进度。
        delete lastKnown.current[taskId];
        setRetryingAll((prev) => ({...prev, [taskId]: true}));
        // 后端会在同一时刻把行重置成排队中并推快照；状态一到就解锁，
        // 万一事件丢了（比如刚好任务被移除），5 秒后也自动解锁，免得按钮一直禁用。
        const guard = window.setTimeout(() => clearRetryingAll(taskId), 5000);
        try {
            await downloads.retryFailed(taskId);
            onRefresh();
        } catch (err) {
            clearRetryingAll(taskId);
            setError(errorMessage(err));
        } finally {
            window.clearTimeout(guard);
        }
    };

    const retryFile = async (taskId: string, chatId: number, messageId: number) => {
        const key = rowKey(taskId, chatId, messageId);
        setRetrying((prev) => ({...prev, [key]: true}));
        setRowError((prev) => {
            if (!prev[key]) {
                return prev;
            }
            const next = {...prev};
            delete next[key];
            return next;
        });
        delete lastKnown.current[taskId];
        setOverride([taskId], "running");
        try {
            await downloads.retryFile(taskId, chatId, messageId);
            onRefresh();
        } catch (err) {
            setOverrides((prev) => {
                const next = {...prev};
                delete next[taskId];
                return next;
            });
            // 错误既要挂在这一行上（用户正盯着它），也留在页头提示里。
            const msg = errorMessage(err);
            setRowError((prev) => ({...prev, [key]: msg}));
            setError(msg);
        } finally {
            setRetrying((prev) => {
                const next = {...prev};
                delete next[key];
                return next;
            });
        }
    };

    const clearFinished = async () => {
        try {
            const n = await downloads.clearFinished();
            if (n === 0) {
                setError("没有可清理的已结束任务");
            }
            onRefresh();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const openDirectory = async (dir: string) => {
        try {
            await dialogs.openDirectory(dir);
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    return (
        <div className="page tasks-page">
            <div className="page-header">
                <h2>下载任务</h2>
                <div className="header-actions">
                    <button
                        className="btn btn-ghost"
                        disabled={
                            !tasks.some((t) => {
                                const st = statusOf(t);
                                return st === "running" || st === "pending";
                            })
                        }
                        onClick={pauseAll}
                    >
                        全部暂停
                    </button>
                    <button
                        className="btn btn-ghost"
                        disabled={!tasks.some((t) => statusOf(t) === "paused")}
                        onClick={resumeAll}
                    >
                        全部继续
                    </button>
                    <button
                        className="btn btn-ghost"
                        title="只清掉已完成 / 已失败 / 已取消的任务；已暂停的会留着，点「全部继续」还能接着下"
                        disabled={
                            !tasks.some((t) =>
                                ["completed", "failed", "canceled"].includes(
                                    statusOf(t)
                                )
                            )
                        }
                        onClick={clearFinished}
                    >
                        清理已结束
                    </button>
                    <button className="btn btn-ghost" onClick={onRefresh}>
                        刷新
                    </button>
                </div>
            </div>

            {error && <ErrorAlert text={error} onClose={() => setError("")} />}

            {tasks.length === 0 && (
                <div className="empty">还没有下载任务</div>
            )}

            <div className="task-list">
                {tasks.map((task) => {
                    const status = statusOf(task);
                    const remembered = lastKnown.current[task.id];
                    const preparing = task.totalBytes === 0 && !!remembered;
                    const shownDownloaded = preparing
                        ? remembered.downloaded
                        : task.downloadedBytes;
                    const shownTotal = preparing
                        ? remembered.total
                        : task.totalBytes;
                    const shownPercent =
                        shownTotal > 0
                            ? Math.min(
                                  100,
                                  Math.round(
                                      (shownDownloaded / shownTotal) * 100
                                  )
                              )
                            : 0;
                    const running =
                        status === "running" || status === "pending";
                    const paused = status === "paused";
                    const files =
                        task.files && task.files.length > 0
                            ? task.files
                            : preparing && remembered.files
                            ? remembered.files
                            : task.files ?? [];
                    // 失败原因按 error_code 聚合：同一个码只出一行，后面跟条数。
                    // 以前只显示一句「下载失败」，有几个码混在一起时根本看不出是缺文件还是网络。
                    const failReasons = files
                        .filter((f) => f.status === "failed")
                        .reduce<{code: string; count: number}[]>((acc, f) => {
                            const code = (f.code ?? "").trim() || "unknown";
                            const hit = acc.find((x) => x.code === code);
                            if (hit) {
                                hit.count++;
                            } else {
                                acc.push({code, count: 1});
                            }
                            return acc;
                        }, []);
                    // 单文件任务把文件名提到任务行上，避免同一状态出现两次。
                    const single = files.length === 1 ? files[0] : null;
                    // 计数只从行状态推：组头「完成 x/y · 失败 n」、进度条、每行状态必须同一口径。
                    // 后端也按同一口径算（internal/download 的 recount），这里再算一遍是双保险：
                    // 就算收到的是旧快照，界面也不会出现「失败 1」和某行「下载中」并存。
                    const doneCount =
                        files.length > 0
                            ? files.filter((f) => f.status === "completed").length
                            : task.completed;
                    const failCount =
                        files.length > 0
                            ? files.filter((f) => f.status === "failed").length
                            : task.failed;
                    const totalCount =
                        files.length > 0
                            ? Math.max(task.total ?? 0, files.length)
                            : task.total;
                    // 还没下完的行：失败、已取消、已暂停都算，继续时都能接着下。
                    const unfinished = files.filter(
                        (f) => f.status !== "completed"
                    ).length;
                    const title = single
                        ? single.name
                        : files.length > 0
                        ? `${files.length} 个文件`
                        : task.items && task.items.length > 0
                        ? task.items.length === 1
                            ? task.items[0].originalName
                            : `${task.items.length} 个文件`
                        : `${task.total} 个文件`;

                    return (
                        <div key={task.id} className="task-card">
                            <div className="task-head">
                                <div className="task-title">
                                    <span className={`status status-${status}`}>
                                        {STATUS_TEXT[status] ?? status}
                                    </span>
                                    <span className="task-name" title={title}>
                                        {title}
                                    </span>
                                    {!single && (
                                        <span className="task-dir" title={task.dir}>
                                            {task.dir}
                                        </span>
                                    )}
                                </div>
                                <div className="task-actions">
                                    {running && (
                                        <button
                                            className="btn btn-ghost btn-sm"
                                            onClick={() => pause(task.id)}
                                        >
                                            暂停
                                        </button>
                                    )}
                                    {paused && (
                                        <button
                                            className="btn btn-primary btn-sm"
                                            onClick={() => resumeTask(task.id)}
                                        >
                                            继续
                                        </button>
                                    )}
                                    {(running || paused) && (
                                        <button
                                            className="btn btn-ghost btn-sm"
                                            onClick={() => cancel(task.id)}
                                        >
                                            取消
                                        </button>
                                    )}
                                    {!running && !paused && failCount > 0 && (
                                        <button
                                            className={
                                                unfinished === failCount
                                                    ? "btn btn-primary btn-sm"
                                                    : "btn btn-ghost btn-sm"
                                            }
                                            disabled={!!retryingAll[task.id]}
                                            title="重下这一组里所有失败的文件；已完成的不会重下"
                                            onClick={() => retryFailed(task.id)}
                                        >
                                            {retryingAll[task.id]
                                                ? "重试中…"
                                                : "重试全部失败"}
                                        </button>
                                    )}
                                    {!running && !paused && unfinished > 0 && (
                                        <button
                                            className="btn btn-ghost btn-sm"
                                            disabled={!!retryingAll[task.id]}
                                            onClick={() => resumeUnfinished(task.id)}
                                        >
                                            继续未完成
                                        </button>
                                    )}
                                    {!running && !paused && (
                                        <button
                                            className="btn btn-ghost btn-sm"
                                            onClick={() => openDirectory(task.dir)}
                                        >
                                            打开目录
                                        </button>
                                    )}
                                    {!running && !paused && (
                                        <button
                                            className="btn btn-ghost btn-sm"
                                            onClick={() => remove(task.id)}
                                        >
                                            移除
                                        </button>
                                    )}
                                </div>
                            </div>

                            <div
                                className={`progress-bar${
                                    failCount > 0 ? " has-failed" : ""
                                }`}
                            >
                                <div
                                    className={`progress-fill${
                                        failCount > 0 ? " is-failed" : ""
                                    }`}
                                    style={{width: `${shownPercent}%`}}
                                />
                            </div>

                            <div className="task-stats">
                                <span>
                                    {formatSize(shownDownloaded)} /{" "}
                                    {formatSize(shownTotal)}
                                </span>
                                <span
                                    className={`stat-percent${
                                        failCount > 0 ? " is-warn" : ""
                                    }`}
                                >
                                    {failCount > 0
                                        ? `已完成 ${shownPercent}%（失败 ${failCount}）`
                                        : `${shownPercent}%`}
                                </span>
                                {running &&
                                    (preparing ? (
                                        <span>正在接着上次的位置续传…</span>
                                    ) : (
                                        <>
                                            <span className="stat-speed">
                                                {task.speed > 0
                                                    ? formatSpeed(task.speed)
                                                    : "0 B/s"}
                                            </span>
                                            <span>
                                                剩余 {formatEta(task.eta)}
                                            </span>
                                        </>
                                    ))}
                                <span>
                                    完成 {doneCount}/{totalCount}
                                </span>
                            </div>

                            {failReasons.length > 0 && (
                                <div className="fail-reasons">
                                    <span className="fail-reasons-label">
                                        失败原因
                                    </span>
                                    {failReasons.map((r) => (
                                        <span
                                            key={r.code}
                                            className="fail-code"
                                            title={`error_code=${r.code}`}
                                        >
                                            {r.code} ×{r.count}
                                        </span>
                                    ))}
                                </div>
                            )}

                            {task.error && (
                                <ErrorAlert
                                    message={task.error}
                                    code={task.errorCode}
                                    compact
                                />
                            )}

                            <div className="task-files">
                                {files.length > 1 &&
                                    files.map((file) => {
                                        const filePercent =
                                            file.total > 0
                                                ? Math.min(
                                                      100,
                                                      Math.round(
                                                          (file.downloaded /
                                                              file.total) *
                                                              100
                                                      )
                                                  )
                                                : 0;
                                        const fileRunning =
                                            file.status === "downloading";
                                        const fileFailed =
                                            file.status === "failed";
                                        // 失败、已取消、已暂停的行都能单独继续：
                                        // 任务被意外打断时，用户至少能一行一行接着下。
                                        const fileResumable =
                                            fileFailed ||
                                            file.status === "canceled" ||
                                            file.status === "paused";

                                        return (
                                            <div
                                                className="file-progress"
                                                key={`${file.chatId}:${file.messageId}`}
                                            >
                                                <div className="file-progress-head">
                                                    <div
                                                        className={
                                                            fileFailed
                                                                ? "file-progress-name is-failed"
                                                                : "file-progress-name"
                                                        }
                                                        title={file.name}
                                                    >
                                                        <span>{file.name}</span>
                                                    </div>
                                                    {fileResumable && (
                                                        <div className="task-actions">
                                                            <button
                                                                className="btn btn-ghost btn-sm"
                                                                disabled={
                                                                    retrying[
                                                                        rowKey(
                                                                            task.id,
                                                                            file.chatId,
                                                                            file.messageId
                                                                        )
                                                                    ]
                                                                }
                                                                onClick={() =>
                                                                    retryFile(
                                                                        task.id,
                                                                        file.chatId,
                                                                        file.messageId
                                                                    )
                                                                }
                                                            >
                                                                {retrying[
                                                                    rowKey(
                                                                        task.id,
                                                                        file.chatId,
                                                                        file.messageId
                                                                    )
                                                                ]
                                                                    ? "处理中…"
                                                                    : fileFailed
                                                                    ? "重试此文件"
                                                                    : "继续此文件"}
                                                            </button>
                                                        </div>
                                                    )}
                                                </div>
                                                {rowError[
                                                    rowKey(
                                                        task.id,
                                                        file.chatId,
                                                        file.messageId
                                                    )
                                                ] && (
                                                    <div className="file-row-error">
                                                        {
                                                            rowError[
                                                                rowKey(
                                                                    task.id,
                                                                    file.chatId,
                                                                    file.messageId
                                                                )
                                                            ]
                                                        }
                                                    </div>
                                                )}
                                                <div className="file-progress-stats">
                                                    {fileRunning ? (
                                                        <>
                                                            <span>
                                                                {formatSize(
                                                                    file.downloaded
                                                                )}{" "}
                                                                /{" "}
                                                                {formatSize(
                                                                    file.total
                                                                )}
                                                            </span>
                                                            <span>
                                                                {filePercent}%
                                                            </span>
                                                            <span>
                                                                {file.speed > 0
                                                                    ? formatSpeed(
                                                                          file.speed
                                                                      )
                                                                    : "0 B/s"}
                                                            </span>
                                                            <span>
                                                                剩余{" "}
                                                                {formatEta(
                                                                    file.eta
                                                                )}
                                                            </span>
                                                        </>
                                                    ) : file.status === "paused" && file.downloaded > 0 ? (
                                                        <>
                                                            <span>
                                                                {formatSize(
                                                                    file.downloaded
                                                                )}{" "}
                                                                /{" "}
                                                                {formatSize(
                                                                    file.total
                                                                )}
                                                            </span>
                                                            <span>
                                                                {filePercent}%
                                                            </span>
                                                            <span>已暂停</span>
                                                        </>
                                                    ) : (
                                                        <span>
                                                            {formatSize(
                                                                file.total ||
                                                                    file.downloaded
                                                            )}
                                                        </span>
                                                    )}
                                                </div>
                                                {file.error && (
                                                    <div className="file-progress-error">
                                                        {file.error}
                                                    </div>
                                                )}
                                                {file.note && !file.error && (
                                                    <div className="file-progress-note">
                                                        {file.note}
                                                    </div>
                                                )}
                                            </div>
                                        );
                                    })}
                            </div>
                        </div>
                    );
                })}
            </div>
        </div>
    );
}
