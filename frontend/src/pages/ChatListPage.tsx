// 会话列表页：一个搜索框同时匹配会话名称与消息内容，输入即搜。
//
// 搜索结果按「一行一条」显示（时间 + 会话名 + 文本/文件名），并保留截图那套
// 底部选项：最近搜索、下载所选 / 复制链接 / 全选、最新 / 过滤 / 下一页。
import {useEffect, useMemo, useRef, useState} from "react";
import {chats, ChatType} from "../api";
import type {Chat, ItemSpec, SearchHit} from "../api";
import {ChatAvatar} from "../ChatAvatar";
import {errorMessage, formatTime, isNearBottom} from "../utils";

const PAGE_SIZE = 50;

// 最近搜索的词存本地，关掉客户端也还在。
const RECENT_KEY = "td.recentSearch";
const RECENT_MAX = 10;

function readRecent(): string[] {
    try {
        const raw = localStorage.getItem(RECENT_KEY);
        if (!raw) {
            return [];
        }
        const list = JSON.parse(raw);
        return Array.isArray(list) ? list.filter((x) => typeof x === "string") : [];
    } catch {
        return [];
    }
}

function writeRecent(list: string[]) {
    try {
        localStorage.setItem(RECENT_KEY, JSON.stringify(list));
    } catch {
        /* 隐私模式下写不了就算了 */
    }
}

/** stubChat 把一条全局搜索命中还原成可打开的会话。 */
function stubChat(hit: SearchHit): Chat {
    return {
        id: hit.chatId,
        type: ChatType.ChatChannel,
        title: hit.chatName,
        username: hit.chatUsername ?? "",
        lastMessageId: 0,
        lastDate: 0,
        unreadCount: 0,
        pinned: false,
        hasAvatar: false,
    };
}

/** hitKey 一条命中的唯一键（同一个会话里可能命中多条）。 */
function hitKey(hit: SearchHit) {
    return `${hit.chatId}-${hit.message.id}`;
}

/** hitLink 拼出这条消息的公开链接。 */
function hitLink(hit: SearchHit) {
    const id = hit.message.id;
    if (hit.chatUsername) {
        return `https://t.me/${hit.chatUsername}/${id}`;
    }
    return `https://t.me/c/${hit.chatId}/${id}`;
}

/** hitItems 把一条命中（含相册）转成下载条目，只取真正带媒体的。 */
function hitItems(hit: SearchHit): ItemSpec[] {
    const album = (hit.album ?? []).filter((m) => m.media);
    const files = album.length > 0 ? album : [hit.message];
    return files
        .filter((m) => m.media)
        .map((m) => ({
            chatId: hit.chatId,
            chatName: hit.chatName,
            messageId: m.id,
            originalName: m.media!.name,
            customName: "",
            caption: m.text ?? "",
        }));
}

export function ChatListPage({
    onSelect,
    onStartDownload,
    defaultDir = "",
    activeId = 0,
}: {
    /** keyword 非空表示这次是「搜索里点会话」：右栏应带着它去频道内搜。 */
    onSelect: (chat: Chat, messageId?: number, keyword?: string) => void;
    /** onStartDownload 把勾选的命中直接加入下载队列。 */
    onStartDownload?: (dir: string, items: ItemSpec[]) => Promise<void>;
    defaultDir?: string;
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

    // 底部选项：排序、过滤、勾选、最近搜索。
    const [sortNewest, setSortNewest] = useState(true);
    const [hitFilter, setHitFilter] = useState<"all" | "media" | "link">("all");
    const [selected, setSelected] = useState<Record<string, boolean>>({});
    const [recent, setRecent] = useState<string[]>([]);
    const [note, setNote] = useState("");

    useEffect(() => {
        setRecent(readRecent());
    }, []);

    useEffect(() => {
        if (!note) {
            return;
        }
        const timer = setTimeout(() => setNote(""), 3000);
        return () => clearTimeout(timer);
    }, [note]);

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
            if (!append) {
                // 新的一次搜索成功才记进「最近搜索」，翻页不重复记。
                const next = [query, ...readRecent().filter((x) => x !== query)].slice(0, RECENT_MAX);
                writeRecent(next);
                setRecent(next);
            }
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
                setSelected({});
                return;
            }
            if (q === activeKeyword) {
                return;
            }
            setActiveKeyword(q);
            setHits([]);
            setHitsHasMore(false);
            setScanned(0);
            setSelected({});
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

    // 过滤 + 排序只作用在已载入的命中上，不动服务端语义。
    const shownHits = useMemo(() => {
        let list = hits;
        if (hitFilter === "media") {
            list = list.filter((h) => h.message.hasMedia);
        } else if (hitFilter === "link") {
            list = list.filter((h) => (h.message.links ?? []).length > 0);
        }
        if (!sortNewest) {
            list = [...list].reverse();
        }
        return list;
    }, [hits, hitFilter, sortNewest]);

    const selectedHits = useMemo(
        () => shownHits.filter((h) => selected[hitKey(h)]),
        [shownHits, selected]
    );

    const empty = items.length === 0 && hits.length === 0 && !loading && !hitsLoading;

    const toggleOne = (hit: SearchHit) => {
        const key = hitKey(hit);
        setSelected((prev) => {
            const next = {...prev};
            if (next[key]) {
                delete next[key];
            } else {
                next[key] = true;
            }
            return next;
        });
    };

    const toggleAll = () => {
        if (selectedHits.length === shownHits.length) {
            setSelected({});
            return;
        }
        const next: Record<string, boolean> = {};
        for (const hit of shownHits) {
            next[hitKey(hit)] = true;
        }
        setSelected(next);
    };

    const downloadSelected = async () => {
        if (!onStartDownload) {
            return;
        }
        if (!defaultDir) {
            setNote("请先在设置里指定默认下载目录");
            return;
        }
        const targets = selectedHits.filter((h) => h.message.hasMedia || (h.album ?? []).some((m) => m.media));
        const specs = targets.flatMap(hitItems);
        if (specs.length === 0) {
            setNote("勾选的命中里没有可下载的媒体");
            return;
        }
        try {
            await onStartDownload(defaultDir, specs);
            setNote(`已加入下载队列：${specs.length} 个文件`);
            setSelected({});
        } catch (err) {
            setNote(errorMessage(err));
        }
    };

    const copySelected = async () => {
        if (selectedHits.length === 0) {
            return;
        }
        const text = selectedHits.map(hitLink).join("\n");
        try {
            await navigator.clipboard.writeText(text);
            setNote(`已复制 ${selectedHits.length} 条链接`);
        } catch {
            setNote("复制失败：系统剪贴板不可用");
        }
    };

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

                {/* 命中一行一条：勾选框 + 时间 + 会话名 + 文本/文件名，超出省略 */}
                <div className="hit-rows">
                    {shownHits.map((hit) => {
                        const album = (hit.album ?? []).filter((m) => m.media);
                        const files = album.length > 0 ? album : hit.message.media ? [hit.message] : [];
                        const first = files[0]?.media;
                        const count = files.length;
                        const text = hit.message.text?.replace(/\s+/g, " ").trim() ?? "";
                        const title = text || (first ? first.name : "（无文本）");
                        return (
                            <div
                                key={hitKey(hit)}
                                className={
                                    selected[hitKey(hit)]
                                        ? "hit-row selected"
                                        : "hit-row"
                                }
                                title={`${hit.chatName}\n${hitLink(hit)}`}
                            >
                                <input
                                    type="checkbox"
                                    className="hit-row-check"
                                    checked={!!selected[hitKey(hit)]}
                                    onChange={() => toggleOne(hit)}
                                />
                                <button
                                    className="hit-row-main"
                                    onClick={() =>
                                        onSelect(stubChat(hit), hit.message.id)
                                    }
                                >
                                    <span className="hit-row-time">
                                        [{formatTime(hit.message.date)}]
                                    </span>
                                    <span className="hit-row-chat">{hit.chatName}</span>
                                    <span className="hit-row-text">{title}</span>
                                    {count > 1 && (
                                        <span className="hit-row-count">
                                            {count} 个文件
                                        </span>
                                    )}
                                    {!!first && count <= 1 && (
                                        <span className="hit-row-media">📎</span>
                                    )}
                                </button>
                            </div>
                        );
                    })}
                </div>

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

            {/* 底部选项：最近搜索 / 批量动作 / 最新·过滤·下一页 */}
            {query !== "" && (
                <div className="hit-bar">
                    {recent.length > 0 && (
                        <div className="hit-recent">
                            <span className="hit-recent-label">🔥 最近</span>
                            {recent.map((word) => (
                                <button
                                    key={word}
                                    className={
                                        word === activeKeyword
                                            ? "hit-chip active"
                                            : "hit-chip"
                                    }
                                    onClick={() => setKeyword(word)}
                                >
                                    {word}
                                </button>
                            ))}
                        </div>
                    )}

                    <div className="hit-actions">
                        <button
                            className="btn btn-ghost btn-sm"
                            disabled={selectedHits.length === 0}
                            title="把勾选命中的媒体加入下载队列"
                            onClick={downloadSelected}
                        >
                            ⬇ 下载所选
                            {selectedHits.length > 0 ? ` ${selectedHits.length}` : ""}
                        </button>
                        <button
                            className="btn btn-ghost btn-sm"
                            disabled={selectedHits.length === 0}
                            title="复制勾选消息的公开链接"
                            onClick={copySelected}
                        >
                            🔗 复制链接
                        </button>
                        <button
                            className="btn btn-ghost btn-sm"
                            disabled={shownHits.length === 0}
                            onClick={toggleAll}
                        >
                            {selectedHits.length === shownHits.length && shownHits.length > 0
                                ? "取消全选"
                                : "全选"}
                        </button>
                    </div>

                    <div className="hit-pager">
                        <button
                            className={sortNewest ? "hit-page-btn active" : "hit-page-btn"}
                            title="切换新的在前 / 早的在前（只排已载入结果）"
                            onClick={() => setSortNewest((v) => !v)}
                        >
                            {sortNewest ? "最新" : "最早"}
                        </button>
                        <select
                            className="hit-page-btn"
                            value={hitFilter}
                            title="只筛已载入的命中"
                            onChange={(e) =>
                                setHitFilter(e.target.value as "all" | "media" | "link")
                            }
                        >
                            <option value="all">全部</option>
                            <option value="media">含媒体</option>
                            <option value="link">带链接</option>
                        </select>
                        <button
                            className="hit-page-btn"
                            disabled={!hitsHasMore || hitsLoading}
                            title="手动载入下一页命中"
                            onClick={() => runSearch(activeKeyword, cursor, true)}
                        >
                            {hitsLoading ? "加载中…" : "下一页"}
                        </button>
                    </div>

                    {note && <div className="toast-inline">{note}</div>}
                </div>
            )}
        </div>
    );
}
