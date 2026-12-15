// 下载任务页：实时展示任务与逐文件进度。
import {useEffect, useState} from "react";
import {dialogs, downloads} from "../api";
import type {PartialRecord, Task} from "../api";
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
    const [partials, setPartials] = useState<PartialRecord[]>([]);

    const loadPartials = () => {
        downloads
            .partials()
            .then(setPartials)
            .catch((err) => setError(errorMessage(err)));
    };

    useEffect(() => {
        // 页面挂载时拉一次全量，实时更新靠事件推送。
        downloads.list().catch((err) => setError(errorMessage(err)));
        loadPartials();
        // 断点列表没有事件推送，页面打开期间定时刷新。
        const timer = setInterval(loadPartials, 3000);
        return () => clearInterval(timer);
    }, []);

    const resume = async (id: number) => {
        try {
            await downloads.resumePartial(id);
            loadPartials();
            onRefresh();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const discard = async (id: number) => {
        try {
            await downloads.discardPartial(id);
            loadPartials();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const cancel = async (taskId: string) => {
        try {
            await downloads.cancel(taskId);
            onRefresh();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const pause = async (taskId: string) => {
        try {
            await downloads.pause(taskId);
            onRefresh();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const resumeTask = async (taskId: string) => {
        try {
            await downloads.resumeTask(taskId);
            onRefresh();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const pauseAll = async () => {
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
        try {
            const n = await downloads.resumeAll();
            if (n === 0) {
                setError("没有已暂停的任务");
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

    const retryFailed = async (taskId: string) => {
        try {
            await downloads.retryFailed(taskId);
            onRefresh();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const retryFile = async (taskId: string, chatId: number, messageId: number) => {
        try {
            await downloads.retryFile(taskId, chatId, messageId);
            onRefresh();
        } catch (err) {
            setError(errorMessage(err));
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

    const pausedKeys = new Set(
        tasks
            .filter((t) => t.status === "paused")
            .flatMap((t) =>
                (t.files ?? []).map((f) => `${f.chatId}:${f.messageId}`)
            )
    );
    // 暂停中的任务本身就能「继续」，不再在断点卡里重复列一遍。
    const visiblePartials = partials.filter(
        (p) => !pausedKeys.has(`${p.chatId}:${p.messageId}`)
    );

    return (
        <div className="page tasks-page">
            <div className="page-header">
                <h2>下载任务</h2>
                <div className="header-actions">
                    <button
                        className="btn btn-ghost"
                        disabled={
                            !tasks.some(
                                (t) => t.status === "running" || t.status === "pending"
                            )
                        }
                        onClick={pauseAll}
                    >
                        全部暂停
                    </button>
                    <button
                        className="btn btn-ghost"
                        disabled={!tasks.some((t) => t.status === "paused")}
                        onClick={resumeAll}
                    >
                        全部继续
                    </button>
                    <button
                        className="btn btn-ghost"
                        disabled={!tasks.some((t) => !["running", "pending"].includes(t.status))}
                        onClick={clearFinished}
                    >
                        清理已结束
                    </button>
                    <button className="btn btn-ghost" onClick={onRefresh}>
                        刷新
                    </button>
                </div>
            </div>

            {error && <div className="alert alert-error">{error}</div>}

            {visiblePartials.length > 0 && (
                <div className="task-card partial-card">
                    <div className="task-head">
                        <div className="task-title">
                            <span className="status status-canceled">可续传</span>
                            <span>
                                有 {visiblePartials.length} 个未完成下载，继续会从已下载的位置接着下
                            </span>
                        </div>
                    </div>
                    <div className="task-files">
                        {visiblePartials.map((item) => {
                            const percent =
                                item.size > 0
                                    ? Math.min(
                                          100,
                                          Math.round((item.bytes / item.size) * 100)
                                      )
                                    : 0;
                            return (
                                <div className="file-progress" key={item.id}>
                                    <div className="file-progress-head">
                                        <div
                                            className="file-progress-name"
                                            title={item.saveName || item.fileName}
                                        >
                                            <span>{item.saveName || item.fileName}</span>
                                        </div>
                                        <div className="task-actions">
                                            <button
                                                className="btn btn-primary btn-sm"
                                                onClick={() => resume(item.id)}
                                            >
                                                继续下载
                                            </button>
                                            <button
                                                className="btn btn-ghost btn-sm"
                                                onClick={() => discard(item.id)}
                                            >
                                                删除断点
                                            </button>
                                        </div>
                                    </div>
                                    <div className="progress-bar progress-bar-file">
                                        <div
                                            className="progress-fill"
                                            style={{width: `${percent}%`}}
                                        />
                                    </div>
                                    <div className="file-progress-stats">
                                        <span>
                                            {formatSize(item.bytes)} /{" "}
                                            {formatSize(item.size)}
                                        </span>
                                        <span>{percent}%</span>
                                        <span className="task-dir" title={item.chatName}>
                                            {item.chatName || "未知会话"}
                                        </span>
                                    </div>
                                </div>
                            );
                        })}
                    </div>
                </div>
            )}

            {tasks.length === 0 && (
                <div className="empty">还没有下载任务</div>
            )}

            <div className="task-list">
                {tasks.map((task) => {
                    const percent =
                        task.totalBytes > 0
                            ? Math.min(
                                  100,
                                  Math.round(
                                      (task.downloadedBytes / task.totalBytes) *
                                          100
                                  )
                              )
                            : 0;
                    const running =
                        task.status === "running" || task.status === "pending";
                    const paused = task.status === "paused";
                    const files = task.files ?? [];
                    // 单文件任务把文件名提到任务行上，避免同一状态出现两次。
                    const single = files.length === 1 ? files[0] : null;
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
                                    <span className={`status status-${task.status}`}>
                                        {STATUS_TEXT[task.status] ?? task.status}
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
                                    {!running && !paused && task.failed > 0 && (
                                        <button
                                            className="btn btn-primary btn-sm"
                                            onClick={() => retryFailed(task.id)}
                                        >
                                            重试失败项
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

                            <div className="progress-bar">
                                <div
                                    className="progress-fill"
                                    style={{width: `${percent}%`}}
                                />
                            </div>

                            <div className="task-stats">
                                <span>
                                    {formatSize(task.downloadedBytes)} /{" "}
                                    {formatSize(task.totalBytes)}
                                </span>
                                <span className="stat-percent">{percent}%</span>
                                {running && (
                                    <>
                                        <span className="stat-speed">
                                            {task.speed > 0
                                                ? formatSpeed(task.speed)
                                                : "0 B/s"}
                                        </span>
                                        <span>
                                            剩余{" "}
                                            {formatEta(task.eta)}
                                        </span>
                                    </>
                                )}
                                <span>
                                    完成 {task.completed}/{task.total}
                                    {task.failed > 0 && ` · 失败 ${task.failed}`}
                                </span>
                            </div>

                            {task.error && (
                                <div className="alert alert-error task-error">
                                    {task.error}
                                </div>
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
                                                    {fileFailed && (
                                                        <div className="task-actions">
                                                            <button
                                                                className="btn btn-ghost btn-sm"
                                                                onClick={() =>
                                                                    retryFile(
                                                                        task.id,
                                                                        file.chatId,
                                                                        file.messageId
                                                                    )
                                                                }
                                                            >
                                                                重试此文件
                                                            </button>
                                                        </div>
                                                    )}
                                                </div>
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
