// 片库页：先选一个频道 / 群组，再实时搜它历史里的媒体消息。
//
// 区别：数据全部来自 Telegram 服务端（messages.search / getHistory），
// 关键词一改就重新问服务端，滚到底自动续页；不再需要「同步最新 /
// 继续往前挖」这类手动建本地索引的步骤。
import {useCallback, useEffect, useMemo, useRef, useState} from "react";
import {chats, history, player} from "../api";
import type {ItemSpec, MsgEntry, SearchHit} from "../api";
import {MediaViewer} from "../components/MediaViewer";
import type {ViewerItem} from "../components/MediaViewer";
import {errorMessage, extIcon, formatSize, formatTime, isNearBottom} from "../utils";

const PAGE = 60;
// ROUNDS_FIRST / ROUNDS_PAGE：一次请求最多向服务端要几批（每批 100 条原始消息）。
//
// 片库默认走「全部媒体」，服务端没有等价过滤器，只能一批批扫再本地筛。实测
// （关键词「纯」，全部已加入频道）：1 批约 0.8s 只出 25 条左右，2 批约 1.1s 就能凑满
// 一页 60 条。之前第一页只要 1 批，结果第一屏只有 25 行、还得靠后台续页补，补页
// 又容易被「停在底部没有新的滚动事件」卡住——现在第一页也扫 2 批，一次就把屏铺满。
const ROUNDS_FIRST = 2;
const ROUNDS_PAGE = 2;
const MB = 1024 * 1024;

/** 大小筛选项：与后端 minSize/maxSize 一一对应。 */
const SIZE_FILTERS = [
    {key: "all", label: "不限大小", min: 0, max: 0},
    {key: "small", label: "小于 50 MB", min: 0, max: 50 * MB},
    {key: "mid", label: "50–500 MB", min: 50 * MB, max: 500 * MB},
    {key: "big", label: "大于 500 MB", min: 500 * MB, max: 0},
] as const;

/** 类型筛选项：空串表示全部。 */
const KIND_FILTERS = [
    {key: "", label: "全部"},
    {key: "video", label: "视频"},
    {key: "photo", label: "图片"},
    {key: "audio", label: "音频"},
    {key: "file", label: "文件"},
] as const;


/** 一个频道在「选择频道」下拉里的选项。 */
interface ChatOption {
    id: number;
    title: string;
    kind: string;
}

/** kindOfMedia 把一条媒体消息归到界面上那四类（后端只分 photo / document）。 */
function kindOfMedia(media: {kind: string; ext: string} | null | undefined): string {
    if (!media) {
        return "";
    }
    if (media.kind === "photo") {
        return "photo";
    }
    switch (extIcon(media.ext)) {
        case "🎬":
            return "video";
        case "🎵":
            return "audio";
        case "🖼":
            return "photo";
        default:
            return "file";
    }
}

/** kindFilter 与界面的类型 chip 对齐，服务端搜完再在本地精确筛一道。 */
function kindMatched(kind: string, entry: MsgEntry): boolean {
    switch (kind) {
        case "video":
            return entry.kind === "video";
        case "photo":
            return entry.kind === "photo";
        case "audio":
            return entry.kind === "audio";
        case "file":
            return entry.kind === "file";
        default:
            return true;
    }
}

/** mergeCounts 翻页时把新一页的类型计数累加到已有序上。 */
function mergeCounts(base: Record<string, number>, add: Record<string, number>) {
    const out: Record<string, number> = {...base};
    for (const [k, n] of Object.entries(add)) {
        out[k] = (out[k] ?? 0) + n;
    }
    return out;
}

/** entryOf 把服务端的一条消息（或相册里的一项）变成列表行。 */
function entryOf(hit: SearchHit, msg: SearchHit["message"]): MsgEntry | null {
    const media = msg.media;
    return {
        chatId: hit.chatId,
        messageId: msg.id,
        date: msg.date,
        kind: kindOfMedia(media),
        documentId: 0,
        size: media?.size ?? 0,
        mime: "",
        name: media?.name ?? msg.text?.slice(0, 60) ?? "",
        caption: msg.text ?? "",
        groupedId: msg.groupedId ?? 0,
        duration: media?.duration ?? 0,
        width: media?.width ?? 0,
        height: media?.height ?? 0,
        forwardChatId: 0,
        forwardName: "",
        forwardMsgId: 0,
        indexedAt: "",
        chatTitle: hit.chatName,
        dupCount: 0,
        downloaded: false,
        savedPath: "",
    };
}

/** hitsToEntries 展开命中：相册命中整组铺开。
 *
 * 片库只收「带媒体」的命中：纯文本（比如只贴了个链接的通知）不属于这一页，
 * 之前把它们也塞进来，导致「全部」有数、视频/音频/图片全是 0。
 */
function hitsToEntries(hits: SearchHit[]): MsgEntry[] {
    const out: MsgEntry[] = [];
    for (const hit of hits) {
        const album = (hit.album ?? []).filter((m) => m.media);
        if (album.length > 0) {
            for (const m of album) {
                const e = entryOf(hit, m);
                if (e) {
                    out.push(e);
                }
            }
            continue;
        }
        if (!hit.message.media) {
            continue;
        }
        const e = entryOf(hit, hit.message);
        if (e) {
            out.push(e);
        }
    }
    return out;
}

// 缩略图缓存：同一会话同一条消息只取一次，翻页来回不会重复拉图。
const thumbCache = new Map<string, string>();

/** extOf 从文件名取扩展名（不带点），用于拿不到缩略图时的类型图标。 */
function extOf(name: string): string {
    const i = name.lastIndexOf(".");
    return i >= 0 ? name.slice(i + 1) : "";
}

/** kindLabel 把媒体种类翻成中文标签。 */
function kindLabel(kind: string): string {
    switch (kind) {
        case "video":
            return "视频";
        case "photo":
            return "图片";
        case "audio":
            return "音频";
        case "file":
            return "文件";
        default:
            return kind || "媒体";
    }
}

/** durationText 把秒数格式化成 m:ss。 */
function durationText(seconds: number): string {
    if (!seconds || seconds <= 0) {
        return "";
    }
    const m = Math.floor(seconds / 60);
    const s = Math.round(seconds % 60);
    return `${m}:${String(s).padStart(2, "0")}`;
}

/** LibThumb 是列表里的预览小图：滚到附近才取，取不到就显示类型图标。 */
function LibThumb({entry}: {entry: MsgEntry}) {
    const key = `${entry.chatId}:${entry.messageId}`;
    const holder = useRef<HTMLDivElement | null>(null);
    const [visible, setVisible] = useState(false);
    const [src, setSrc] = useState(thumbCache.get(key) ?? "");
    const [failed, setFailed] = useState(false);

    useEffect(() => {
        const el = holder.current;
        if (!el || visible) {
            return;
        }
        const io = new IntersectionObserver(
            (items) => {
                if (items.some((it) => it.isIntersecting)) {
                    setVisible(true);
                    io.disconnect();
                }
            },
            {rootMargin: "200px"}
        );
        io.observe(el);
        return () => io.disconnect();
    }, [visible]);

    useEffect(() => {
        if (!visible || src || failed) {
            return;
        }
        let alive = true;
        void (async () => {
            try {
                const url = await player.thumb(entry.chatId, entry.messageId, 320);
                if (!alive) {
                    return;
                }
                thumbCache.set(key, url);
                setSrc(url);
            } catch {
                if (alive) {
                    setFailed(true);
                }
            }
        })();
        return () => {
            alive = false;
        };
    }, [visible, src, failed, key, entry.chatId, entry.messageId]);

    return (
        <div className="library-thumb" ref={holder}>
            {src ? (
                <img src={src} alt="" loading="lazy" draggable={false} />
            ) : (
                <span className="library-thumb-icon">
                    {extIcon(extOf(entry.name))}
                </span>
            )}
        </div>
    );
}

/** 一行显示：单条条目，或者一整组相册（groupedId 相同的多条）。 */
interface LibGroup {
    /** 组标识：单条是 chatId:messageId，相册是 chatId:g<groupedId>。 */
    key: string;
    /** 相册整组为 true。 */
    album: boolean;
    /** 组内条目，顺序与列表一致。 */
    members: MsgEntry[];
}

/** groupRows 把同会话同 groupedId 的条目收成一组，其余各自成组。 */
function groupRows(rows: MsgEntry[]): LibGroup[] {
    const out: LibGroup[] = [];
    const index = new Map<string, LibGroup>();
    for (const entry of rows) {
        const single = `${entry.chatId}:${entry.messageId}`;
        if (entry.groupedId === 0) {
            out.push({key: single, album: false, members: [entry]});
            continue;
        }
        const key = `${entry.chatId}:g${entry.groupedId}`;
        const hit = index.get(key);
        if (hit) {
            hit.members.push(entry);
            continue;
        }
        const group: LibGroup = {key, album: true, members: [entry]};
        index.set(key, group);
        out.push(group);
    }
    return out;
}

/** LibRow 是列表里的一条（相册展开后的一条也在用）。 */
function LibRow({
    entry,
    isSel,
    inAlbum,
    onToggle,
    onView,
}: {
    entry: MsgEntry;
    isSel: boolean;
    /** 是否是相册展开出来的成员行（缩进、不再重复「相册」徽标）。 */
    inAlbum: boolean;
    onToggle: (entry: MsgEntry) => void;
    /** 点「播放 / 预览」：不下载，直接在浮层里看。 */
    onView: (entry: MsgEntry) => void;
}) {
    const dur = durationText(entry.duration);
    // 能不能看：视频 / 音频能播，图片能放大；纯文件只能下载。
    const viewable =
        entry.kind === "video" || entry.kind === "audio" || entry.kind === "photo";
    return (
        <div
            className={
                "library-row" +
                (isSel ? " is-selected" : "") +
                (inAlbum ? " library-row-in-album" : "")
            }
            onClick={() => onToggle(entry)}
            title={entry.caption || entry.name}
        >
            <label className="library-check" onClick={(e) => e.stopPropagation()}>
                <input type="checkbox" checked={isSel} onChange={() => onToggle(entry)} />
            </label>
            <div
                className={viewable ? "library-thumb-hit" : undefined}
                onClick={(e) => {
                    if (!viewable) {
                        return;
                    }
                    e.stopPropagation();
                    onView(entry);
                }}
                title={viewable ? "点这里直接看，不用先下载" : undefined}
            >
                <LibThumb entry={entry} />
            </div>
            <div className="library-main">
                <div className="library-name">{entry.name}</div>
                <div className="library-meta muted">
                    <span className="library-chat-name">
                        {entry.chatTitle || `会话 ${entry.chatId}`}
                    </span>
                    <span>{formatSize(entry.size)}</span>
                    <span>{formatTime(entry.date)}</span>
                    {dur && <span>{dur}</span>}
                    {entry.width > 0 && entry.height > 0 && (
                        <span>
                            {entry.width}×{entry.height}
                        </span>
                    )}
                    {!inAlbum && entry.groupedId !== 0 && (
                        <span className="badge">相册</span>
                    )}
                    {entry.dupCount > 1 && (
                        <span
                            className="badge badge-dup"
                            title={`同一份文件在片库里出现 ${entry.dupCount} 次（转发 / 多会话搬运）；下载时只会占一份空间`}
                        >
                            重复 ×{entry.dupCount}
                        </span>
                    )}
                    {entry.downloaded && (
                        <span
                            className="badge badge-done"
                            title={entry.savedPath ? `本地已有：${entry.savedPath}` : "本地已有同一份文件"}
                        >
                            已下载
                        </span>
                    )}
                    {entry.forwardName !== "" && (
                        <span className="badge">转发自 {entry.forwardName}</span>
                    )}
                </div>
                {entry.caption && <div className="library-caption">{entry.caption}</div>}
            </div>
            {viewable && (
                <button
                    className="btn btn-ghost btn-xs library-view-btn"
                    onClick={(e) => {
                        e.stopPropagation();
                        onView(entry);
                    }}
                    title={
                        entry.kind === "photo"
                            ? "看原图，可放大拖动"
                            : "边下边播，不用先下载到磁盘"
                    }
                >
                    {entry.kind === "photo" ? "预览" : "播放"}
                </button>
            )}
            <span className="library-kind">{kindLabel(entry.kind)}</span>
        </div>
    );
}

export function LibraryPage({
    defaultDir,
    onStartDownload,
}: {
    /** 默认下载目录（来自设置）。 */
    defaultDir: string;
    /** 入队下载：与「会话」页共用同一条入口，入队后自动切到任务页。 */
    onStartDownload: (dir: string, items: ItemSpec[]) => Promise<void>;
}) {
    // ---- 频道与查询条件 ----
    const [options, setOptions] = useState<ChatOption[]>([]);
    // 0 = 还没选频道：这一页不加载任何数据，先让人指定一个频道。
    const [chatId, setChatId] = useState(0);
    const [error, setError] = useState("");
    const [notice, setNotice] = useState("");

    const [keyword, setKeyword] = useState("");
    const [debounced, setDebounced] = useState("");
    const [kind, setKind] = useState("");
    const [sizeKey, setSizeKey] = useState<string>("all");

    // ---- 结果 ----
    const [rows, setRows] = useState<MsgEntry[]>([]);
    const [total, setTotal] = useState(0);
    const [kinds, setKinds] = useState<Record<string, number>>({});
    // 服务端翻页游标：单频道用 oldestId；跨频道（全部）用全局四元组。
    const [cursor, setCursor] = useState(0);
    const gCursorRef = useRef({rate: 0, peerId: 0, peerKind: "", offsetId: 0});
    const [hasMore, setHasMore] = useState(false);
    const [loading, setLoading] = useState(false);

    // 多选：key 是 chatId:messageId，值保留整条记录，入队时不用再查。
    const [selected, setSelected] = useState<Record<string, MsgEntry>>({});
    // 相册整组是否展开（默认折叠成一行）。
    const [expanded, setExpanded] = useState<Record<string, boolean>>({});
    const [verifying, setVerifying] = useState(false);
    // 服务端报告的总命中数（拿不到可能是 0）。
    const [hitTotal, setHitTotal] = useState(0);
    // 预览 / 播放浮层：指向 shown 里的下标，-1 表示没开。
    const [viewerIndex, setViewerIndex] = useState(-1);

    const reqSeq = useRef(0);
    // fillTick 每次请求结束 +1：让「后台续页」的 effect 即使这一页没添上新条目也会重新评估。
    const [fillTick, setFillTick] = useState(0);
    // zeroGain 连续没添上新条目的页数，到 3 就停掉自动续页，免得空转。
    // （服务端一批里可能全是已经见过的重复消息，所以按「新条目」算，不按「拿到几条」算。）
    const zeroGain = useRef(0);
    // 已经加载过的 chatId:messageId，用来判断这一页到底添了几条新的。
    const seenKeys = useRef<Set<string>>(new Set());
    // 翻页游标与「有没有下一页」的镜像：滚动 / 预取回调里要读到最新值，不能等重渲染。
    const cursorRef = useRef(0);
    const hasMoreRef = useRef(false);
    // inflight 挡住并发续页：滚动到底和后台预取可能同一时刻都想加一页。
    const inflight = useRef(false);
    // loadingRef 是 loading 的镜像：请求进行中时任何续页都不要插进来，
    // 否则会拿着旧游标发请求、把刚搜出来的第一页顶掉。
    const loadingRef = useRef(false);
    // markerRef 指向列表末尾的哨兵：它在可视区附近就继续加载，见下面的 effect。
    const markerRef = useRef<HTMLDivElement | null>(null);

    // 关键词防抖：输入即搜，但不停顿就不发请求。
    useEffect(() => {
        const timer = window.setTimeout(() => setDebounced(keyword.trim()), 300);
        return () => window.clearTimeout(timer);
    }, [keyword]);

    // 会话列表：只有频道 / 群组能按消息搜，私聊也留着但排在后面。
    const refreshChats = useCallback(async () => {
        try {
            const remote = await chats.list(0, 300, "");
            const list: ChatOption[] = remote.map((c) => ({
                id: c.id,
                title: c.title || `会话 ${c.id}`,
                kind: c.username ? "public" : "private",
            }));
            list.sort((a, b) => a.title.localeCompare(b.title, "zh-CN"));
            setOptions(list);
        } catch (err) {
            setError(errorMessage(err));
        }
    }, []);

    useEffect(() => {
        void refreshChats();
    }, [refreshChats]);

    const current = useMemo(
        () => options.find((o) => o.id === chatId),
        [options, chatId]
    );

    // 查询：条件变化或翻页时都走这里。reqSeq 保证只采用最后一次请求的结果。
    //
    // chatId = 0 → 跨全部已加入的频道搜（messages.searchGlobal，官方客户端那套）；
    // chatId > 0 → 只搜这一个频道（messages.search）。
    const runQuery = useCallback(
        async (nextOffsetId: number, append: boolean, resetGlobal = false) => {
            const global = chatId === 0;
            const fresh = resetGlobal || !append;
            const seq = ++reqSeq.current;

            // 跨频道搜必须有词：服务端不接受「空关键词 + 全部会话」。
            if (global && !debounced) {
                setRows([]);
                setTotal(0);
                setKinds({});
                setHasMore(false);
                setHitTotal(0);
                hasMoreRef.current = false;
                zeroGain.current = 0;
                seenKeys.current = new Set();
                return;
            }

            // 服务端范围固定要「全部媒体」：这样一次请求里就有图片和文件，
            // 类型 chip 只是本地筛，四个 chip 的数字才对得上；单按 document 请求
            // 会让「图片」永远是 0，按 all 请求又会混进纯文本。
            const kindParam = "media";

            // 重新搜第一页时先把「有下一页」关掉：这段时间里滚到底也不该用旧游标续页。
            if (!append) {
                hasMoreRef.current = false;
                cursorRef.current = 0;
                zeroGain.current = 0;
            }
            loadingRef.current = true;
            setLoading(true);
            setError("");
            // noAlbum 传 false：要整组相册。服务端只命中「带文字」的那一条，同一相册里
            // 另外几张没有文字就搜不到；不补相册的话片库里一部剧的相册只剩第一集，
            // 用户看到的就是「一条消息多个文件，只搜出第一个」。后端并发补组（4 路、
            // 20 组、4s 预算），一页多花约半秒，换结果完整。
            try {
                const page = global
                    ? await chats.searchGlobal(
                          debounced,
                          kindParam,
                          PAGE,
                          {
                              offsetRate: fresh ? 0 : gCursorRef.current.rate,
                              offsetPeerId: fresh ? 0 : gCursorRef.current.peerId,
                              offsetPeerKind: fresh ? "" : gCursorRef.current.peerKind,
                              offsetId: fresh ? 0 : gCursorRef.current.offsetId,
                          },
                          false,
                          append ? ROUNDS_PAGE : ROUNDS_FIRST
                      )
                    : await chats.search(
                          chatId,
                          debounced,
                          kindParam,
                          PAGE,
                          nextOffsetId,
                          false,
                          append ? ROUNDS_PAGE : ROUNDS_FIRST
                      );
                if (seq !== reqSeq.current) {
                    return;
                }
                const hits = page.hits ?? [];
                const loaded = hitsToEntries(hits);
                // 各类型数量按「未筛类型」的这批结果算，否则切到某个 chip 后其它都变 0。
                const counts: Record<string, number> = {};
                for (const e of loaded) {
                    counts[e.kind] = (counts[e.kind] ?? 0) + 1;
                }
                // 这一页真正添了几条新的：服务端翻页会返回大量已见过的重复消息，
                // 用它决定「自动续页还要不要继续」，否则会拿重复页当有进展、空转不停。
                let added = 0;
                if (!append) {
                    seenKeys.current = new Set();
                }
                for (const e of loaded) {
                    const key = `${e.chatId}:${e.messageId}`;
                    if (!seenKeys.current.has(key)) {
                        seenKeys.current.add(key);
                        added++;
                    }
                }
                setRows((prev) => {
                    if (!append) {
                        return loaded;
                    }
                    const seen = new Set(prev.map((r) => `${r.chatId}:${r.messageId}`));
                    return [...prev, ...loaded.filter((r) => !seen.has(`${r.chatId}:${r.messageId}`))];
                });
                // 连续几页都没添上新条目就停掉自动续页（媒体很稀的频道会遇到）。
                zeroGain.current = append && added === 0 ? zeroGain.current + 1 : 0;
                setFillTick((n) => n + 1);
                setTotal(page.total ?? loaded.length);
                setHitTotal(loaded.length > 0 ? page.total ?? loaded.length : 0);
                setKinds((prev) => (append ? mergeCounts(prev, counts) : counts));
                hasMoreRef.current = Boolean(page.hasMore);
                setHasMore(Boolean(page.hasMore));
                if (global) {
                    gCursorRef.current = {
                        rate: page.nextRate ?? 0,
                        peerId: page.nextPeerId ?? 0,
                        peerKind: page.nextPeerKind ?? "",
                        offsetId: page.nextOffsetId ?? 0,
                    };
                } else {
                    cursorRef.current = page.oldestId ?? 0;
                    setCursor(page.oldestId ?? 0);
                }
            } catch (err) {
                if (seq === reqSeq.current) {
                    setError(errorMessage(err));
                }
            } finally {
                if (seq === reqSeq.current) {
                    loadingRef.current = false;
                    setLoading(false);
                }
            }
        },
        [chatId, debounced]
    );

    // 条件一变就回到第一页（保留已选，方便连续挑）。
    useEffect(() => {
        void runQuery(0, false, true);
    }, [runQuery]);

    const listRef = useRef<HTMLDivElement | null>(null);

    // loadMore 加一页。滚动到底、哨兵进入可视区、后台预取都走这一个入口：
    // - inflight 挡住并发，避免同一时刻发两次请求、游标被覆盖；
    // - 用 ref 读最新的 hasMore / cursor，不受闭包旧值影响。
    const loadMore = useCallback(async () => {
        if (inflight.current || loadingRef.current || !hasMoreRef.current) {
            return;
        }
        inflight.current = true;
        try {
            await runQuery(cursorRef.current, true);
        } finally {
            inflight.current = false;
        }
    }, [runQuery]);

    // 滚到底部自动续页（滚轮 / 拖滚动条 / 触摸都算）。
    // 用户亲手滚到底 = 明确想再看一些：把「连续空页」计数清零，让链条重新启动
    // （自动续页因连续 3 页没有新条目停下后，用户再滚一次仍然有效）。
    const onListScroll = (e: React.UIEvent<HTMLDivElement>) => {
        if (isNearBottom(e.currentTarget, 320)) {
            zeroGain.current = 0;
            void loadMore();
        }
    };

    // 哨兵在可视区附近就继续加载，并且「加载完还没离开可视区就接着加载下一页」。
    //
    // 之前只靠 scroll 事件：请求回来若没把列表撑高（服务端返回的很多是已经见过的
    // 重复消息，或被类型 / 大小筛选挡掉），用户还停在原地、不会再产生 scroll 事件，
    // 只能再上拉几次才碰巧触发——这就是「反复上拉才继续加载」的根因。
    // 现在改成「只要底部的哨兵还看得见，就自动补下一页」，直到：
    //   - 没有下一页（hasMore=false），或
    //   - 连续 3 页都没添上新条目（zeroGain，媒体很稀 / 一直在重复时停下来）。
    useEffect(() => {
        if (loading || !hasMore || zeroGain.current >= 3) {
            return;
        }
        const el = listRef.current;
        const marker = markerRef.current;
        if (!el || !marker) {
            return;
        }
        const listBottom = el.getBoundingClientRect().bottom;
        const markerTop = marker.getBoundingClientRect().top;
        const shortList = rows.length < PAGE;
        const notFilled = el.scrollHeight <= el.clientHeight + 40;
        const markerNear = markerTop <= listBottom + 320;
        if (shortList || notFilled || markerNear) {
            void loadMore();
        }
    }, [rows.length, loading, hasMore, cursor, fillTick, loadMore]);

    /** 核对本地文件：把「历史说下完了、文件却没了」的记录标出来。 */
    const verifyFiles = async () => {
        setVerifying(true);
        setError("");
        setNotice("");
        try {
            const res = await history.verifyFiles();
            setNotice(
                `核对完成：查了 ${res.checked} 条，丢失 ${res.missing} 条，恢复 ${res.restored} 条` +
                    (res.missing > 0
                        ? "（丢失的条目已取消「已下载」标记，可重新下载）"
                        : "")
            );
            await runQuery(0, false);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setVerifying(false);
        }
    };

    const toggle = (entry: MsgEntry) => {
        const key = `${entry.chatId}:${entry.messageId}`;
        setSelected((prev) => {
            const next = {...prev};
            if (next[key]) {
                delete next[key];
            } else {
                next[key] = entry;
            }
            return next;
        });
    };

    /** toggleMany 一次勾/取消一整组（相册整组、全选都走这里）。 */
    const toggleMany = (entries: MsgEntry[], on: boolean) => {
        setSelected((prev) => {
            const next = {...prev};
            for (const e of entries) {
                const key = `${e.chatId}:${e.messageId}`;
                if (on) {
                    next[key] = e;
                } else {
                    delete next[key];
                }
            }
            return next;
        });
    };

    // 类型 / 大小是纯本地筛：切 chip 不该重新问服务端，所以放在渲染层算。
    const shown = useMemo(() => {
        const size = SIZE_FILTERS.find((s) => s.key === sizeKey) ?? SIZE_FILTERS[0];
        return rows.filter((e) => {
            if (kind && !kindMatched(kind, e)) {
                return false;
            }
            if (size.min > 0 && e.size < size.min) {
                return false;
            }
            if (size.max > 0 && e.size > size.max) {
                return false;
            }
            return true;
        });
    }, [rows, kind, sizeKey]);

    const groups = useMemo(() => groupRows(shown), [shown]);

    const selectedList = useMemo(() => Object.values(selected), [selected]);
    const selectedBytes = useMemo(
        () => selectedList.reduce((sum, e) => sum + (e.size || 0), 0),
        [selectedList]
    );
    const allVisibleSelected = shown.length > 0 && shown.every((r) => selected[`${r.chatId}:${r.messageId}`]);

    // 预览浮层的数据：当前列表顺序，翻「上一个 / 下一个」跟列表一致。
    const viewerItems = useMemo<ViewerItem[]>(
        () =>
            shown.map((e) => ({
                chatId: e.chatId,
                messageId: e.messageId,
                name: e.name,
                size: e.size,
                kind: e.kind,
            })),
        [shown]
    );

    // openView 点「播放 / 预览」：不下载、不离开片库，直接开浮层。
    const openView = useCallback(
        (entry: MsgEntry) => {
            const idx = shown.findIndex(
                (e) => e.chatId === entry.chatId && e.messageId === entry.messageId
            );
            if (idx >= 0) {
                setViewerIndex(idx);
            }
        },
        [shown]
    );

    // downloadFromViewer 浮层里的「下载」：单条入队，落到默认目录。
    const downloadFromViewer = useCallback(
        async (item: ViewerItem) => {
            const entry = shown.find(
                (e) => e.chatId === item.chatId && e.messageId === item.messageId
            );
            if (!entry) {
                return;
            }
            if (!defaultDir) {
                setError("还没有设置下载目录，先去「设置」里选一个");
                return;
            }
            try {
                await onStartDownload(defaultDir, [
                    {
                        chatId: entry.chatId,
                        chatName: entry.chatTitle,
                        messageId: entry.messageId,
                        docId: entry.documentId,
                        originalName: entry.name,
                        customName: "",
                        caption: entry.caption,
                    },
                ]);
            } catch (err) {
                setError(errorMessage(err));
            }
        },
        [shown, defaultDir, onStartDownload]
    );

    const toggleAllVisible = () => {
        if (allVisibleSelected) {
            setSelected((prev) => {
                const next = {...prev};
                for (const r of shown) {
                    delete next[`${r.chatId}:${r.messageId}`];
                }
                return next;
            });
            return;
        }
        setSelected((prev) => {
            const next = {...prev};
            for (const r of shown) {
                next[`${r.chatId}:${r.messageId}`] = r;
            }
            return next;
        });
    };

    const startDownload = async () => {
        if (selectedList.length === 0) {
            return;
        }
        if (!defaultDir) {
            setError("还没有设置下载目录，先去「设置」里选一个");
            return;
        }
        const items: ItemSpec[] = selectedList.map((e) => ({
            chatId: e.chatId,
            chatName: e.chatTitle,
            messageId: e.messageId,
            docId: e.documentId,
            originalName: e.name,
            customName: "",
            caption: e.caption,
        }));
        try {
            await onStartDownload(defaultDir, items);
            setSelected({});
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    // 当前范围内的命中数：用各类型计数相加，避免「全部」的数和其它 chip 口径不一致。
    const scopeTotal = useMemo(() => {
        const sum = Object.values(kinds).reduce((acc, n) => acc + n, 0);
        return sum > 0 ? sum : total;
    }, [kinds, total]);

    return (
        <div className="page library-page">
            <div className="page-header">
                <div className="header-title">
                    <h2>片库</h2>
                    <span className="muted">
                        {keyword.trim()
                            ? `${hitTotal > 0 ? hitTotal : shown.length} 条命中 · ${
                                  current ? current.title : "全部已加入的频道"
                              }`
                            : current
                              ? `${hitTotal > 0 ? hitTotal : shown.length} 条 · 最新媒体`
                              : "全部频道 · 输入关键词即搜"}
                    </span>
                </div>
                <div className="header-actions">
                    <select
                        className="input library-select"
                        value={chatId}
                        onChange={(e) => {
                            setChatId(Number(e.target.value));
                            setSelected({});
                        }}
                        title="默认跨全部已加入的频道搜；也可以只搜某一个频道"
                    >
                        <option value={0}>全部已加入的频道</option>
                        {options.map((o) => (
                            <option key={o.id} value={o.id}>
                                {o.title}
                            </option>
                        ))}
                    </select>
                    <button
                        className="btn btn-ghost btn-sm"
                        disabled={verifying}
                        onClick={() => void verifyFiles()}
                        title="检查已下载记录里的文件是否还在；被挪走/删掉的会取消「已下载」标记"
                    >
                        {verifying ? "核对中…" : "核对本地文件"}
                    </button>
                    <button
                        className="btn btn-ghost btn-sm"
                        onClick={() => {
                            // 会话列表会变，顺便重新问一遍当前频道的消息。
                            void refreshChats();
                            void runQuery(0, false);
                        }}
                        title="重新读取会话列表，并刷新当前频道的命中"
                    >
                        刷新
                    </button>
                </div>
            </div>
            {error && <div className="alert alert-error">{error}</div>}
            {notice && !error && (
                <div className="alert alert-info library-notice">{notice}</div>
            )}

            <div className="library-toolbar">
                <div className="search-wrap library-search">
                    <input
                        className="input"
                        placeholder="在片库里搜文件名或文案…"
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

                <div className="library-chips">
                    {KIND_FILTERS.map((f) => {
                        const count = f.key ? kinds[f.key] ?? 0 : scopeTotal;
                        return (
                            <button
                                key={f.key || "all"}
                                className={
                                    kind === f.key
                                        ? "library-chip active"
                                        : "library-chip"
                                }
                                onClick={() => setKind(f.key)}
                                title={f.key ? `${f.label}共 ${count} 条` : "不限类型"}
                            >
                                {f.label}
                                <span className="library-chip-count">{count}</span>
                            </button>
                        );
                    })}
                </div>

                <select
                    className="input library-select library-select-sm"
                    value={sizeKey}
                    onChange={(e) => setSizeKey(e.target.value)}
                    title="按大小筛选（作用于已加载的结果）"
                >
                    {SIZE_FILTERS.map((f) => (
                        <option key={f.key} value={f.key}>
                            {f.label}
                        </option>
                    ))}
                </select>
            </div>

            <div className="library-list" ref={listRef} onScroll={onListScroll}>
                {shown.length === 0 && !loading && !hasMore && (
                    <div className="empty library-empty">
                        {chatId === 0 && !keyword.trim() ? (
                            <>
                                <div>搜全部已加入的频道</div>
                                <div className="hint">
                                    直接输关键词，就会在全部已加入的频道里实时搜（和官方客户端一样，
                                    不用先同步、不用选频道）。只想看某个频道的媒体，就在右上角选它。
                                </div>
                            </>
                        ) : (
                            <>
                                <div>没有符合条件的内容</div>
                                <div className="hint">
                                    关键词、类型或大小放宽一点；选了单个频道且没有关键词时，显示的是该频道最新媒体。
                                </div>
                            </>
                        )}
                    </div>
                )}

                {groups.map((group) => {
                    if (!group.album || group.members.length === 1) {
                        const entry = group.members[0];
                        const key = `${entry.chatId}:${entry.messageId}`;
                        return (
                            <LibRow
                                key={group.key}
                                entry={entry}
                                isSel={Boolean(selected[key])}
                                inAlbum={false}
                                onToggle={toggle}
                                onView={openView}
                            />
                        );
                    }
                    const allOn = group.members.every(
                        (m) => selected[`${m.chatId}:${m.messageId}`]
                    );
                    const doneCount = group.members.filter((m) => m.downloaded).length;
                    const bytes = group.members.reduce((s, m) => s + (m.size || 0), 0);
                    const open = Boolean(expanded[group.key]);
                    const first = group.members[0];
                    return (
                        <div key={group.key} className="library-group">
                            <div
                                className={
                                    "library-row library-row-album" +
                                    (allOn ? " is-selected" : "")
                                }
                                onClick={() => toggleMany(group.members, !allOn)}
                                title={`相册整组 ${group.members.length} 项，点这行一次全选`}
                            >
                                <label
                                    className="library-check"
                                    onClick={(e) => e.stopPropagation()}
                                >
                                    <input
                                        type="checkbox"
                                        checked={allOn}
                                        onChange={() => toggleMany(group.members, !allOn)}
                                    />
                                </label>
                                <div
                                    className="library-thumb-hit"
                                    onClick={(e) => {
                                        e.stopPropagation();
                                        openView(first);
                                    }}
                                    title="点这里看这一组的第一项"
                                >
                                    <LibThumb entry={first} />
                                </div>
                                <div className="library-main">
                                    <div className="library-name">
                                        相册 {group.members.length} 项
                                        <span className="muted library-album-lead">
                                            {" · "}
                                            {first.name}
                                        </span>
                                    </div>
                                    <div className="library-meta muted">
                                        <span className="library-chat-name">
                                            {first.chatTitle || `会话 ${first.chatId}`}
                                        </span>
                                        <span>{formatSize(bytes)}</span>
                                        <span>{formatTime(first.date)}</span>
                                        <span className="badge">相册</span>
                                        {doneCount > 0 && (
                                            <span className="badge badge-done">
                                                已下载 {doneCount}/{group.members.length}
                                            </span>
                                        )}
                                    </div>
                                </div>
                                <button
                                    className="btn btn-ghost btn-xs library-album-toggle"
                                    onClick={(e) => {
                                        e.stopPropagation();
                                        setExpanded((prev) => ({
                                            ...prev,
                                            [group.key]: !prev[group.key],
                                        }));
                                    }}
                                    title={open ? "收起这一组" : "展开这一组的每一项"}
                                >
                                    {open ? "收起" : `展开 ${group.members.length}`}
                                </button>
                            </div>
                            {open &&
                                group.members.map((m) => (
                                    <LibRow
                                        key={`${m.chatId}:${m.messageId}`}
                                        entry={m}
                                        isSel={Boolean(
                                            selected[`${m.chatId}:${m.messageId}`]
                                        )}
                                        inAlbum
                                        onToggle={toggle}
                                        onView={openView}
                                    />
                                ))}
                        </div>
                    );
                })}

                {(shown.length > 0 || hasMore || loading) && (
                    <div className="library-more" ref={markerRef}>
                        {loading ? (
                            <span className="muted">加载中…</span>
                        ) : hasMore ? (
                            <span className="muted">
                                继续向下滚动自动加载（已显示 {shown.length} / {total > 0 ? total : "更多"}）
                            </span>
                        ) : (
                            <span className="muted">
                                已经到底（共 {total > 0 ? total : shown.length} 条）
                            </span>
                        )}
                    </div>
                )}
            </div>

            <div className="library-footer">
                <div className="library-footer-left">
                    <label className="library-check" title="选中当前列表全部条目">
                        <input
                            type="checkbox"
                            checked={allVisibleSelected}
                            disabled={shown.length === 0}
                            onChange={toggleAllVisible}
                        />
                        <span>全选已加载</span>
                    </label>
                    <span className="muted">
                        已选 {selectedList.length} 个
                        {selectedList.length > 0
                            ? ` · ${formatSize(selectedBytes)}`
                            : ""}
                        {" · "}共 {total} 条
                    </span>
                </div>
                <div className="header-actions">
                    <button
                        className="btn btn-ghost btn-sm"
                        disabled={selectedList.length === 0}
                        onClick={() => setSelected({})}
                    >
                        清空选择
                    </button>
                    <button
                        className="btn btn-primary btn-sm"
                        disabled={selectedList.length === 0}
                        onClick={() => void startDownload()}
                        title={defaultDir ? `下载到 ${defaultDir}` : "先设置下载目录"}
                    >
                        下载勾选（{selectedList.length}）
                    </button>
                </div>
            </div>

            {viewerIndex >= 0 && viewerItems.length > 0 && (
                <MediaViewer
                    items={viewerItems}
                    index={Math.min(viewerIndex, viewerItems.length - 1)}
                    onIndex={setViewerIndex}
                    onClose={() => setViewerIndex(-1)}
                    onDownload={(item) => void downloadFromViewer(item)}
                />
            )}
        </div>
    );
}
