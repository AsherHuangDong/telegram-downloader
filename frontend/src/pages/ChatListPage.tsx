// 会话列表页：一个搜索框同时匹配会话名称与消息内容，输入即搜。
import {useEffect, useRef, useState} from "react";
import {chats, ChatType} from "../api";
import type {Chat, SearchHit} from "../api";
import {ChatAvatar} from "../ChatAvatar";
import {
    errorMessage,
    extIcon,
    formatSize,
    formatTime,
    isNearBottom,
} from "../utils";

const PAGE_SIZE = 50;

// 命中卡的头像缓存：同一会话只取一次。
const hitAvatarCache = new Map<number, string>();

/** HitAvatar 给搜索结果里的会话显示真实头像（频道/群聊/用户），失败时退回图标。 */
function HitAvatar({chatId}: {chatId: number}) {
    const [src, setSrc] = useState(hitAvatarCache.get(chatId) ?? "");

    useEffect(() => {
        if (src) {
            return;
        }
        let alive = true;
        void (async () => {
            try {
                const data = await chats.avatar(chatId);
                hitAvatarCache.set(chatId, data);
                if (alive && data) {
                    setSrc(data);
                }
            } catch {
                /* 没头像就用图标 */
            }
        })();
        return () => {
            alive = false;
        };
    }, [chatId, src]);

    if (src) {
        return <img className="hit-avatar avatar-img" src={src} alt="" />;
    }
    return <div className="hit-avatar avatar avatar-channel">📢</div>;
}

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
        hasAvatar: false,
    };
}

export function ChatListPage({
    onSelect,
    activeId = 0,
}: {
    /** keyword 非空表示这次是「搜索里点会话」：右栏应带着它去频道内搜。 */
    onSelect: (chat: Chat, messageId?: number, keyword?: string) => void;
    activeId?: number;
}) {
    const [keyword, setKeyword] = useState("");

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
        offsetPeerKind: "",
        offsetId: 0,
    });
    const [hitsHasMore, setHitsHasMore] = useState(false);
    const [hitsLoading, setHitsLoading] = useState(false);
    const [scanned, setScanned] = useState(0);
    const [searchTotal, setSearchTotal] = useState(0);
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
        next: {
            offsetRate: number;
            offsetPeerId: number;
            offsetPeerKind: string;
            offsetId: number;
        },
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
            // 全局搜索固定搜「全部消息」，范围在会话内再筛。
            const page = await chats.searchGlobal(query, "all", PAGE_SIZE, next);
            const list = page?.hits ?? [];
            setHits((prev) => (append ? [...prev, ...list] : list));
            setCursor({
                offsetRate: page?.nextRate ?? 0,
                offsetPeerId: page?.nextPeerId ?? 0,
                offsetPeerKind: page?.nextPeerKind ?? "",
                offsetId: page?.nextOffsetId ?? 0,
            });
            setHitsHasMore(page?.hasMore ?? false);
            setScanned((prev) => (append ? prev + (page?.scanned ?? 0) : (page?.scanned ?? 0)));
            setSearchTotal(page?.total ?? 0);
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
                setSearchTotal(0);
                return;
            }
            if (q === activeKeyword) {
                return;
            }
            setActiveKeyword(q);
            setHits([]);
            setHitsHasMore(false);
            setScanned(0);
            setCursor({offsetRate: 0, offsetPeerId: 0, offsetPeerKind: "", offsetId: 0});
            runSearch(
                q,
                {offsetRate: 0, offsetPeerId: 0, offsetPeerKind: "", offsetId: 0},
                false
            );
        }, 350);
        return () => clearTimeout(timer);
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [keyword]);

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
                        className={
                            chat.id === activeId
                                ? "chat-item active"
                                : "chat-item"
                        }
                        onClick={() =>
                            onSelect(chat, undefined, query || undefined)
                        }
                    >
                        <ChatAvatar chat={chat} />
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
                            ? query.startsWith("#")
                                ? `正在搜索标签 ${query}…`
                                : "正在搜索消息…"
                            : query.startsWith("#")
                              ? `标签 ${query} 命中 ${searchTotal > 0 ? searchTotal : hits.length} 条 · 扫描 ${scanned} 条`
                              : `消息命中 ${searchTotal > 0 ? searchTotal : hits.length} 条 · 扫描 ${scanned} 条`}
                    </div>
                )}

                {hits.map((hit) => (
                    <button
                        key={`${hit.chatId}-${hit.message.id}`}
                        className="hit-item"
                        onClick={() => onSelect(stubChat(hit), hit.message.id)}
                        title="在会话里定位这条消息"
                    >
                        <HitAvatar chatId={hit.chatId} />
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
                            {hit.message.media && (() => {
                                // 相册命中：左栏也把同组文件数报出来，避免看起来只有一张。
                                const album = (hit.album ?? []).filter(
                                    (m) => m.media
                                );
                                const files =
                                    album.length > 1 ? album : [hit.message];
                                const bytes = files.reduce(
                                    (sum, m) => sum + (m.media?.size ?? 0),
                                    0
                                );
                                const first = files[0].media!;
                                return (
                                    <div className="hit-media">
                                        <span className="hit-media-icon">
                                            {extIcon(first.ext)}
                                        </span>
                                        <span className="hit-media-name">
                                            {first.name}
                                            {files.length > 1
                                                ? ` 等 ${files.length} 个文件`
                                                : ""}
                                        </span>
                                        <span className="muted hit-media-meta">
                                            {formatSize(bytes)}
                                            {first.width > 0 &&
                                            first.height > 0
                                                ? ` · ${first.width}×${first.height}`
                                                : ""}
                                        </span>
                                    </div>
                                );
                            })()}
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