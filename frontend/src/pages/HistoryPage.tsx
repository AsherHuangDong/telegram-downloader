// 历史记录页：展示已完成的下载，支持定位文件与清理。
import {useEffect, useState} from "react";
import {dialogs, history} from "../api";
import type {HistoryRecord} from "../api";
import {errorMessage, formatDateTime, formatSize} from "../utils";

export function HistoryPage() {
    const [records, setRecords] = useState<HistoryRecord[]>([]);
    const [total, setTotal] = useState(0);
    const [error, setError] = useState("");

    const load = async () => {
        setError("");
        try {
            const list = (await history.list(0, 200, "")) ?? [];
            setRecords(list);
            setTotal(await history.count());
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    useEffect(() => {
        load();
    }, []);

    const remove = async (id: number) => {
        try {
            await history.delete(id);
            await load();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const clearAll = async () => {
        try {
            await history.clear();
            await load();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const reveal = async (path: string) => {
        try {
            await dialogs.revealFile(path);
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const openDir = async (path: string) => {
        try {
            const idx = path.replace(/\\/g, "/").lastIndexOf("/");
            const dir = idx > 0 ? path.slice(0, idx).replace(/\//g, "\\") : path;
            await dialogs.openDirectory(dir);
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    return (
        <div className="page history-page">
            <div className="page-header">
                <h2>历史记录{total > 0 && ` (${total})`}</h2>
                <div className="header-actions">
                    <button className="btn btn-ghost" onClick={load}>
                        刷新
                    </button>
                    <button
                        className="btn btn-ghost"
                        disabled={records.length === 0}
                        onClick={clearAll}
                    >
                        清空
                    </button>
                </div>
            </div>

            {error && <div className="alert alert-error">{error}</div>}

            {records.length === 0 && (
                <div className="empty">还没有下载历史</div>
            )}

            <div className="history-list">
                {records.map((rec) => (
                    <div key={rec.id} className="history-item">
                        <div className="history-main">
                            <div className="history-name" title={rec.savedAs}>
                                {rec.savedAs || rec.fileName}
                            </div>
                            <div className="history-meta">
                                {rec.chatName && <span>{rec.chatName}</span>}
                                <span>{formatSize(rec.size)}</span>
                                <span>{formatDateTime(rec.createdAt)}</span>
                                {rec.status !== "completed" && (
                                    <span className={`status status-${rec.status}`}>
                                        {rec.status === "canceled" ? "已取消" : "失败"}
                                    </span>
                                )}
                            </div>
                            {rec.error && (
                                <div className="history-error">{rec.error}</div>
                            )}
                        </div>
                        <div className="history-actions">
                            {rec.status === "completed" && (
                                <button
                                    className="btn btn-ghost btn-sm"
                                    onClick={() => reveal(rec.path)}
                                >
                                    定位
                                </button>
                            )}
                            <button
                                className="btn btn-ghost btn-sm"
                                onClick={() => openDir(rec.path)}
                            >
                                打开目录
                            </button>
                            <button
                                className="btn btn-ghost btn-sm"
                                onClick={() => remove(rec.id)}
                            >
                                删除
                            </button>
                        </div>
                    </div>
                ))}
            </div>
        </div>
    );
}
