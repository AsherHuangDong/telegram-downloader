// 历史记录页：展示已完成的下载，支持搜索、按状态筛选、分页与导出 CSV。
import {useCallback, useEffect, useState} from "react";
import {dialogs, history} from "../api";
import type {HistoryRecord} from "../api";
import {errorMessage, formatDateTime, formatSize, isNearBottom} from "../utils";

const PAGE_SIZE = 100;

const STATUS_OPTIONS = [
    {value: "", label: "全部状态"},
    {value: "completed", label: "已完成"},
    {value: "failed", label: "失败"},
    {value: "canceled", label: "已取消"},
];

export function HistoryPage() {
    const [records, setRecords] = useState<HistoryRecord[]>([]);
    const [total, setTotal] = useState(0);
    const [error, setError] = useState("");
    const [notice, setNotice] = useState("");
    const [keyword, setKeyword] = useState("");
    const [status, setStatus] = useState("");
    const [loading, setLoading] = useState(false);
    const [verifying, setVerifying] = useState(false);
    // query 是「已提交」的筛选条件。输入框里的文字改完点搜索才生效，
    // 否则每敲一个字都查一次库，几百条记录时会明显卡顿。
    const [query, setQuery] = useState({keyword: "", status: ""});

    /** loadPage 拉取一页；append 为 true 时追加到列表末尾。 */
    const loadPage = useCallback(
        async (offset: number, append: boolean) => {
            setLoading(true);
            setError("");
            try {
                const list =
                    (await history.list(
                        offset,
                        PAGE_SIZE,
                        query.status,
                        query.keyword
                    )) ?? [];
                setRecords((prev) => (append ? [...prev, ...list] : list));
                setTotal(await history.count(query.status, query.keyword));
            } catch (err) {
                setError(errorMessage(err));
            } finally {
                setLoading(false);
            }
        },
        [query]
    );

    useEffect(() => {
        loadPage(0, false);
    }, [loadPage]);

    const search = () => {
        setNotice("");
        setQuery({keyword: keyword.trim(), status});
    };

    const resetFilter = () => {
        setKeyword("");
        setStatus("");
        setNotice("");
        setQuery({keyword: "", status: ""});
    };

    const loadMore = () => loadPage(records.length, true);

    const remove = async (id: number) => {
        try {
            await history.delete(id);
            await loadPage(0, false);
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const clearAll = async () => {
        try {
            await history.clear();
            await loadPage(0, false);
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const exportCsv = async () => {
        setError("");
        setNotice("");
        try {
            const path = await history.exportCsv(query.status, query.keyword);
            setNotice(`已导出 ${path.count} 条记录：${path.path}`);
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    /** verify 核对已完成记录里的文件是否还在。 */
    const verify = async () => {
        setVerifying(true);
        setError("");
        setNotice("");
        try {
            const res = await history.verifyFiles();
            setNotice(
                `核对完成：查了 ${res.checked} 条，丢失 ${res.missing} 条，恢复 ${res.restored} 条`
            );
            await loadPage(0, false);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setVerifying(false);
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

    const filtered = query.keyword !== "" || query.status !== "";

    return (
        <div className="page history-page">
            <div className="page-header">
                <h2>历史记录{total > 0 && ` (${total})`}</h2>
                <div className="header-actions">
                    <button
                        className="btn btn-ghost"
                        disabled={records.length === 0}
                        onClick={exportCsv}
                    >
                        导出 CSV
                    </button>
                    <button
                        className="btn btn-ghost"
                        disabled={verifying || records.length === 0}
                        onClick={verify}
                        title="检查「已完成」记录里的文件是否还在；被挪走或删掉的会标成「文件已不在」"
                    >
                        {verifying ? "核对中…" : "核对本地文件"}
                    </button>
                    <button
                        className="btn btn-ghost"
                        disabled={loading}
                        onClick={() => loadPage(0, false)}
                    >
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

            <div className="history-filters">
                <input
                    className="input"
                    placeholder="搜索文件名 / 落盘名 / 会话名"
                    value={keyword}
                    onChange={(e) => setKeyword(e.target.value)}
                    onKeyDown={(e) => {
                        if (e.key === "Enter") {
                            search();
                        }
                    }}
                />
                <select
                    className="input input-sm"
                    value={status}
                    onChange={(e) => setStatus(e.target.value)}
                >
                    {STATUS_OPTIONS.map((o) => (
                        <option key={o.value} value={o.value}>
                            {o.label}
                        </option>
                    ))}
                </select>
                <button className="btn btn-primary" onClick={search}>
                    搜索
                </button>
                {filtered && (
                    <button className="btn btn-ghost" onClick={resetFilter}>
                        重置
                    </button>
                )}
            </div>

            {error && <div className="alert alert-error">{error}</div>}
            {notice && <div className="alert alert-ok">{notice}</div>}

            {records.length === 0 && !loading && (
                <div className="empty">
                    {filtered ? "没有符合条件的记录" : "还没有下载历史"}
                </div>
            )}

            <div
                className="history-list"
                onScroll={(e) => {
                    if (
                        !loading &&
                        records.length < total &&
                        isNearBottom(e.currentTarget)
                    ) {
                        loadMore();
                    }
                }}
            >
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
                                {rec.fileMissing && (
                                    <span
                                        className="status status-missing"
                                        title={`记录里的路径已经没有文件了：${rec.path}。点「核对本地文件」可以重新扫一遍。`}
                                    >
                                        文件已不在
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

            {records.length > 0 && (
                <div className="list-footer muted">
                    {loading
                        ? "加载中…"
                        : records.length < total
                          ? `已显示 ${records.length} / ${total}，滚动到底部自动加载更多`
                          : `共 ${records.length} 条，已经到底了`}
                </div>
            )}
        </div>
    );
}