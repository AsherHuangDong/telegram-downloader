// 会话列表页：展示全部对话，支持搜索与分页。
import {useEffect, useState} from "react";
import {chats} from "../api";
import type {Chat} from "../api";
import {errorMessage, formatTime} from "../utils";

export function ChatListPage({
    onSelect,
}: {
    onSelect: (chat: Chat) => void;
}) {
    const [items, setItems] = useState<Chat[]>([]);
    const [search, setSearch] = useState("");
    const [offset, setOffset] = useState(0);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState("");
    const [hasMore, setHasMore] = useState(true);

    const load = async (nextOffset: number, append: boolean) => {
        setLoading(true);
        setError("");
        try {
            const list = (await chats.list(nextOffset, 50, search)) ?? [];
            setItems((prev) => (append ? [...prev, ...list] : list));
            setOffset(nextOffset + list.length);
            setHasMore(list.length === 50);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setLoading(false);
        }
    };

    // 搜索变化时重置并重新加载。
    useEffect(() => {
        const timer = setTimeout(() => {
            setOffset(0);
            load(0, false);
        }, 300);
        return () => clearTimeout(timer);
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [search]);

    return (
        <div className="page chat-page">
            <div className="page-header">
                <h2>会话</h2>
                <input
                    className="input search-input"
                    placeholder="搜索会话名称或用户名"
                    value={search}
                    onChange={(e) => setSearch(e.target.value)}
                />
            </div>

            {error && <div className="alert alert-error">{error}</div>}

            <div className="chat-list">
                {items.length === 0 && !loading && (
                    <div className="empty">没有匹配的会话</div>
                )}

                {items.map((chat) => (
                    <button
                        key={`${chat.type}-${chat.id}`}
                        className="chat-item"
                        onClick={() => onSelect(chat)}
                    >
                        <div
                            className={`avatar avatar-${chat.type}`}
                            title={chat.type}
                        >
                            {chat.type === "channel"
                                ? "📢"
                                : chat.type === "group"
                                  ? "👥"
                                  : chat.type === "bot"
                                    ? "🤖"
                                    : "👤"}
                        </div>
                        <div className="chat-main">
                            <div className="chat-title-row">
                                <span className="chat-title">{chat.title}</span>
                                {chat.pinned && (
                                    <span className="badge">置顶</span>
                                )}
                                {chat.unreadCount > 0 && (
                                    <span className="badge badge-accent">
                                        {chat.unreadCount}
                                    </span>
                                )}
                            </div>
                            <div className="chat-sub">
                                {chat.username && (
                                    <span>@{chat.username}</span>
                                )}
                                {chat.lastDate > 0 && (
                                    <span>{formatTime(chat.lastDate)}</span>
                                )}
                            </div>
                        </div>
                    </button>
                ))}

                {hasMore && items.length > 0 && (
                    <button
                        className="btn btn-ghost load-more"
                        disabled={loading}
                        onClick={() => load(offset, true)}
                    >
                        {loading ? "加载中…" : "加载更多"}
                    </button>
                )}
            </div>
        </div>
    );
}
