// 会话列表页：浏览会话（滚动加载更多）与全局消息搜索。
import {useEffect, useRef, useState} from "react";
import {chats, ChatType} from "../api";
import type {Chat, SearchHit} from "../api";
import {errorMessage, formatTime, isNearBottom} from "../utils";

const PAGE_SIZE = 50;

type Mode = "chats" | "messages";

/** stubChat 把一条全局搜索命中还原成可打开的会话。 */
function stubChat(hit: SearchHit): Chat {
    return {
        id: hit.chatId,
        type: ChatType.ChatChannel,
        title: hit.chatName,
        username: "",
        lastMessageId: 0,
        lastDate: 0,
        unreadCount: 0,
        pinned: false,
    };
}

export function ChatListPage({
    onSelect,
}: {
    onSelect: (chat: Chat, messageId?: number) => void;
}) {
    const [mode, setMode] = useState<Mode>("chats");

    // ---- 会话列表 ----
    const [items, setItems] = useState<Chat[]>([]);
    const [search, setSearch] = useState("");
    const [offset, setOffset] = useState(0);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState("");
    const [hasMore, setHasMore] = useState(true);
    const listBusy = useRef(false);

    // ---- 全局消息搜索 ----
    const [keyword, setKeyword] = useState("");
    const [activeKeyword, setActiveKeyword] = useState("");
    const [onlyMedia, setOnlyMedia] = useState(false);
    const [hits, setHits] = useState<SearchHit[]>([]);
    const [cursor, setCursor] = useState({
        offsetRate: 0,
        offsetPeerId: 0,
        offsetId: 0,
    });
    const [searchHasMore, setSearchHasMore] = useState(false);
    const [searchLoading, setSearchLoading] = useState(false);
    const [searchScanned, setSearchScanned] = useState(0);
    const searchBusy = useRef(false);

    const load = async (nextOffset: number, append: boolean) => {
        if (listBusy.current) {
            return;
        }
        listBusy.current = true;
        setLoading(true);
        setError("");
        try {
            const list = (await chats.list(nextOffset, PAGE_SIZE, search)) ?? [];
            setItems((prev) => (append ? [...prev, ...list] : list));
            setOffset(nextOffset + list.length);
            setHasMore(list.length === PAGE_SIZE);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            listBusy.current = false;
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

    const runSearch = async (
        query: string,
        next: {offsetRate: number; offsetPeerId: number; offsetId: number},
        append: boolean
    ) => {
        if (searchBusy.current) {
            return;
        }
        searchBusy.current = true;
        setSearchLoading(true);
        setError("");
        try {
            const page = await chats.searchGlobal(
                query,
                onlyMedia,
                PAGE_SIZE,
                next
            );
            const list = page?.hits ?? [];
            setHits((prev) => (append ? [...prev, ...list] : list));
            setCursor({
                offsetRate: page?.nextRate ?? 0,
                offsetPeerId: page?.nextPeerId ?? 0,
                offsetId: page?.nextOffsetId ?? 0,
            });
            setSearchHasMore(page?.hasMore ?? false);
            setSearchScanned((prev) =>
                append ? prev + (page?.scanned ?? 0) : (page?.scanned ?? 0)
            );
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            searchBusy.current = false;
            setSearchLoading(false);
        }
    };

    const submitSearch = () => {
        const q = keyword.trim();
        if (!q) {
            setError("请输入搜索关键词");
            return;
        }
        setActiveKeyword(q);
        setHits([]);
        setSearchHasMore(false);
        setSearchScanned(0);
        setCursor({offsetRate: 0, offsetPeerId: 0, offsetId: 0});
        runSearch(q, {offsetRate: 0, offsetPeerId: 0, offsetId: 0}, false);
    };

    // 「仅看媒体」变化时，重新搜一次首页。
    useEffect(() => {
        if (activeKeyword) {
            setHits([]);
            setSearchHasMore(false);
            runSearch(activeKeyword, {offsetRate: 0, offsetPeerId: 0, offsetId: 0}, false);
        }
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [onlyMedia]);

    const switchMode = (next: Mode) => {
        if (next === mode) {
            return;
        }
        setError("");
        setMode(next);
    };

    const onChatScroll = (e: React.UIEvent<HTMLDivElement>) => {
        if (hasMore && !loading && isNearBottom(e.currentTarget)) {
            load(offset, true);
        }
    };

    const onHitScroll = (e: React.UIEvent<HTMLDivElement>) => {
        if (
            searchHasMore &&
            !searchLoading &&
            activeKeyword &&
            isNearBottom(e.currentTarget)
        ) {
            runSearch(activeKeyword, cursor, true);
        }
    };

    return (
        <div className="page chat-page">
            <div className="page-header">
                <div className="mode-switch">
                    <button
                        className={
                            mode === "chats"
                                ? "btn btn-sm btn-primary"
                                : "btn btn-sm btn-ghost"
                        }
                        onClick={() => switchMode("chats")}
                    >
                        会话
                    </button>
                    <button
                        className={
                            mode === "messages"
                                ? "btn btn-sm btn-primary"
                                : "btn btn-sm btn-ghost"
                        }
                        onClick={() => switchMode("messages")}
                    >
                        消息
                    </button>
                </div>

                {mode === "chats" ? (
                    <input
                        className="input search-input"
                        placeholder="搜索会话名称或用户名"
                        value={search}
                        onChange={(e) => setSearch(e.target.value)}
                    />
                ) : (
                    <div className="search-bar search-bar-flat">
                        <input
                            className="input"
                            placeholder="在全部会话里搜索消息（回车搜索）"
                            value={keyword}
                            onChange={(e) => setKeyword(e.target.value)}
                            onKeyDown={(e) => {
                                if (e.key === "Enter") {
                                    submitSearch();
                                }
                            }}
                        />
                        <button className="btn btn-ghost" onClick={submitSearch}>
                            搜索
                        </button>
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={onlyMedia}
                                onChange={(e) =>
                                    setOnlyMedia(e.target.checked)
                                }
                            />
                            仅看媒体
                        </label>
                    </div>
                )}
            </div>

            {error && <div className="alert alert-error">{error}</div>}

            {mode === "chats" ? (
                <div className="chat-list" onScroll={onChatScroll}>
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
                                    <span className="chat-title">
                                        {chat.title}
                                    </span>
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

                    {items.length > 0 && (
                        <div className="list-footer muted">
                            {loading
                                ? "加载中…"
                                : hasMore
                                  ? "滚动到底部自动加载更多会话…"
                                  : "已经到底了"}
                        </div>
                    )}
                </div>
            ) : (
                <div className="chat-list" onScroll={onHitScroll}>
                    {!activeKeyword && !searchLoading && (
                        <div className="empty">
                            输入关键词，在全部会话里搜索消息
                        </div>
                    )}

                    {activeKeyword &&
                        hits.length === 0 &&
                        !searchLoading && (
                            <div className="empty">没有匹配的消息</div>
                        )}

                    {hits.map((hit) => (
                        <button
                            key={`${hit.chatId}-${hit.message.id}`}
                            className="hit-item"
                            onClick={() => onSelect(stubChat(hit), hit.message.id)}
                            title="在会话里定位这条消息"
                        >
                            <div className="hit-main">
                                <div className="hit-head">
                                    <span className="hit-chat">
                                        {hit.chatName}
                                    </span>
                                    <span className="muted">
                                        {formatTime(hit.message.date)}
                                    </span>
                                </div>
                                {hit.message.text && (
                                    <div className="hit-text">
                                        {hit.message.text}
                                    </div>
                                )}
                                {hit.message.media && (
                                    <div className="hit-media muted">
                                        📎 {hit.message.media.name}
                                    </div>
                                )}
                            </div>
                        </button>
                    ))}

                    {activeKeyword && hits.length > 0 && (
                        <div className="list-footer muted">
                            {searchLoading
                                ? "搜索中…"
                                : `命中 ${hits.length} 条 · 扫描 ${searchScanned} 条 · ${
                                      searchHasMore
                                          ? "滚动到底部自动加载更多"
                                          : "没有更多结果"
                                  }`}
                        </div>
                    )}
                </div>
            )}
        </div>
    );
}