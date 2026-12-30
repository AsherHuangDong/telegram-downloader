// 会话列表页：一个搜索框同时匹配会话名称与消息内容，输入即搜。
//
// 消息命中保持原来的信息块（头像 + 会话 + 时间 + 正文 + 文件信息），
// 页面底部是截图那套选项：最近搜索、下载所选 / 复制链接 / 全选、最新 / 过滤 / 下一页。
import {useEffect, useMemo, useRef, useState} from "react";
import {chats, ChatType} from "../api";
import type {Chat, ItemSpec, SearchHit} from "../api";
import {ChatAvatar} from "../ChatAvatar";
import {ErrorAlert} from "../components/ErrorAlert";
import {errorMessage, extIcon, formatSize, formatTime, isNearBottom} from "../utils";

const PAGE_SIZE = 50;
// 搜索一页只取这么多：够填满一屏，又不会让服务端多跑几轮。
const SEARCH_PAGE = 25;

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

    // ---- 会话：两份列表互不干扰 ----
    // base 是「没有搜索时」的会话列表，只在进页面时拉一次、之后按滚动续页；
    // found 是「输入关键词时」按名称匹配出来的会话。
    // 以前两件事共用一个数组：一搜索就把 base 覆盖掉，清空关键词只能重新拉一遍，
    // 于是整列会话闪一下、滚动位置也丢了。
    const [items, setItems] = useState<Chat[]>([]);
    const [offset, setOffset] = useState(0);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState("");
    const [hasMore, setHasMore] = useState(true);
    const listBusy = useRef(false);
    const baseLoaded = useRef(false);

    const [found, setFound] = useState<Chat[]>([]);
    const [foundOffset, setFoundOffset] = useState(0);
    const [foundHasMore, setFoundHasMore] = useState(false);
    // 进搜索前记一下会话列表的滚动位置，清空搜索时原地回位（不跳回顶部）。
    const baseScroll = useRef(0);
    const prevQuery = useRef("");

    // ---- 消息命中（全局搜索） ----
    const [activeKeyword, setActiveKeyword] = useState("");
    const [hits, setHits] = useState<SearchHit[]>([]);
    // 翻页游标放 ref（下面 cursorRef）：滚动续页要靠它拿到「最新」值，
    // 用 state 在连续 scroll 事件里会读到上一轮渲染的旧游标。
    const [hitsHasMore, setHitsHasMore] = useState(false);
    const [hitsLoading, setHitsLoading] = useState(false);
    const [scanned, setScanned] = useState(0);
    const [searchTotal, setSearchTotal] = useState(0);
    const hitsBusy = useRef(false);
    // 续页守卫：游标、还有没有下一页、已经见过的命中、连续空转页数、列表容器。
    // 服务端翻页游标是「包含式」的（下一页会再返回上一页最后一条），加上滚动
    // 事件会连着触发，不按 key 去重就会「一直刷同一批」。
    const hasMoreRef = useRef(false);
    const cursorRef = useRef({offsetRate: 0, offsetPeerId: 0, offsetPeerKind: "", offsetId: 0});
    const hitsSeen = useRef<Set<string>>(new Set());
    const zeroGain = useRef(0);
    const listRef = useRef<HTMLDivElement | null>(null);

    // 底部选项：排序、过滤、勾选、最近搜索。
    const [sortNewest, setSortNewest] = useState(true);
    const [hitFilter, setHitFilter] = useState<"all" | "media" | "link">("all");
    const [selected, setSelected] = useState<Record<string, boolean>>({});
    const [recent, setRecent] = useState<string[]>([]);
    const [note, setNote] = useState("");
    // 全部已读：先弹确认（一次性改动可能涉及上千条未读），再去服务端逐个会话标记。
    const [confirmRead, setConfirmRead] = useState(false);
    const [marking, setMarking] = useState(false);
    const [readNote, setReadNote] = useState("");
    // 已经对哪个会话发过 readHistory：同一个会话只发一次，来回切换不重复打 RPC。
    const readPeer = useRef(0);

    useEffect(() => {
        setRecent(readRecent());
    }, []);

    // 进入会话就算已读：先把本地徽标清掉（立刻可见），再让服务端 readHistory 归零，
    // 这样下次拉列表 / 手机上看到的也是已读，和官方客户端口径一致。
    useEffect(() => {
        if (!activeId || readPeer.current === activeId) {
            return;
        }
        readPeer.current = activeId;
        setItems((prev) =>
            prev.map((c) => (c.id === activeId ? {...c, unreadCount: 0} : c))
        );
        void chats.markRead(activeId).catch(() => {
            // 失败不回滚：下次拉会话列表时拿服务端的真实未读数
        });
    }, [activeId]);

    useEffect(() => {
        if (!note) {
            return;
        }
        const timer = setTimeout(() => setNote(""), 3000);
        return () => clearTimeout(timer);
    }, [note]);

    // 顶部浮层提示（已读结果等）几秒后自己消失，不占列表位置。
    useEffect(() => {
        if (!readNote) {
            return;
        }
        const timer = setTimeout(() => setReadNote(""), 4000);
        return () => clearTimeout(timer);
    }, [readNote]);

    // loadChats 拉会话列表。which = base（无搜索）/ found（名称匹配），两边各自记 offset，
    // 搜索不会动 base，清空搜索也不重新请求，直接把内存里的列表显示回去。
    const loadChats = async (
        which: "base" | "found",
        nextOffset: number,
        q: string,
        append: boolean,
        attempt = 0
    ) => {
        if (listBusy.current) {
            // 上一份列表还没回来：第一页稍后重试，别把这次搜索丢掉（否则会显示「没有匹配」）。
            if (!append && attempt < 4) {
                setTimeout(
                    () => void loadChats(which, nextOffset, q, append, attempt + 1),
                    200
                );
            }
            return;
        }
        listBusy.current = true;
        setLoading(true);
        try {
            const list = (await chats.list(nextOffset, PAGE_SIZE, q)) ?? [];
            // 会话这边同样按 type-id 去重：滚动会连着触发，offset 又在 state 里，
            // 同一页被追加两次时列表里就会出现重复的会话行。
            const merge = (prev: Chat[]) => {
                if (!append) {
                    return list;
                }
                const seen = new Set(prev.map((c) => `${c.type}-${c.id}`));
                return [...prev, ...list.filter((c) => !seen.has(`${c.type}-${c.id}`))];
            };
            if (which === "base") {
                setItems(merge);
                setOffset(nextOffset + list.length);
                setHasMore(list.length === PAGE_SIZE);
            } else {
                setFound(merge);
                setFoundOffset(nextOffset + list.length);
                setFoundHasMore(list.length === PAGE_SIZE);
            }
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            listBusy.current = false;
            setLoading(false);
        }
    };

    // 进页面先把会话列表拉一次；之后的滚动续页、搜索都不会再重拉这一份。
    useEffect(() => {
        if (baseLoaded.current) {
            return;
        }
        baseLoaded.current = true;
        void loadChats("base", 0, "", false);
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, []);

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
            // 最后一参 true = 不补相册：一次 RPC 就回来，和官方客户端一样快。
            const page = await chats.searchGlobal(query, "all", SEARCH_PAGE, next, true);
            const list = page?.hits ?? [];
            // 按 chatId-messageId 去重：翻页边界重复、滚动重复触发都会给出同一批，
            // 不去重就是「一直刷重复的数据」。
            if (!append) {
                hitsSeen.current = new Set();
            }
            const fresh: SearchHit[] = [];
            for (const hit of list) {
                const key = `${hit.chatId}-${hit.message.id}`;
                if (hitsSeen.current.has(key)) {
                    continue;
                }
                hitsSeen.current.add(key);
                fresh.push(hit);
            }
            setHits((prev) => (append ? [...prev, ...fresh] : fresh));
            const nextCursor = {
                offsetRate: page?.nextRate ?? 0,
                offsetPeerId: page?.nextPeerId ?? 0,
                offsetPeerKind: page?.nextPeerKind ?? "",
                offsetId: page?.nextOffsetId ?? 0,
            };
            cursorRef.current = nextCursor;
            // 这一页一条新的都没添 → 记一次空转；连续 3 页空转就停掉「自动」续页，
            // 但服务器的 hasMore 照实保存：手动点「下一页」还能继续（点一次清零）。
            zeroGain.current = append && fresh.length === 0 ? zeroGain.current + 1 : 0;
            const more = Boolean(page?.hasMore);
            hasMoreRef.current = more;
            setHitsHasMore(more);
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

    // 输入即搜：关键词变了只刷新「名称匹配」和「消息命中」，**不重拉 base 列表**。
    // 这样搜索结束/清空关键词时，原来的会话列表直接从内存显示回去，不会闪。
    useEffect(() => {
        const q = keyword.trim();
        const timer = setTimeout(() => {
            // 只有「关键词真的变了」才清错误条。
            // 以前这里无条件 setError("")：首屏列表加载失败（会话库被占/断网）刚把错误写上去，
            // 就被这个首轮 effect 抹掉，左栏只剩一句「没有会话」——等于空白，看不出错在哪。
            if (q !== activeKeyword) {
                setError("");
            }
            if (!q) {
                // 清空：命中清掉，会话列表原样留着（不请求、不重建 DOM）。
                setActiveKeyword("");
                setHits([]);
                setHitsHasMore(false);
                hasMoreRef.current = false;
                hitsSeen.current = new Set();
                zeroGain.current = 0;
                setScanned(0);
                setSearchTotal(0);
                setSelected({});
                setFound([]);
                setFoundOffset(0);
                setFoundHasMore(false);
                return;
            }
            if (q === activeKeyword) {
                return;
            }
            // 名称匹配单独一份，先清空再拉第一页。
            setFound([]);
            setFoundOffset(0);
            setFoundHasMore(false);
            void loadChats("found", 0, q, false);
            setActiveKeyword(q);
            setHits([]);
            setHitsHasMore(false);
            hasMoreRef.current = false;
            hitsSeen.current = new Set();
            zeroGain.current = 0;
            setScanned(0);
            setSelected({});
            const zero = {offsetRate: 0, offsetPeerId: 0, offsetPeerKind: "", offsetId: 0};
            cursorRef.current = zero;
            runSearch(q, zero, false);
        }, 350);
        return () => clearTimeout(timer);
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [keyword]);

    // 当前该续哪一份会话列表：有搜索时是 found，否则 base。
    const query = keyword.trim();
    const chatList = query ? found : items;

    // 清空搜索时把会话列表的滚动位置放回原处（内容是同一次渲染里换回来的，不会闪）。
    useEffect(() => {
        const el = listRef.current;
        const was = prevQuery.current;
        prevQuery.current = query;
        if (!el || !was || query) {
            return;
        }
        const timer = setTimeout(() => {
            el.scrollTop = baseScroll.current;
        }, 0);
        return () => clearTimeout(timer);
    }, [query]);
    const chatHasMore = query ? foundHasMore : hasMore;
    const chatOffset = query ? foundOffset : offset;

    // 滚到底：优先续消息命中，其次续会话（只续当前显示的那份）。
    const onScroll = (e: React.UIEvent<HTMLDivElement>) => {
        if (!isNearBottom(e.currentTarget)) {
            return;
        }
        if (activeKeyword && hasMoreRef.current && zeroGain.current < 3 && !hitsBusy.current) {
            void runSearch(activeKeyword, cursorRef.current, true);
            return;
        }
        if (chatHasMore && !loading) {
            void loadChats(query ? "found" : "base", chatOffset, query, true);
        }
    };

    // 哨兵：命中列表贴在底部、这一页又没把内容撑高时，浏览器不会再发 scroll 事件，
    // 于是「人在底部却没人续页」。每次命中变多都补一次判断：还在底部就接着要下一页。
    useEffect(() => {
        if (!activeKeyword || !hitsHasMore || hitsLoading || zeroGain.current >= 3) {
            return;
        }
        const el = listRef.current;
        if (!el) {
            return;
        }
        if (el.scrollHeight - el.scrollTop - el.clientHeight > 320) {
            return;
        }
        const timer = setTimeout(() => {
            if (!hitsBusy.current && hasMoreRef.current) {
                void runSearch(activeKeyword, cursorRef.current, true);
            }
        }, 80);
        return () => clearTimeout(timer);
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [hits, activeKeyword, hitsLoading, hitsHasMore]);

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

    // 已载入的会话数按「当前显示的那份」算，不然搜索时确认框会报 base 的条数。
    const empty = chatList.length === 0 && hits.length === 0 && !loading && !hitsLoading;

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

    /** markAllRead 真的执行「全部已读」；成功后本地把徽标清 0，不再重拉列表（重拉会整列闪一下）。 */
    const markAllRead = async () => {
        setConfirmRead(false);
        setMarking(true);
        setError("");
        try {
            const res = await chats.markAllRead();
            const tail = res.failed > 0 ? `，${res.failed} 个没成功（${res.errors?.[0] ?? "稍后重试"}）` : "";
            setReadNote(`已把 ${res.marked} 个会话标为已读${tail}`);
            const clear = (prev: Chat[]) =>
                prev.map((c) => (c.unreadCount > 0 ? {...c, unreadCount: 0} : c));
            setItems(clear);
            setFound(clear);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setMarking(false);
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
                    <span className="search-ico" aria-hidden="true">
                        <svg viewBox="0 0 20 20" width="14" height="14">
                            <circle
                                cx="8.6"
                                cy="8.6"
                                r="5.8"
                                fill="none"
                                stroke="currentColor"
                                strokeWidth="1.8"
                            />
                            <path
                                d="M12.9 12.9L17 17"
                                stroke="currentColor"
                                strokeWidth="1.8"
                                strokeLinecap="round"
                            />
                        </svg>
                    </span>
                    <input
                        className="input"
                        placeholder="搜索会话或消息内容…"
                        value={keyword}
                        onChange={(e) => {
                            const next = e.target.value;
                            // 从「没在搜」进入搜索：先记住原列表滚到哪了。
                            if (!query && next.trim() && listRef.current) {
                                baseScroll.current = listRef.current.scrollTop;
                            }
                            setKeyword(next);
                        }}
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
                <button
                    className="btn btn-ghost btn-icon"
                    disabled={marking}
                    title="把所有有未读的会话标记为已读（会先弹确认）"
                    onClick={() => setConfirmRead(true)}
                >
                    {marking ? (
                        <span className="marking-dot" />
                    ) : (
                        <svg viewBox="0 0 20 20" width="16" height="16" aria-hidden="true">
                            <path
                                d="M2.6 10.6l3.1 3.1 5.2-6.4M9.2 10.6l3.1 3.1 5.1-6.4"
                                fill="none"
                                stroke="currentColor"
                                strokeWidth="1.8"
                                strokeLinecap="round"
                                strokeLinejoin="round"
                            />
                        </svg>
                    )}
                </button>
            </div>

            {error && <ErrorAlert text={error} onClose={() => setError("")} />}

            <div className="chat-list" ref={listRef} onScroll={onScroll}>
                {empty && (
                    <div className="empty">
                        {query ? "没有匹配的会话或消息" : "没有会话"}
                    </div>
                )}

                {chatList.map((chat) => (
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

                {/* 命中保持原来的信息块：头像 + 会话 + 时间 + 正文 + 文件信息 */}
                {shownHits.map((hit) => {
                    const album = (hit.album ?? []).filter((m) => m.media);
                    const files = album.length > 1 ? album : [hit.message];
                    const media = files[0]?.media;
                    const bytes = files.reduce((sum, m) => sum + (m.media?.size ?? 0), 0);
                    return (
                        <div
                            key={hitKey(hit)}
                            className={
                                selected[hitKey(hit)]
                                    ? "hit-item-wrap selected"
                                    : "hit-item-wrap"
                            }
                        >
                            <input
                                type="checkbox"
                                className="hit-row-check"
                                checked={!!selected[hitKey(hit)]}
                                onChange={() => toggleOne(hit)}
                                title="勾选后可以批量下载 / 复制链接"
                            />
                            <button
                                className="hit-item"
                                onClick={() => onSelect(stubChat(hit), hit.message.id)}
                                title={`在会话里定位这条消息\n${hitLink(hit)}`}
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
                                    {media && (
                                        <div className="hit-media">
                                            <span className="hit-media-icon">
                                                {extIcon(media.ext)}
                                            </span>
                                            <span className="hit-media-name">
                                                {media.name}
                                                {files.length > 1
                                                    ? ` 等 ${files.length} 个文件`
                                                    : ""}
                                            </span>
                                            <span className="muted hit-media-meta">
                                                {formatSize(bytes)}
                                                {media.width > 0 && media.height > 0
                                                    ? ` · ${media.width}×${media.height}`
                                                    : ""}
                                            </span>
                                        </div>
                                    )}
                                </div>
                            </button>
                        </div>
                    );
                })}

                {(chatList.length > 0 || hits.length > 0) && (
                    <div className="list-footer muted">
                        {loading || hitsLoading
                            ? "加载中…"
                            : activeKeyword && hitsHasMore
                              ? "滚动到底部自动加载更多消息命中…"
                              : chatHasMore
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
                            onClick={() => {
                                // 手动点一次就解除「自动续页空转」的刹车。
                                zeroGain.current = 0;
                                void runSearch(activeKeyword, cursorRef.current, true);
                            }}
                        >
                            {hitsLoading ? "加载中…" : "下一页"}
                        </button>
                    </div>

                    {note && <div className="toast-inline">{note}</div>}
                </div>
            )}

            {/* 顶部浮层提示：不占列表位置，几秒后自己消失 */}
            {readNote && <div className="chat-toast">{readNote}</div>}

            {confirmRead && (
                <div
                    className="modal-backdrop"
                    onClick={() => setConfirmRead(false)}
                >
                    <div
                        className="modal-card"
                        onClick={(e) => e.stopPropagation()}
                    >
                        <h3>全部标为已读</h3>
                        <div className="muted modal-sub">
                            会把所有有未读的会话逐个标记为已读（当前已载入的{" "}
                            {Math.max(items.length, found.length)} 个会话里共{" "}
                            <strong>
                                {(query ? found : items).reduce(
                                    (sum, c) => sum + (c.unreadCount || 0),
                                    0
                                )}
                            </strong>{" "}
                            条未读）。只影响未读计数，不会动任何消息内容。
                        </div>
                        <div className="modal-actions">
                            <button
                                className="btn btn-ghost"
                                onClick={() => setConfirmRead(false)}
                            >
                                取消
                            </button>
                            <button
                                className="btn btn-primary"
                                onClick={() => void markAllRead()}
                            >
                                全部标为已读
                            </button>
                        </div>
                    </div>
                </div>
            )}
        </div>
    );
}
