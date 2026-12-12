// 会话列表页：一个搜索框同时匹配会话名称与消息内容，输入即搜。
import {useEffect, useRef, useState} from "react";
import {chats, ChatType} from "../api";
import type {Chat, SearchHit} from "../api";
import {errorMessage, formatTime, isNearBottom} from "../utils";

const PAGE_SIZE = 50;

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
    const [keyword, setKeyword] = useState("");
    const [onlyMedia, setOnlyMedia] = useState(false);

    // ---- 会话（名称匹配 / 普通列表） ----
    const [items, setItems] = useState<Chat[]>([]);
    const [offset, setOffset] = useState(0);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState("");
    const [hasMore, setHasMore] = useState(true);
    const listBusy = useRef(false);

    // ---- 消息命中（全局搜索） ----
    const [activeKeyword, setActiveKeyword] = useState("");
    const [hits, setHits] = useState<SearchHit[]>([]);
    const [cursor, setCursor] = useState({
        offsetRate: 0,
        offsetPeerId: 0,
        offsetId: 0,
    });
    const [hitsHasMore, setHitsHasMore] = useState(false);
    const [hitsLoading, setHitsLoading] = useState(false);
    const [scanned, setScanned] = useState(0);
    const hitsBusy = useRef(false);

    const loadChats = async (nextOffset: number, query: string, append: boolean) => {
        if (listBusy.current) {
            return;
        }
        listBusy.current = true;
        setLoading(true);
        try {
            const list = (await chats.list(nextOffset, PAGE_SIZE, query)) ?? [];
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

    const runSearch = async (
        query: string,
        next: {offsetRate: number; offsetPeerId: number; offsetId: number},
        append: boolean,
        attempt = 0
    ) => {
        if (hitsBusy.current) {
            // 输入很快时上一个请求还没回来，稍后重试，避免结果被丢掉。
            if (!append && attempt < 6) {
                setTimeout(() => runSearch(query, next, append, attempt + 1), 200);
            }
            return;
        }
        hitsBusy.current = true;
        setHitsLoading(true);
        try {
            const page = await chats.searchGlobal(query, onlyMedia, PAGE_SIZE, next);
            const list = page?.hits ?? [];
            setHits((prev) => (append ? [...prev, ...list] : list));
            setCursor({
                offsetRate: page?.nextRate ?? 0,
                offsetPeerId: page?.nextPeerId ?? 0,
                offsetId: page?.nextOffsetId ?? 0,
            });
            setHitsHasMore(page?.hasMore ?? false);
            setScanned((prev) => (append ? prev + (page?.scanned ?? 0) : (page?.scanned ?? 0)));
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            hitsBusy.current = false;
            setHitsLoading(false);
        }
    };

    // 输入即搜：同一个关键词同时刷新会话匹配与消息命中。
    useEffect(() => {
        const q = keyword.trim();
        const timer = setTimeout(() => {
            setError("");
            setOffset(0);
            loadChats(0, q, false);
            if (!q) {
                setActiveKeyword("");
                setHits([]);
                setHitsHasMore(false);
                setScanned(0);
                return;
            }
            if (q === activeKeyword) {
                return;
            }
            setActiveKeyword(q);
            setHits([]);
            setHitsHasMore(false);
            setScanned(0);
            setCursor({offsetRate: 0, offsetPeerId: 0, offsetId: 0});
            runSearch(q, {offsetRate: 0, offsetPeerId: 0, offsetId: 0}, false);
        }, 350);
        return () => clearTimeout(timer);
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [keyword]);

    // 「仅看媒体」只影响消息命中，换过滤条件就重搜一次首页。
    const firstMediaRun = useRef(true);
    useEffect(() => {
        if (firstMediaRun.current) {
            firstMediaRun.current = false;
            return;
        }
        if (activeKeyword) {
            setHits([]);
            setHitsHasMore(false);
            setScanned(0);
            runSearch(activeKeyword, {offsetRate: 0, offsetPeerId: 0, offsetId: 0}, false);
        }
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [onlyMedia]);

    // 滚到底：优先续消息命中，其次续会话。
    const onScroll = (e: React.UIEvent<HTMLDivElement>) => {
        if (!isNearBottom(e.currentTarget)) {
            return;
        }
        if (activeKeyword && hitsHasMore && !hitsLoading) {
            runSearch(activeKeyword, cursor, true);
            return;
        }
        if (hasMore && !loading) {
            loadChats(offset, keyword.trim(), true);
        }
    };

    const query = keyword.trim();
    const empty = items.length === 0 && hits.length === 0 && !loading && !hitsLoading;

    return (
        <div className="page chat-page">
            <div className="page-header">
                <div className="search-wrap search-input">
                    <input
                        className="input"
                        placeholder="搜索会话或消息内容…"
                        value={keyword}
                        onChange={(e) => setKeyword(e.target.value)}
                        onKeyDown={(e) => {
                            if (e.key === "Escape") {
                                setKeyword("");
                            }
                        }}
                    />
                    {keyword !== "" && (
                        <button
                            className="input-clear"
                            title="清空搜索"
                            onClick={() => setKeyword("")}
                        >
                            ×
                        </button>
                    )}
                </div>
                <label className="checkbox" title="消息命中里只看带附件的消息">
                    <input
                        type="checkbox"
                        checked={onlyMedia}
                        onChange={(e) => setOnlyMedia(e.target.checked)}
                    />
                    仅看媒体
                </label>
            </div>

            {error && <div className="alert alert-error">{error}</div>}

            <div className="chat-list" onScroll={onScroll}>
                {empty && (
                    <div className="empty">
                        {query ? "没有匹配的会话或消息" : "没有会话"}
                    </div>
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
                                {chat.pinned && <span className="badge">置顶</span>}
                                {chat.unreadCount > 0 && (
                                    <span className="badge badge-accent">
                                        {chat.unreadCount}
                                    </span>
                                )}
                            </div>
                            <div className="chat-sub">
                                {chat.username && <span>@{chat.username}</span>}
                                {chat.lastDate > 0 && (
                                    <span>{formatTime(chat.lastDate)}</span>
                                )}
                            </div>
                        </div>
                    </button>
                ))}

                {query && (
                    <div className="list-divider">
                        {hitsLoading && hits.length === 0
                            ? "正在搜索消息…"
                            : `消息命中 ${hits.length} 条 · 扫描 ${scanned} 条`}
                    </div>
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
                                <span className="hit-chat">{hit.chatName}</span>
                                <span className="muted">
                                    {formatTime(hit.message.date)}
                                </span>
                            </div>
                            {hit.message.text && (
                                <div className="hit-text">{hit.message.text}</div>
                            )}
                            {hit.message.media && (
                                <div className="hit-media muted">
                                    📎 {hit.message.media.name}
                                </div>
                            )}
                        </div>
                    </button>
                ))}

                {(items.length > 0 || hits.length > 0) && (
                    <div className="list-footer muted">
                        {loading || hitsLoading
                            ? "加载中…"
                            : activeKeyword && hitsHasMore
                              ? "滚动到底部自动加载更多消息命中…"
                              : hasMore
                                ? "滚动到底部自动加载更多会话…"
                                : activeKeyword
                                  ? "没有更多结果"
                                  : "已经到底了"}
                    </div>
                )}
            </div>
        </div>
    );
}