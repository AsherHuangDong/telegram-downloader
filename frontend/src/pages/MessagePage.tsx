// 消息页：浏览会话消息，勾选含媒体的消息加入下载队列。
import {useEffect, useMemo, useState} from "react";
import {batch, chats, dialogs} from "../api";
import type {BatchPreview, Chat, ItemSpec, Message} from "../api";
import {errorMessage, extIcon, formatSize, formatTime} from "../utils";

interface Selection {
    messageId: number;
    originalName: string;
    customName: string;
    caption: string;
}

export function MessagePage({
    chat,
    defaultDir,
    onBack,
    onStartDownload,
    onStartChat,
}: {
    chat: Chat;
    /** defaultDir 来自设置页的默认下载目录。 */
    defaultDir: string;
    onBack: () => void;
    onStartDownload: (dir: string, items: ItemSpec[]) => Promise<void>;
    onStartChat: (chatName: string, dir: string, kind: string, limit: number) => Promise<void>;
}) {
    const [messages, setMessages] = useState<Message[]>([]);
    const [offsetId, setOffsetId] = useState(0);
    const [hasMore, setHasMore] = useState(true);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState("");
    const [onlyMedia, setOnlyMedia] = useState(true);
    const [selection, setSelection] = useState<Record<number, Selection>>({});
    const [dir, setDir] = useState(defaultDir);
    const [starting, setStarting] = useState(false);
    const [kind, setKind] = useState("all");
    const [bulkLoading, setBulkLoading] = useState(false);
    // limit 0 = 全部；100 / 500 = 只取最近若干条
    const [bulkLimit, setBulkLimit] = useState(0);
    const [preview, setPreview] = useState<BatchPreview | null>(null);

    const load = async (nextOffset: number, append: boolean) => {
        setLoading(true);
        setError("");
        try {
            const page = await chats.messages(
                chat.id,
                nextOffset,
                50,
                onlyMedia
            );
            const list = page?.messages ?? [];
            setMessages((prev) => (append ? [...prev, ...list] : list));
            setOffsetId(page?.oldestId ?? 0);
            setHasMore(page?.hasMore ?? false);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setLoading(false);
        }
    };

    useEffect(() => {
        setMessages([]);
        setOffsetId(0);
        setSelection({});
        load(0, false);
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [chat.id, onlyMedia]);

    const selected = useMemo(
        () => Object.values(selection),
        [selection]
    );

    // 当前页里所有含媒体的消息，用于「本页全选」。
    const pageMediaIds = useMemo(
        () => messages.filter((m) => m.hasMedia && m.media).map((m) => m.id),
        [messages]
    );

    const allPageSelected =
        pageMediaIds.length > 0 && pageMediaIds.every((id) => selection[id]);

    const toggleAllPage = () => {
        setSelection((prev) => {
            if (allPageSelected) {
                const next = {...prev};
                pageMediaIds.forEach((id) => delete next[id]);
                return next;
            }
            const next = {...prev};
            messages.forEach((msg) => {
                if (!msg.hasMedia || !msg.media || next[msg.id]) {
                    return;
                }
                next[msg.id] = {
                    messageId: msg.id,
                    originalName: msg.media.name,
                    customName: "",
                    caption: msg.text ?? "",
                };
            });
            return next;
        });
    };

    const toggle = (msg: Message) => {
        if (!msg.hasMedia || !msg.media) {
            return;
        }
        setSelection((prev) => {
            const next = {...prev};
            if (next[msg.id]) {
                delete next[msg.id];
            } else {
                next[msg.id] = {
                    messageId: msg.id,
                    originalName: msg.media!.name,
                    customName: "",
                    caption: msg.text ?? "",
                };
            }
            return next;
        });
    };

    const rename = (messageId: number, name: string) => {
        setSelection((prev) => {
            const cur = prev[messageId];
            if (!cur) {
                return prev;
            }
            return {...prev, [messageId]: {...cur, customName: name}};
        });
    };

    const pickDir = async () => {
        try {
            const picked = await dialogs.chooseDirectory("选择下载目录", dir);
            if (picked) {
                setDir(picked);
            }
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const start = async () => {
        if (selected.length === 0) {
            setError("请至少选择一个文件");
            return;
        }
        if (!dir) {
            setError("请先选择下载目录");
            return;
        }

        setStarting(true);
        setError("");
        try {
            const items: ItemSpec[] = selected.map((s) => ({
                chatId: chat.id,
                chatName: chat.title,
                messageId: s.messageId,
                originalName: s.originalName,
                customName: s.customName,
                caption: s.caption,
            }));
            await onStartDownload(dir, items);
            setSelection({});
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setStarting(false);
        }
    };

    /** previewChat 先统计规模，确认后才真正入队。 */
    const previewChat = async (nextLimit = bulkLimit) => {
        if (!dir) {
            setError("请先选择下载目录");
            return;
        }
        setBulkLoading(true);
        setError("");
        try {
            const result = await batch.preview(chat.id, kind, nextLimit);
            setPreview(result);
        } catch (err) {
            setError(errorMessage(err));
            setPreview(null);
        } finally {
            setBulkLoading(false);
        }
    };

    const changeBulkLimit = (value: number) => {
        setBulkLimit(value);
        if (preview) {
            previewChat(value);
        }
    };

    /** confirmBatch 按预览结果真正入队。 */
    const confirmBatch = async () => {
        if (!dir) {
            setError("请先选择下载目录");
            return;
        }
        setBulkLoading(true);
        setError("");
        try {
            await onStartChat(chat.title, dir, kind, bulkLimit);
            setPreview(null);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setBulkLoading(false);
        }
    };

    return (
        <div className="page message-page">
            <div className="page-header">
                <button className="btn btn-ghost" onClick={onBack}>
                    ← 返回
                </button>
                <div className="header-title">
                    <h2>{chat.title}</h2>
                    {chat.username && (
                        <span className="muted">@{chat.username}</span>
                    )}
                </div>
                <div className="batch-controls">
                    <select
                        className="input input-sm"
                        value={kind}
                        onChange={(e) => setKind(e.target.value)}
                        title="整会话下载的类型范围"
                    >
                        <option value="all">全部媒体</option>
                        <option value="document">视频 / 文件</option>
                        <option value="photo">图片</option>
                    </select>
                    <button
                        className="btn btn-ghost"
                        disabled={bulkLoading || !dir}
                        title={dir ? "统计本会话媒体后批量下载" : "请先选择下载目录"}
                        onClick={() => previewChat()}
                    >
                        {bulkLoading ? "统计中…" : "整会话下载"}
                    </button>
                </div>
                <label className="checkbox">
                    <input
                        type="checkbox"
                        checked={onlyMedia}
                        onChange={(e) => setOnlyMedia(e.target.checked)}
                    />
                    仅看媒体
                </label>
            </div>

            {error && <div className="alert alert-error">{error}</div>}

            <div className="message-list">
                {messages.length === 0 && !loading && (
                    <div className="empty">没有消息</div>
                )}

                {messages.map((msg) => {
                    const sel = selection[msg.id];
                    return (
                        <div
                            key={msg.id}
                            className={
                                sel ? "message-item selected" : "message-item"
                            }
                        >
                            <label className="message-check">
                                <input
                                    type="checkbox"
                                    checked={!!sel}
                                    disabled={!msg.hasMedia}
                                    onChange={() => toggle(msg)}
                                />
                            </label>

                            <div className="message-body">
                                {msg.text && (
                                    <div className="message-text">{msg.text}</div>
                                )}

                                {msg.hasMedia && msg.media && (
                                    <div className="media-row">
                                        <span className="media-icon">
                                            {extIcon(msg.media.ext)}
                                        </span>
                                        <div className="media-info">
                                            <div className="media-name">
                                                {msg.media.name}
                                            </div>
                                            <div className="media-meta">
                                                {formatSize(msg.media.size)}
                                                {msg.media.date > 0 &&
                                                    ` · ${formatTime(
                                                        msg.media.date
                                                    )}`}
                                            </div>
                                        </div>

                                        {sel && (
                                            <input
                                                className="input input-rename"
                                                placeholder="自定义文件名（可留空）"
                                                value={sel.customName}
                                                onChange={(e) =>
                                                    rename(
                                                        msg.id,
                                                        e.target.value
                                                    )
                                                }
                                            />
                                        )}
                                    </div>
                                )}
                            </div>

                            <div className="message-time">
                                {formatTime(msg.date)}
                            </div>
                        </div>
                    );
                })}

                {hasMore && messages.length > 0 && (
                    <button
                        className="btn btn-ghost load-more"
                        disabled={loading}
                        onClick={() => load(offsetId, true)}
                    >
                        {loading ? "加载中…" : "加载更多消息"}
                    </button>
                )}
            </div>

            {preview && (
                <div className="batch-confirm">
                    <span className="batch-summary">
                        发现 <strong>{preview.count}</strong> 个文件，共{" "}
                        {formatSize(preview.bytes)}
                    </span>
                    <select
                        className="input input-sm"
                        value={bulkLimit}
                        onChange={(e) =>
                            changeBulkLimit(Number(e.target.value))
                        }
                    >
                        <option value={100}>最近 100 个</option>
                        <option value={500}>最近 500 个</option>
                        <option value={0}>全部</option>
                    </select>
                    <button
                        className="btn btn-primary"
                        disabled={bulkLoading || preview.count === 0}
                        onClick={confirmBatch}
                    >
                        {bulkLoading ? "创建中…" : "开始批量下载"}
                    </button>
                    <button
                        className="btn btn-ghost"
                        onClick={() => setPreview(null)}
                    >
                        取消
                    </button>
                </div>
            )}

            <div className="download-bar">
                <div className="download-bar-left">
                    <span className="selected-count">
                        已选 {selected.length} 个文件
                    </span>
                    <button
                        className="btn btn-ghost btn-sm"
                        disabled={pageMediaIds.length === 0}
                        onClick={toggleAllPage}
                    >
                        {allPageSelected ? "取消本页全选" : "本页全选"}
                    </button>
                    {selected.length > 0 && (
                        <button
                            className="btn btn-ghost btn-sm"
                            onClick={() => setSelection({})}
                        >
                            清空选择
                        </button>
                    )}
                    <button className="btn btn-ghost" onClick={pickDir}>
                        {dir ? "更换目录" : "选择下载目录"}
                    </button>
                    {dir && (
                        <span className="dir-path" title={dir}>
                            {dir}
                        </span>
                    )}
                </div>
                <button
                    className="btn btn-primary"
                    disabled={starting || selected.length === 0 || !dir}
                    onClick={start}
                >
                    {starting ? "提交中…" : "开始下载"}
                </button>
            </div>
        </div>
    );
}
