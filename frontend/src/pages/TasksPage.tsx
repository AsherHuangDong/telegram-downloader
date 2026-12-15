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

    return (
        <div className="page tasks-page">
            <div className="page-header">
                <h2>下载任务</h2>
                <div className="header-actions">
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

            {partials.length > 0 && (
                <div className="task-card partial-card">
                    <div className="task-head">
                        <div className="task-title">
                            <span className="status status-canceled">可续传</span>
                            <span>
                                有 {partials.length} 个未完成下载，继续会从已下载的位置接着下
                            </span>
                        </div>
                    </div>
                    <div className="task-files">
                        {partials.map((item) => {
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

                    return (
                        <div key={task.id} className="task-card">
                            <div className="task-head">
                                <div className="task-title">
                                    <span className={`status status-${task.status}`}>
                                        {STATUS_TEXT[task.status] ?? task.status}
                                    </span>
                                    <span className="task-dir" title={task.dir}>
                                        {task.dir}
                                    </span>
                                </div>
                                <div className="task-actions">
                                    {running && (
                                        <button
                                            className="btn btn-ghost btn-sm"
                                            onClick={() => cancel(task.id)}
                                        >
                                            取消
                                        </button>
                                    )}
                                    {!running && task.failed > 0 && (
                                        <button
                                            className="btn btn-primary btn-sm"
                                            onClick={() => retryFailed(task.id)}
                                        >
                                            重试失败项
                                        </button>
                                    )}
                                    {!running && (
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
                                {(task.files ?? []).map((file) => {
                                    const filePercent = file.total > 0
                                        ? Math.min(100, Math.round((file.downloaded / file.total) * 100))
                                        : 0;
                                    const finished = ["completed", "failed", "canceled"].includes(file.status);

                                    return (
                                        <div
                                            className="file-progress"
                                            key={`${file.chatId}:${file.messageId}`}
                                        >
                                            <div className="file-progress-head">
                                                <div className="file-progress-name" title={file.name}>
                                                    <span className={`status status-${file.status}`}>
                                                        {STATUS_TEXT[file.status] ?? file.status}
                                                    </span>
                                                    <span>{file.name}</span>
                                                </div>
                                                {finished && (
                                                    <div className="task-actions">
                                                        {file.status === "failed" && (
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
                                                        )}
                                                        <button
                                                            className="btn btn-ghost btn-sm"
                                                            onClick={() => openDirectory(task.dir)}
                                                        >
                                                            📁 打开目录
                                                        </button>
                                                    </div>
                                                )}
                                            </div>
                                            <div className="file-progress-stats">
                                                {file.status === "downloading" ? (
                                                    <>
                                                        <span>
                                                            {formatSize(file.downloaded)} /{" "}
                                                            {formatSize(file.total)}
                                                        </span>
                                                        <span>{filePercent}%</span>
                                                        <span>
                                                            {file.speed > 0
                                                                ? formatSpeed(file.speed)
                                                                : "0 B/s"}
                                                        </span>
                                                        <span>剩余 {formatEta(file.eta)}</span>
                                                    </>
                                                ) : (
                                                    <span>{formatSize(file.total || file.downloaded)}</span>
                                                )}
                                            </div>
                                            {file.error && (
                                                <div className="file-progress-error">{file.error}</div>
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
