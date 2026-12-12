// 消息页：浏览会话消息，勾选含媒体的消息加入下载队列。
import {useEffect, useMemo, useState} from "react";
import {chats, dialogs} from "../api";
import type {Chat, ItemSpec, Message} from "../api";
import {errorMessage, extIcon, formatSize, formatTime} from "../utils";

interface Selection {
    messageId: number;
    originalName: string;
    customName: string;
}

export function MessagePage({
    chat,
    onBack,
    onStartDownload,
}: {
    chat: Chat;
    onBack: () => void;
    onStartDownload: (dir: string, items: ItemSpec[]) => Promise<void>;
}) {
    const [messages, setMessages] = useState<Message[]>([]);
    const [offsetId, setOffsetId] = useState(0);
    const [hasMore, setHasMore] = useState(true);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState("");
    const [onlyMedia, setOnlyMedia] = useState(true);
    const [selection, setSelection] = useState<Record<number, Selection>>({});
    const [dir, setDir] = useState("");
    const [starting, setStarting] = useState(false);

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
            }));
            await onStartDownload(dir, items);
            setSelection({});
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setStarting(false);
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

            <div className="download-bar">
                <div className="download-bar-left">
                    <span className="selected-count">
                        已选 {selected.length} 个文件
                    </span>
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
