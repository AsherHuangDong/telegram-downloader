// 资源发现页（Phase D3）：浏览本地 search_index.db 里「发现到的剧集 / 图片 / 线索」。
//
// 三条硬约束（改之前先读）：
//  1. 全部查询走后端 SQL（ListSeries / GetSeries / ListPhotos / ListHints），
//     渲染里不做全量 filter / sort —— 806 部剧在前端排一遍就是白烧 CPU。
//  2. 已下载 ≠ 已在片库：localState 四态和 inLibrary 是两个字段，分开显示。
//  3. 推测集号（guessed=true）只用于展示与排序，不参与「共 N 集」，也不进缺集判断。
//     下载入队按「文件」走，不按集号去重。
//
// 页面结构：状态条 / 二级 tab（剧集·图片·线索）/ 列表区；点剧名在同页切到详情。
import {useCallback, useEffect, useMemo, useRef, useState} from "react";
import type {ReactNode} from "react";
import {chats, dialogs, player, resources} from "../api";
import type {
    Chat,
    HintItem,
    IndexStatus,
    ItemSpec,
    PhotoItem,
    SeriesDetail,
    SeriesEpisode,
    SeriesItem,
} from "../api";
import {MediaViewer} from "../components/MediaViewer";
import type {ViewerItem} from "../components/MediaViewer";
import {ErrorAlert} from "../components/ErrorAlert";
import {
    errorMessage,
    errorParts,
    formatDateTime,
    formatSize,
    isNearBottom,
} from "../utils";

/** 一页条数（后端上限 100，这里 50：一屏铺满又不至于一次渲染太多）。 */
const PAGE = 50;
/** 空库时给用户抄的那条采集命令。 */
const COLLECT_CMD = "tgsearch -mode resources -action crawl -all";

/**
 * 线索正文里可点的 Telegram 链接：t.me/<name>/<id>、t.me/c/<id>/<id>、telegram.me/…、tg://…。
 *
 * 只认 Telegram 自家的链接——正文里其他网址照原样当文字，不劫持。
 * 用 source + 每次新建 RegExp 的写法，避免全局正则的 lastIndex 在多次渲染间串味。
 */
const HINT_LINK_RE = /(?:https?:\/\/)?(?:t\.me|telegram\.me)\/[^\s<>"'）)]+|tg:\/\/[^\s<>"']+/i;

/**
 * hintLinkNodes 把线索正文渲染成「文字 + 内嵌可点链接」——链接就是文案的一部分。
 *
 * 用户诉求（2027-01-02）：不要把链接单独列成一行行带「复制」的清单，要像 Telegram
 * 消息那样让链接高亮在句子里。所以这里按原文位置切分正文，命中链接的位置换成
 * 可点按钮，其余部分保持原样（含换行）。
 *
 * dbLinks 是库里存的那批链接（正文可能只显示了前 6 行、或链接在 caption 实体里）：
 * 正文里一个都没命中时才把它们补在末尾，仍然以「文案」形态出现，不退回清单。
 */
function hintLinkNodes(
    text: string,
    onOpen: (url: string) => void,
    dbLinks: string[]
): ReactNode[] {
    const re = new RegExp(HINT_LINK_RE.source, "gi");
    const out: ReactNode[] = [];
    let last = 0;
    let hit = 0;
    let m: RegExpExecArray | null;
    while ((m = re.exec(text)) !== null) {
        const raw = m[0];
        if (m.index > last) {
            out.push(text.slice(last, m.index));
        }
        // 正文里常写成 t.me/xxx/12（不带协议），点开前补成完整 https 地址。
        const url = /^(?:https?:|tg:)/i.test(raw) ? raw : `https://${raw}`;
        out.push(
            <button
                type="button"
                className="res-hint-inline"
                key={`hl${hit}`}
                title={`在客户端里打开 ${url}`}
                onClick={(ev) => {
                    ev.stopPropagation();
                    onOpen(url);
                }}
            >
                {raw}
            </button>
        );
        hit += 1;
        last = m.index + raw.length;
    }
    if (last < text.length) {
        out.push(text.slice(last));
    }
    if (hit === 0 && dbLinks.length > 0) {
        if (out.length > 0) {
            out.push("\n");
        }
        dbLinks.forEach((link, idx) => {
            if (idx > 0) {
                out.push(" ");
            }
            const url = /^(?:https?:|tg:)/i.test(link) ? link : `https://${link}`;
            out.push(
                <button
                    type="button"
                    className="res-hint-inline"
                    key={`dl${idx}`}
                    title={`在客户端里打开 ${url}`}
                    onClick={(ev) => {
                        ev.stopPropagation();
                        onOpen(url);
                    }}
                >
                    {link}
                </button>
            );
        });
    }
    return out;
}

type TabKey = "series" | "photos" | "hints";

const TABS: {key: TabKey; label: string}[] = [
    {key: "series", label: "剧集"},
    {key: "photos", label: "图片"},
    {key: "hints", label: "线索"},
];

const SORTS: {key: string; label: string}[] = [
    {key: "recent", label: "最近活跃"},
    {key: "count", label: "文件数"},
    {key: "episode", label: "集数"},
];

/** 四态文案与样式。顺序固定，同屏可见，不做「只显示当前态」。 */
const LOCAL_STATES: {key: string; label: string; cls: string}[] = [
    {key: "none", label: "未下载", cls: "res-state-none"},
    {key: "enqueued", label: "排队中", cls: "res-state-queued"},
    {key: "downloading", label: "下载中", cls: "res-state-active"},
    {key: "downloaded", label: "已下载", cls: "res-state-done"},
];

function localStateOf(v: string): {label: string; cls: string} {
    const hit = LOCAL_STATES.find((s) => s.key === v);
    return hit ? {label: hit.label, cls: hit.cls} : {label: v || "未知", cls: "res-state-none"};
}

/** 一页数据的形状（三个 tab 共用）。 */
interface ListPage<T> {
    items: T[];
    nextCursor: string;
    totalHint: number;
}

/**
 * usePagedList 是三个 tab 共用的列表装载器。
 *
 * 关键点（与片库页同一套刹车，见 docs/SKILL.md）：
 *  - 游标 / hasMore 放 ref，滚动与哨兵回调里读到的永远是最新值；
 *  - inflight / loadingRef 挡并发；
 *  - 连续 3 页 0 新增就停掉自动续页（后端可能反复返回同一批，别空转）；
 *  - resetKey 变化（搜索词 / 排序 / tab 切换）就回第一页。
 */
function usePagedList<T>(
    resetKey: string,
    limit: number,
    load: (cursor: string, limit: number) => Promise<ListPage<T>>,
    keyOf: (item: T) => string
) {
    const [items, setItems] = useState<T[]>([]);
    const [loading, setLoading] = useState(false);
    const [hasMore, setHasMore] = useState(false);
    const [total, setTotal] = useState(0);
    const [err, setErr] = useState("");

    const cursorRef = useRef("");
    const hasMoreRef = useRef(false);
    const loadingRef = useRef(false);
    const inflight = useRef(false);
    const zeroGain = useRef(0);
    const seen = useRef<Set<string>>(new Set());
    const seq = useRef(0);
    const markerRef = useRef<HTMLDivElement | null>(null);
    // load / keyOf 每帧都可能是新函数，用 ref 拿最新的一份，避免把它们塞进 effect 依赖。
    const loadRef = useRef(load);
    loadRef.current = load;
    const keyRef = useRef(keyOf);
    keyRef.current = keyOf;

    const run = useCallback(
        async (append: boolean) => {
            const my = ++seq.current;
            if (!append) {
                cursorRef.current = "";
                hasMoreRef.current = false;
                zeroGain.current = 0;
                seen.current = new Set();
            }
            loadingRef.current = true;
            setLoading(true);
            setErr("");
            try {
                const page = await loadRef.current(cursorRef.current, limit);
                if (my !== seq.current) {
                    return;
                }
                const fresh = page.items ?? [];
                let added = 0;
                for (const it of fresh) {
                    const k = keyRef.current(it);
                    if (!seen.current.has(k)) {
                        seen.current.add(k);
                        added++;
                    }
                }
                setItems((prev) => {
                    if (!append) {
                        return fresh;
                    }
                    const have = new Set(prev.map((x) => keyRef.current(x)));
                    return [...prev, ...fresh.filter((x) => !have.has(keyRef.current(x)))];
                });
                zeroGain.current = append && added === 0 ? zeroGain.current + 1 : 0;
                cursorRef.current = page.nextCursor ?? "";
                hasMoreRef.current = Boolean(page.nextCursor);
                setHasMore(Boolean(page.nextCursor));
                setTotal(page.totalHint ?? fresh.length);
            } catch (e) {
                if (my === seq.current) {
                    setErr(errorMessage(e));
                    hasMoreRef.current = false;
                    setHasMore(false);
                }
            } finally {
                if (my === seq.current) {
                    loadingRef.current = false;
                    setLoading(false);
                }
            }
        },
        [limit]
    );

    // resetKey 一变就回第一页（搜索词 / 排序 / tab）。
    useEffect(() => {
        void run(false);
    }, [run, resetKey]);

    const loadMore = useCallback(async () => {
        if (inflight.current || loadingRef.current || !hasMoreRef.current) {
            return;
        }
        inflight.current = true;
        try {
            await run(true);
        } finally {
            inflight.current = false;
        }
    }, [run]);

    // 哨兵在可视区附近就续页：不依赖 scroll 事件（列表没撑高时浏览器不再发 scroll）。
    useEffect(() => {
        if (loading || !hasMore || zeroGain.current >= 3) {
            return;
        }
        const marker = markerRef.current;
        if (!marker) {
            return;
        }
        const rect = marker.getBoundingClientRect();
        if (rect.top <= window.innerHeight + 320) {
            void loadMore();
        }
    }, [items.length, loading, hasMore, loadMore]);

    const onScroll = useCallback(
        (e: React.UIEvent<HTMLDivElement>) => {
            if (isNearBottom(e.currentTarget, 320)) {
                // 用户亲手滚到底 = 明确还想看：把「连续空页」计数清零，链条重新启动。
                zeroGain.current = 0;
                void loadMore();
            }
        },
        [loadMore]
    );

    const reload = useCallback(() => void run(false), [run]);

    return {items, loading, hasMore, total, err, markerRef, onScroll, reload};
}

/** PhotoThumb 是图片网格里的一格：滚到附近才取缩略图，不拉原图。 */
const photoThumbCache = new Map<string, string>();

// 缩略图并发闸门：一屏几十格同时向 Telegram 要图，会打出一串
// 「取缩略图超时」，界面就变成一排「点开加载」。这里限成 3 路，
// 让每一格都有机会成功，慢了也不会一起失败。
const THUMB_CONCURRENCY = 3;
let thumbRunning = 0;
const thumbWaiters: Array<() => void> = [];

async function withThumbSlot<T>(fn: () => Promise<T>): Promise<T> {
    if (thumbRunning >= THUMB_CONCURRENCY) {
        await new Promise<void>((resolve) => thumbWaiters.push(resolve));
    }
    thumbRunning++;
    try {
        return await fn();
    } finally {
        thumbRunning--;
        const next = thumbWaiters.shift();
        if (next) {
            next();
        }
    }
}

function PhotoThumb({item}: {item: PhotoItem}) {
    const holder = useRef<HTMLDivElement | null>(null);
    const [visible, setVisible] = useState(false);
    const [src, setSrc] = useState(photoThumbCache.get(item.resourceId) ?? "");
    const [failed, setFailed] = useState(false);

    useEffect(() => {
        const el = holder.current;
        if (!el || visible) {
            return;
        }
        // 首屏那几格不用等 IntersectionObserver 回调（有些环境下首帧不一定触发），
        // 先在挂载时量一次矩形，已经在视口附近就直接取图。
        const rect = el.getBoundingClientRect();
        if (rect.top <= window.innerHeight + 240 && rect.bottom >= -240) {
            setVisible(true);
            return;
        }
        const io = new IntersectionObserver(
            (entries) => {
                if (entries.some((e) => e.isIntersecting)) {
                    setVisible(true);
                    io.disconnect();
                }
            },
            {rootMargin: "240px"}
        );
        io.observe(el);
        return () => io.disconnect();
    }, [visible]);

    useEffect(() => {
        if (!visible || src || failed || item.chatId === 0 || item.messageId === 0) {
            return;
        }
        let alive = true;
        void (async () => {
            try {
                const url = await withThumbSlot(() => player.thumb(item.chatId, item.messageId, 320));
                if (!alive) {
                    return;
                }
                photoThumbCache.set(item.resourceId, url);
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
    }, [visible, src, failed, item.resourceId, item.chatId, item.messageId]);

    const noSource = item.chatId === 0 || item.messageId === 0;

    return (
        <div
            className={failed || noSource ? "res-photo-thumb is-failed" : "res-photo-thumb"}
            ref={holder}
            title={
                noSource
                    ? "这条资源没有登记来源消息，取不到缩略图"
                    : failed
                      ? "缩略图需要先取得频道访问权限：点开这一格会自动准备，随后就能看原图"
                      : undefined
            }
        >
            {src ? (
                <img
                    src={src}
                    alt=""
                    loading="lazy"
                    draggable={false}
                    onError={() => {
                        // 后端给的是媒体服务地址；取不到（多半是频道还没预热）就当失败处理，
                        // 否则浏览器会留一个破图图标，比占位提示更难看也更没信息。
                        photoThumbCache.delete(item.resourceId);
                        setSrc("");
                        setFailed(true);
                    }}
                />
            ) : (
                <span className="res-photo-placeholder">
                    <span className="res-photo-icon">{failed ? "🔒" : noSource ? "∅" : "🖼"}</span>
                    <span className="res-photo-tip">
                        {failed ? "点开加载" : noSource ? "无来源" : ""}
                    </span>
                </span>
            )}
        </div>
    );
}

/** 详情里「共 N 集」只数真实集号；推测集单独报数，不进这个数。 */
function establishedCount(episodes: SeriesEpisode[]): number {
    const seen = new Set<number>();
    for (const ep of episodes) {
        if (!ep.guessed && ep.episode > 0) {
            seen.add(ep.episode);
        }
    }
    return seen.size;
}

/**
 * 来源频道的行内文案（P1）：最多显示 3 个名字，其余用「+N」。
 *
 * 后端已经按「资源条数」排好序并给了预览列表，前端不再重排、不再全量统计——
 * 列表可能是 806 部剧，任何一次前端聚合都是白烧 CPU（本页第 1 条硬约束）。
 */
function sourceChannelsText(it: SeriesItem): string {
    const list = it.sourceChannels ?? [];
    if (list.length === 0) {
        return it.sourceCount > 0 ? `${it.sourceCount} 个来源` : "来源未知";
    }
    const names = list.map((s) => s.label).join("、");
    const rest = it.sourceCount > list.length ? ` +${it.sourceCount - list.length}` : "";
    return `来自 ${names}${rest}`;
}

/** hover 给全量来源清单（行内放不下时才靠它，不再点进去才知道）。 */
function sourceChannelsTitle(it: SeriesItem): string {
    const list = it.sourceChannels ?? [];
    if (list.length === 0) {
        return "库里没有这条剧的来源记录（可能是历史采集留下的行）";
    }
    const lines = list.map((s) => (s.chatId !== 0 ? `${s.label}（${s.chatId}）` : s.label));
    const rest = it.sourceCount > list.length ? `\n…另有 ${it.sourceCount - list.length} 个来源` : "";
    return `来源频道 ${it.sourceCount} 个：\n${lines.join("\n")}${rest}`;
}

/** 缺集明细（详情头）：最多列 24 个集号，多的用「…」收尾，避免一行铺不完。 */
const MISSING_CHIP_LIMIT = 24;

export function ResourcesPage({
    defaultDir,
    onStartDownload,
    onOpenChat,
}: {
    /** 默认下载目录（来自设置）。 */
    defaultDir: string;
    /** 入队下载：与会话页 / 片库页共用同一条入口。 */
    onStartDownload: (dir: string, items: ItemSpec[]) => Promise<void>;
    /**
     * 在**本客户端内**切到某个会话并定位到一条消息（线索卡里点链接走这里）。
     *
     * 不是唤起官方客户端：用户明确要求「点链接进的是当前客户端的频道」。
     */
    onOpenChat?: (chat: Chat, messageId: number) => void;
}) {
    const [status, setStatus] = useState<IndexStatus | null>(null);
    const [statusErr, setStatusErr] = useState("");
    const [statusBusy, setStatusBusy] = useState(false);
    const [migrating, setMigrating] = useState(false);
    const [notice, setNotice] = useState("");
    // 在线搜索（真发 Telegram 请求）的状态与续翻游标。
    const [onlineBusy, setOnlineBusy] = useState(false);
    const [onlineQuery, setOnlineQuery] = useState("");
    const [onlineCursor, setOnlineCursor] = useState("");
    // 搜索范围：
    //  - channels 只搜频道（messages.searchGlobal + broadcasts_only），一次请求一页；
    //  - all 搜频道 + 超级群/群组（searchGlobal 不带 broadcasts_only），同样一次请求一页。
    //    两条腿都是网页版「频道 / 全部」两个 tab 背后的接口，翻页用同一套官方游标。
    const [onlineScope, setOnlineScope] = useState<"channels" | "all">("channels");
    // 产出当前游标时用的范围：游标与范围严格绑定，切了范围老游标就不能再用
    // （broadcasts_only 变了，同一游标在另一条搜索里会跳到别的位置甚至空页）。
    const [onlineScopeAt, setOnlineScopeAt] = useState<"channels" | "all">("channels");
    // 库数据变了（在线搜索写完）就 +1，让三个列表换 resetKey 重新拉第一页。
    const [dataVersion, setDataVersion] = useState(0);

    const [tab, setTab] = useState<TabKey>("series");
    const [keyword, setKeyword] = useState("");
    const [debounced, setDebounced] = useState("");
    const [sort, setSort] = useState("recent");

    const [detail, setDetail] = useState<{id: number; data: SeriesDetail} | null>(null);
    const [detailBusy, setDetailBusy] = useState(false);
    const [detailErr, setDetailErr] = useState("");
    const [actionErr, setActionErr] = useState("");
    const [viewerIndex, setViewerIndex] = useState(-1);
    // 展开的线索卡片（key = sourceId:messageId）。
    const [openHints, setOpenHints] = useState<Record<string, boolean>>({});
    // 已完成频道预热：同一个频道本次会话内不再重复找后端（点第二集不该再等一次）。
    const warmedChats = useRef<Set<number>>(new Set());
    // 预热中的提示文案（几百毫秒到几百毫秒级，只在慢网/多频道时可见）。
    const [warming, setWarming] = useState("");

    const listRef = useRef<HTMLDivElement | null>(null);
    // 进详情前把列表滚动位置存下来，返回时放回去（不然一回来就跳到顶部）。
    const restoreScroll = useRef<number | null>(null);

    // 关键词防抖 300ms：输入即搜，停下才发请求。
    useEffect(() => {
        const timer = window.setTimeout(() => setDebounced(keyword.trim()), 300);
        return () => window.clearTimeout(timer);
    }, [keyword]);

    // 切 tab 换关键词没意义，清掉并回第一页（resetKey 里已含 tab）。
    const switchTab = (next: TabKey) => {
        if (next === tab) {
            return;
        }
        // 关键词是「某一 tab 内的过滤条件」，跨 tab 沿用会变成「拿剧名去过滤图片名」，
        // 输入框 placeholder 也跟着换了，语义对不上。清掉，debounced 一起清才能立刻回第一页。
        setKeyword("");
        setDebounced("");
        setTab(next);
        setDetail(null);
        setViewerIndex(-1);
    };

    const loadStatus = useCallback(async () => {
        setStatusBusy(true);
        setStatusErr("");
        try {
            const st = await resources.status();
            setStatus(st);
            if (st.errorCode) {
                setStatusErr(`索引不可用（${st.errorCode}）`);
            }
        } catch (err) {
            // 错误也带回一份状态快照（含库路径 / 版本）：不然「库版本旧」这一屏只剩一句文案，
            // 用户不知道是哪份库、也不知道要不要点升级。
            const snapshot = (err as {status?: IndexStatus} | null)?.status;
            setStatus(snapshot ?? null);
            setStatusErr(errorMessage(err));
        } finally {
            setStatusBusy(false);
        }
    }, []);

    // 进页面只拉一次状态；滚动、翻页都不再调它。
    useEffect(() => {
        void loadStatus();
    }, [loadStatus]);

    /**
     * runOnlineSearch 是真搜索：把关键词发到 Telegram（频道搜索 + 已加入频道两条腿，
     * 频道搜索按官方游标翻页），结果写进同一份索引库，然后刷新状态条与列表。
     *
     * cursor 为空 = 从最新开始；非空 = 接着上一次往下翻（同一个关键词）。
     */
    const runOnlineSearch = useCallback(
        async (cursor: string) => {
            const q = keyword.trim();
            if (q === "" || onlineBusy) {
                return;
            }
            setOnlineBusy(true);
            setNotice("");
            try {
                const rep = await resources.search({
                    query: q,
                    scope: onlineScope,
                    pages: 2,
                    cursor,
                });
                // 提示条要说清「这次到底有没有新东西」：以前只报「新增资源 N」，
                // 翻第二页命中的消息库里都有时就是 0，看上去像翻页没生效。
                const bits = [
                    `搜索「${rep.query}」：${rep.channels} 个频道 / ${rep.scanned} 条消息`,
                ];
                if (rep.inserted > 0) {
                    bits.push(`新增资源 ${rep.inserted} 条`);
                } else if (rep.resources > 0) {
                    bits.push(`这 ${rep.resources} 条消息库里都有（没有新资源）`);
                } else {
                    bits.push("没有可入库的资源");
                }
                if (rep.hints > 0) {
                    bits.push(`线索 ${rep.hints}`);
                }
                // 清单展开是这版的关键动作：搜索时就把「文本清单」里的 t.me 链接取回落库，
                // 不再要用户先去线索 tab 手动取回。这里把展开结果如实报出来（含没展开的）。
                if (rep.expandedLinks > 0) {
                    bits.push(
                        `顺手展开清单 ${rep.expandedLinks} 条链接（新增 ${rep.expandedInserted} 条）`
                    );
                }
                if (rep.expandSkipped > 0) {
                    bits.push(
                        `还有 ${rep.expandSkipped} 条清单链接这轮没展开（可在线索卡的「取回链接」补齐）`
                    );
                }
                if (rep.expandError) {
                    bits.push(`清单展开失败：${rep.expandError}`);
                }
                const expandFailed = rep.expandFailed ?? [];
                if (expandFailed.length > 0) {
                    bits.push(
                        `${expandFailed.length} 条清单链接取不回来（例：${expandFailed[0].reason}）`
                    );
                }
                if (rep.throttled) {
                    bits.push("这次一条都没拿到（可能被限流或关键词太窄），稍后再试");
                } else if (rep.hasMore) {
                    bits.push(
                        cursor === ""
                            ? "还有下一页，点「继续翻页」接着搜"
                            : "还有更早的一页，点「继续翻页」接着搜"
                    );
                } else if (cursor !== "") {
                    bits.push("已到最后一页（再往后没有命中）");
                }
                setNotice(bits.join(" · "));
                setOnlineQuery(q);
                setOnlineScopeAt(onlineScope);
                // 只有「还有下一页」才留着游标：到底了就把按钮还原成「在线搜索」，
                // 否则会一直显示「继续翻页」并让用户以为还能翻（点了也是空页）。
                setOnlineCursor(rep.hasMore ? (rep.nextCursor ?? "") : "");
                setDataVersion((v) => v + 1);
                void loadStatus();
            } catch (err) {
                setNotice(errorMessage(err));
            } finally {
                setOnlineBusy(false);
            }
        },
        [keyword, onlineBusy, onlineScope, loadStatus]
    );

    const statusCode = statusErr ? errorParts(statusErr).code : "";

    // ---- 三个列表 ----
    const seriesLoad = useCallback(
        async (cursor: string, limit: number): Promise<ListPage<SeriesItem>> => {
            const page = await resources.series({
                kind: "video",
                q: debounced,
                sort,
                cursor,
                limit,
            });
            return {
                items: page.items ?? [],
                nextCursor: page.nextCursor ?? "",
                totalHint: page.totalHint ?? 0,
            };
        },
        [debounced, sort]
    );

    const photosLoad = useCallback(
        async (cursor: string, limit: number): Promise<ListPage<PhotoItem>> => {
            const page = await resources.photos({q: debounced, cursor, limit});
            return {
                items: page.items ?? [],
                nextCursor: page.nextCursor ?? "",
                totalHint: page.totalHint ?? 0,
            };
        },
        [debounced]
    );

    const hintsLoad = useCallback(
        async (cursor: string, limit: number): Promise<ListPage<HintItem>> => {
            const page = await resources.hints({q: debounced, cursor, limit});
            return {
                items: page.items ?? [],
                nextCursor: page.nextCursor ?? "",
                totalHint: page.totalHint ?? 0,
            };
        },
        [debounced]
    );

    // tab 不在当前页时用空 resetKey，避免三个 tab 一进页面就各自打一遍库。
    // dataVersion 进 key：在线搜索写完库之后 +1，列表自动回第一页显示新结果。
    const seriesKey = tab === "series" ? `${debounced}|${sort}|v${dataVersion}` : "";
    const series = usePagedList<SeriesItem>(
        seriesKey,
        PAGE,
        seriesLoad,
        (it) => String(it.id)
    );
    const photos = usePagedList<PhotoItem>(
        tab === "photos" ? `${debounced}|v${dataVersion}` : "",
        PAGE,
        photosLoad,
        (it) => it.resourceId
    );
    const hints = usePagedList<HintItem>(
        tab === "hints" ? `${debounced}|v${dataVersion}` : "",
        PAGE,
        hintsLoad,
        (it) => `${it.sourceId}:${it.messageId}`
    );

    // ---- 详情 ----
    const openDetail = useCallback(async (item: SeriesItem) => {
        restoreScroll.current = listRef.current?.scrollTop ?? 0;
        // 列表和详情共用同一个滚动容器：不在这里归零，就会带着列表滚到哪儿就从第几集开始看，
        // 用户点进去看到的不是第 1 集（实测 55 集的剧会从第 13 集起屏）。
        if (listRef.current) {
            listRef.current.scrollTop = 0;
        }
        setDetailErr("");
        setActionErr("");
        setDetailBusy(true);
        setDetail({
            id: item.id,
            data: {series: item, episodes: [], status: "loading", missing: [], missingSummary: ""},
        });
        try {
            const data = await resources.seriesDetail(item.id);
            setDetail({id: item.id, data});
        } catch (err) {
            setDetailErr(errorMessage(err));
        } finally {
            setDetailBusy(false);
        }
    }, []);

    const closeDetail = () => {
        setDetail(null);
        setDetailErr("");
        setActionErr("");
        setViewerIndex(-1);
    };

    // 返回列表后把滚动位置放回去（详情是同一个容器内换视图）。
    useEffect(() => {
        if (detail !== null) {
            return;
        }
        const top = restoreScroll.current;
        if (top === null) {
            return;
        }
        restoreScroll.current = null;
        const el = listRef.current;
        if (el) {
            el.scrollTop = top;
        }
    }, [detail]);

    const episodes = detail?.data.episodes ?? [];
    // 缺集明细：JSON 里 missing 可能是 null（后端 nil 切片），统一收成 []，
    // 这样 JSX 里只用判 length，不再到处写 ?.  。
    const missingEpisodes = detail?.data.missing ?? [];
    const established = useMemo(() => establishedCount(episodes), [episodes]);
    const guessedCount = useMemo(
        () => episodes.filter((e) => e.guessed).length,
        [episodes]
    );
    const notDownloaded = useMemo(
        () => episodes.filter((e) => e.localState === "none"),
        [episodes]
    );

    /** viewerItems：当前详情里能播的集（图片不进详情，见后端 WHERE r.kind <> 'photo'）。 */
    const episodeViewerItems = useMemo<ViewerItem[]>(
        () =>
            episodes.map((ep) => ({
                chatId: ep.chatId,
                messageId: ep.messageId,
                name: ep.name,
                size: ep.size,
                kind: "video",
            })),
        [episodes]
    );

    const specOf = useCallback(
        (chatId: number, messageId: number, docId: number, name: string, chatName: string): ItemSpec => ({
            chatId,
            chatName,
            messageId,
            docId,
            originalName: name,
            customName: "",
            caption: "",
        }),
        []
    );

    /**
     * ensurePeers 保证这几个频道在本次会话里「访问权限已就绪」。
     *
     * 采集来的频道从来没在会话列表里打开过，客户端 peer 缓存里没有 access_hash，
     * 直接播就是「无法定位会话」，直接下就是任务一建就失败（会话 ID 不能为空）。
     * 所以在动作之前显式预热一次：同一个频道只请求一遍（warmedChats），
     * 拿不到凭证就把原因说清并中止动作——而不是让用户看着任务建了又秒失败。
     */
    const ensurePeers = useCallback(
        async (chatIds: number[], what: string): Promise<boolean> => {
            const todo = Array.from(
                new Set(chatIds.filter((id) => id !== 0 && !warmedChats.current.has(id)))
            );
            if (todo.length === 0) {
                return true;
            }
            setWarming(`正在准备「${what}」的频道访问…`);
            try {
                const got = await resources.preparePeers(todo);
                (got.readyIds ?? []).forEach((id) => warmedChats.current.add(id));
                if (got.ready >= todo.length) {
                    return true;
                }
                const why = got.notes?.length
                    ? got.notes.join("；")
                    : "索引库里没有这些频道的访问凭证";
                setActionErr(
                    `「${what}」打不开：${why}。先在 Telegram 里加入该频道（或在会话里打开一次），再回来重试。`
                );
                return false;
            } catch (err) {
                setActionErr(errorMessage(err));
                return false;
            } finally {
                setWarming("");
            }
        },
        []
    );

    /** openInViewer 先确保频道可访问，再打开浮层（否则浮层里只会是错误页）。 */
    const openInViewer = useCallback(
        async (index: number, chatId: number, name: string) => {
            setActionErr("");
            if (!(await ensurePeers([chatId], name || "媒体"))) {
                return;
            }
            setViewerIndex(index);
        },
        [ensurePeers]
    );

    // 线索链接的「已复制」反馈（key = 链接本身）。
    const [copiedLink, setCopiedLink] = useState("");

    /** copyLink 复制文本并给 1.5 秒反馈（线索卡的正文和链接共用一套反馈）。 */
    const copyLink = async (text: string, feedbackKey = text) => {
        try {
            await navigator.clipboard.writeText(text);
            setCopiedLink(feedbackKey);
            window.setTimeout(
                () => setCopiedLink((cur) => (cur === feedbackKey ? "" : cur)),
                1500
            );
        } catch {
            setNotice("复制失败：系统剪贴板不可用");
        }
    };

    /**
     * openLink 打开线索正文里的一条消息链接。
     *
     * 真机反馈（2027-01-02）：点链接不能把用户甩到官方 Telegram 客户端，要留在
     * **当前客户端**里——所以先让后端把链接解析成「会话 + 消息 ID」，再交给上层
     * 切会话并定位到那条消息（与消息正文里点链接是同一套动作）。解析不出来才退回
     * 系统协议唤起，并且把失败原因显示出来，不假装跳转成功。
     */
    const openLink = async (link: string) => {
        try {
            const target = await chats.openLink(link);
            if (onOpenChat) {
                onOpenChat(target.chat, target.messageId);
                setNotice(
                    target.messageId > 0
                        ? `已跳到「${target.chat.title}」第 ${target.messageId} 条`
                        : `已跳到「${target.chat.title}」`
                );
                return;
            }
            // 上层没给跳转能力（理论不会发生）：退回系统协议，至少别静默没反应。
            await dialogs.openTelegram(link);
        } catch (err) {
            setNotice(`打不开这个链接：${errorMessage(err)}`);
        }
    };

    // 正在「取回链接」的线索（key，空表示没有在跑）。同时只跑一条，避免一串 RPC 打架。
    const [expandingKey, setExpandingKey] = useState("");

    /**
     * expandHint 把这条线索里的链接逐条取回并入库。
     *
     * 为什么要有这个动作（真机反馈，2027-01-02）：线索正文里一串 t.me 链接，
     * 但那些链接背后的文件从来没进过库，于是「线索一大堆、剧集只有一个」。
     * 取回后走的是与在线搜索同源的落库路径，剧集 tab 才会真的变多。
     * 取不回来的链接逐条列原因，不假装成功。
     */
    const expandHint = async (it: HintItem) => {
        const key = `${it.sourceId}:${it.messageId}`;
        if (expandingKey !== "") {
            return;
        }
        setExpandingKey(key);
        setNotice("");
        try {
            const rep = await resources.expandHint(it.sourceId, it.messageId);
            const bits = [
                `取回 ${rep.links} 条链接：拿到 ${rep.fetched} 条消息`,
                `涉及 ${rep.channels} 个频道`,
                `新增资源 ${rep.inserted} 条（本批共 ${rep.resources} 条）`,
            ];
            if (rep.hints > 0) {
                bits.push(`新增线索 ${rep.hints} 条`);
            }
            const failed = rep.failed ?? [];
            if (failed.length > 0) {
                bits.push(
                    `${failed.length} 条取不回来（例：${failed[0].link} — ${failed[0].reason}）`
                );
            }
            setNotice(bits.join(" · "));
            setDataVersion((v) => v + 1);
            void loadStatus();
        } catch (err) {
            setNotice(errorMessage(err));
        } finally {
            setExpandingKey("");
        }
    };

    const enqueue = useCallback(
        async (items: ItemSpec[]) => {
            if (items.length === 0) {
                return;
            }
            if (!defaultDir) {
                setActionErr("还没有设置下载目录，先去「设置」里选一个（code: invalid_argument）");
                return;
            }
            setActionErr("");
            // 所有下载入口（下载本集 / 批量 / 浮层里下载）都经过这里，预热只做一遍。
            const what = items.length === 1 ? items[0].originalName : `${items.length} 个文件`;
            if (!(await ensurePeers(items.map((i) => i.chatId), what))) {
                return;
            }
            try {
                await onStartDownload(defaultDir, items);
                setNotice(`已入队 ${items.length} 个文件`);
            } catch (err) {
                setActionErr(errorMessage(err));
            }
        },
        [defaultDir, onStartDownload, ensurePeers]
    );

    const migrate = async () => {
        const ok = window.confirm(
            "升级索引库结构（v3 → v4）？\n\n" +
                "· 会先自动备份当前库（search_index.pre-v4.<时间戳>.db），再在一个写事务里升级；\n" +
                "· 采集进行中会失败并提示稍后重试，不会写坏库；\n" +
                "· 升级后老版本客户端将无法再打开这个库。"
        );
        if (!ok) {
            return;
        }
        setMigrating(true);
        setNotice("");
        try {
            const st = await resources.migrate();
            setStatus(st);
            setStatusErr("");
            const m = st.migration;
            setNotice(
                m
                    ? m.alreadyCurrent
                        ? "索引库已经是当前版本，没有改动"
                        : `升级完成：v${m.fromVersion} → v${m.toVersion}，备份 ${m.backupPath}`
                    : "升级完成"
            );
            series.reload();
            photos.reload();
            hints.reload();
        } catch (err) {
            setStatusErr(errorMessage(err));
        } finally {
            setMigrating(false);
        }
    };

    const copyCmd = async () => {
        try {
            await navigator.clipboard.writeText(COLLECT_CMD);
            setNotice("采集命令已复制");
        } catch {
            setNotice("复制失败，请手动选中命令复制");
        }
    };

    const sources = status?.crawlStates ?? [];
    // 同一个关键词、同一个范围、且上一次还有下一页 → 按钮变成「继续翻页」。
    // 范围必须一起对上：游标是 searchGlobal 的 (rate|peer|id)，broadcasts_only
    // 变了之后同一条游标指向的是另一套结果，硬续翻会直接空页。
    const canContinueOnline =
        onlineCursor !== "" &&
        onlineQuery === keyword.trim() &&
        onlineScopeAt === onlineScope;
    // 多源 phase 不一致时逐条列出非 idle 的源（只显示一个聚合值等于骗人）。
    const activeSources = sources.filter((s) => s.phase !== "idle" && s.phase !== "done");

    const header = (
        <div className="page-header">
            <div className="header-title">
                <h2>资源发现</h2>
                <span className="muted">
                    {detail
                        ? `${detail.data.series.title}${
                              detail.data.series.season > 0
                                  ? ` · 第${detail.data.series.season}季`
                                  : ""
                          }`
                        : "本地索引 · 采集到的剧集、图片与线索"}
                </span>
            </div>
            <div className="header-actions">
                {detail ? (
                    <button className="btn btn-ghost btn-sm" onClick={closeDetail}>
                        ‹ 返回列表
                    </button>
                ) : (
                    <button
                        className="btn btn-ghost btn-sm"
                        disabled={statusBusy || migrating}
                        onClick={() => void loadStatus()}
                        title="重新读取索引状态（列表不会一起重置）"
                    >
                        {statusBusy ? "刷新中…" : "刷新状态"}
                    </button>
                )}
            </div>
        </div>
    );

    // ---- 致命态：索引库不存在 / 版本不对 / 被占用 ----
    if (statusErr && statusCode !== "") {
        return (
            <div className="page res-page">
                {header}
                <ErrorAlert text={statusErr} />
                <div className="res-actions">
                    {statusCode === "INDEX_MISSING" && (
                        <>
                            <div className="res-cmd">
                                <code>{COLLECT_CMD}</code>
                                <button className="btn btn-ghost btn-sm" onClick={() => void copyCmd()}>
                                    复制命令
                                </button>
                            </div>
                            <div className="hint">
                                还没有索引库。先在上面这条命令里采集一次（tgsearch 会把结果写进
                                search_index.db），然后点「刷新状态」。
                            </div>
                        </>
                    )}
                    {statusCode === "INDEX_BUSY" && (
                        <div className="hint">采集进行中或库被占用，稍后重试。</div>
                    )}
                    {statusCode === "INDEX_NEEDS_MIGRATION" && (
                        <>
                            <div className="hint">
                                索引库版本比本程序旧，需要显式升级（GUI 不会自动迁移）。
                            </div>
                            <button
                                className="btn btn-primary btn-sm"
                                disabled={migrating}
                                onClick={() => void migrate()}
                            >
                                {migrating ? "升级中…" : "升级索引"}
                            </button>
                        </>
                    )}
                    {statusCode !== "INDEX_NEEDS_MIGRATION" && (
                        <button
                            className="btn btn-ghost btn-sm"
                            disabled={statusBusy}
                            onClick={() => void loadStatus()}
                        >
                            重试
                        </button>
                    )}
                </div>
                {notice && <div className="alert alert-info">{notice}</div>}
                {status?.path && <div className="hint">索引库路径：{status.path}</div>}
            </div>
        );
    }

    return (
        <div className="page res-page">
            {header}

            {/* ① 状态条：只在进页面 / 手动刷新时更新 */}
            <div className="res-status">
                <span
                    className={
                        status?.collecting ? "res-phase res-phase-live" : "res-phase"
                    }
                    title={status?.crawlPhase ? `crawl_state.phase=${status.crawlPhase}` : ""}
                >
                    {status?.phaseLabel || (statusBusy ? "读取中…" : "状态未知")}
                </span>
                <span className="res-stat">
                    <b>{status?.resources ?? 0}</b> 资源
                </span>
                <span className="res-stat">
                    <b>{status?.series ?? 0}</b> 剧集
                </span>
                <span className="res-stat">
                    {/* 来源数取「启用中的来源总数」，不取 crawlStates.length：
                        关键词搜索出来的频道也是来源，但它没有「扫到哪页」的游标，
                        crawl_state 里没有行，用长度会少算一大截。 */}
                    <b>{status?.sources ?? sources.length}</b> 来源
                </span>
                <span className="res-stat res-stat-dim">
                    上次写入{" "}
                    {status?.lastCommitAt ? formatDateTime(status.lastCommitAt) : "未知"}
                </span>
                {status?.schemaVersion ? (
                    <span className="res-stat res-stat-dim">库 v{status.schemaVersion}</span>
                ) : null}
            </div>

            {activeSources.length > 0 && (
                <div className="res-sources">
                    {activeSources.map((cs) => (
                        <span className="res-source-chip" key={cs.sourceId}>
                            {cs.sourceId} · {cs.phaseLabel}
                            {cs.nextOffset > 0 ? ` · 待续 ${cs.nextOffset}` : ""}
                        </span>
                    ))}
                </div>
            )}

            {warming && <div className="alert alert-info">{warming}</div>}
            {notice && <div className="alert alert-info">{notice}</div>}
            {actionErr && <ErrorAlert text={actionErr} onClose={() => setActionErr("")} />}

            {/* 空库：不给空列表，给命令 */}
            {!detail && status && status.resources === 0 && (
                <div className="empty res-empty">
                    <div>还没有采集数据</div>
                    <div className="hint">
                        先在命令行跑一次采集，把结果写进本地索引：
                    </div>
                    <div className="res-cmd">
                        <code>{COLLECT_CMD}</code>
                        <button className="btn btn-ghost btn-sm" onClick={() => void copyCmd()}>
                            复制命令
                        </button>
                    </div>
                </div>
            )}

            {/* ② 二级 tab */}
            {!detail && status && status.resources > 0 && (
                <div className="res-tabs">
                    {TABS.map((t) => (
                        <button
                            key={t.key}
                            className={tab === t.key ? "res-tab active" : "res-tab"}
                            onClick={() => switchTab(t.key)}
                        >
                            {t.label}
                        </button>
                    ))}
                    <div className="search-wrap res-search">
                        <input
                            className="input"
                            placeholder={
                                tab === "series"
                                    ? "搜剧名…"
                                    : tab === "photos"
                                      ? "搜图片名…"
                                      : "搜线索正文…"
                            }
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
                    {/* 在线搜索：把关键词真发到 Telegram（searchGlobal 按官方游标翻页），
                        结果并入同一份资源。上面的输入框只在已有索引里过滤，
                        新内容得靠这个按钮去拿。 */}
                    <select
                        className="input res-online-scope"
                        value={onlineScope}
                        onChange={(e) =>
                            setOnlineScope(e.target.value === "all" ? "all" : "channels")
                        }
                        disabled={onlineBusy}
                        title={
                            onlineScope === "channels"
                                ? "频道搜索：只搜广播频道，一次请求翻一页，秒级返回"
                                : "含已加入会话：频道 + 群组一起搜，同样一次请求翻一页，秒级返回"
                        }
                    >
                        <option value="channels">频道搜索</option>
                        <option value="all">含已加入会话</option>
                    </select>
                    <button
                        className="btn btn-primary btn-sm res-online"
                        disabled={keyword.trim() === "" || onlineBusy}
                        onClick={() =>
                            void runOnlineSearch(canContinueOnline ? onlineCursor : "")
                        }
                        title={
                            keyword.trim() === ""
                                ? "先输入关键词"
                                : canContinueOnline
                                  ? "接着上一次搜索结果往下翻一页"
                                  : onlineScope === "channels"
                                    ? "真的去 Telegram 搜频道（可翻页），结果并入这份资源"
                                    : "真的去 Telegram 搜频道 + 群组（可翻页），结果并入这份资源"
                        }
                    >
                        {onlineBusy
                            ? "搜索中…"
                            : canContinueOnline
                              ? "继续翻页"
                              : "在线搜索"}
                    </button>
                    {tab === "series" && (
                        <div className="res-sorts">
                            {SORTS.map((s) => (
                                <button
                                    key={s.key}
                                    className={sort === s.key ? "res-sort active" : "res-sort"}
                                    onClick={() => setSort(s.key)}
                                >
                                    {s.label}
                                </button>
                            ))}
                        </div>
                    )}
                </div>
            )}

            {/* ③ 列表 / 详情：空库时列表整块不渲染，否则会出现「还没有采集数据」+
                「没有匹配的剧」两个空态叠在一起（实测就是这么显示的）。 */}
            {detail ? (
                <div className="res-detail">
                    <div className="res-detail-bar">
                        <span className="res-detail-title">
                            {detail.data.series.title}
                            {detail.data.series.season > 0 && (
                                <span className="badge">第{detail.data.series.season}季</span>
                            )}
                        </span>
                        <span className="muted">
                            共 {established} 集 · {detail.data.series.resourceCount} 个文件 ·{" "}
                            {formatSize(detail.data.series.totalSize)}
                            {guessedCount > 0 ? ` · 其中 ${guessedCount} 集为推测号` : ""}
                        </span>
                        {detail.data.missingSummary && (
                            <span
                                className={
                                    missingEpisodes.length > 0
                                        ? "res-gap-badge"
                                        : "res-gap-badge is-ok"
                                }
                                title="缺集只在已知最小～最大真实集号之间判断，最大集号之后不猜「还缺」；推测集不参与判断"
                            >
                                {detail.data.missingSummary}
                            </span>
                        )}
                        <span className="res-spacer" />
                        <button
                            className="btn btn-primary btn-sm"
                            disabled={notDownloaded.length === 0 || detailBusy}
                            onClick={() =>
                                void enqueue(
                                    notDownloaded.map((ep) =>
                                        specOf(
                                            ep.chatId,
                                            ep.messageId,
                                            ep.documentId,
                                            ep.name,
                                            detail.data.series.title
                                        )
                                    )
                                )
                            }
                            title={
                                notDownloaded.length > 0
                                    ? "只入队未下载的集（推测集也是真实文件，一并入队）"
                                    : "没有待下载的集"
                            }
                        >
                            入队未下载的 {notDownloaded.length} 集
                        </button>
                    </div>

                    {/* P1：缺集明细。只读展示库里算出来的缺口，不反写采集/索引；
                        missing 为空说明「真实集号不足 2 个」或「连号不缺」，两种情况都不显示。 */}
                    {missingEpisodes.length > 0 && (
                        <div className="res-gap-strip">
                            <span className="res-gap-strip-label">
                                缺 {missingEpisodes.length} 集
                            </span>
                            <span className="res-gap-chips">
                                {missingEpisodes
                                    .slice(0, MISSING_CHIP_LIMIT)
                                    .map((n) => (
                                        <span className="res-gap-chip" key={n}>
                                            {n}
                                        </span>
                                    ))}
                                {missingEpisodes.length > MISSING_CHIP_LIMIT && (
                                    <span
                                        className="res-gap-chip is-more"
                                        title={`还有 ${missingEpisodes.length - MISSING_CHIP_LIMIT} 集未列出`}
                                    >
                                        +{missingEpisodes.length - MISSING_CHIP_LIMIT}
                                    </span>
                                )}
                            </span>
                        </div>
                    )}

                    {detailErr && <ErrorAlert text={detailErr} />}

                    <div
                        className="res-list"
                        ref={listRef}
                        onScroll={(e) => {
                            // 详情里的滚动不再续页，只保留滚动能力。
                            void e;
                        }}
                    >
                        {detailBusy && episodes.length === 0 && (
                            <div className="muted res-loading">读取集列表…</div>
                        )}
                        {!detailBusy && episodes.length === 0 && !detailErr && (
                            <div className="empty res-empty">
                                <div>这部剧还没有归属到具体文件</div>
                                <div className="hint">
                                    series_resources 里没有它的行，可能是采集时只登记了标题。
                                </div>
                            </div>
                        )}
                        {episodes.map((ep, idx) => {
                            const st = localStateOf(ep.localState);
                            const canPlay = ep.chatId !== 0 && ep.messageId !== 0;
                            return (
                                <div
                                    className={ep.guessed ? "res-ep is-guessed" : "res-ep"}
                                    key={`${ep.releaseBatchId}|${ep.episode}|${ep.resourceId}`}
                                >
                                    <span className="res-ep-no">
                                        {ep.episode > 0 ? `第${ep.episode}集` : "集号未知"}
                                    </span>
                                    {ep.guessed && (
                                        <span
                                            className="badge res-badge-guess"
                                            title="文件名 / 上下文里没有明确集号，按同一批次里的顺序推测；不参与「共 N 集」，也不用于缺集判断"
                                        >
                                            推测
                                        </span>
                                    )}
                                    <span className="res-ep-name" title={ep.name}>
                                        {ep.name}
                                    </span>
                                    <span className="muted res-ep-meta">
                                        {formatSize(ep.size)}
                                        {ep.releaseBatchId ? ` · 批次 ${ep.releaseBatchId.slice(0, 12)}` : ""}
                                    </span>
                                    {/* 四态同屏：当前态高亮，其余置灰，用户一眼看到「还没下」 */}
                                    <span className="res-states">
                                        {LOCAL_STATES.map((s) => (
                                            <span
                                                key={s.key}
                                                className={
                                                    ep.localState === s.key
                                                        ? `res-state ${s.cls} is-on`
                                                        : "res-state"
                                                }
                                            >
                                                {s.label}
                                            </span>
                                        ))}
                                    </span>
                                    {ep.inLibrary && (
                                        <span className="badge res-badge-lib" title="已在片库（与「已下载」是两个概念）">
                                            片库
                                        </span>
                                    )}
                                    <span className="res-ep-actions">
                                        <button
                                            className="btn btn-ghost btn-xs"
                                            disabled={!canPlay}
                                            title={canPlay ? "在浮层里播放（不用先下载）" : "库里没有这条消息的来源，无法播放"}
                                            onClick={() =>
                                                void openInViewer(idx, ep.chatId, ep.name)
                                            }
                                        >
                                            播放
                                        </button>
                                        <button
                                            className="btn btn-ghost btn-xs"
                                            disabled={ep.localState !== "none"}
                                            title={
                                                ep.localState !== "none"
                                                    ? `当前状态：${st.label}`
                                                    : "下载这一集到默认目录"
                                            }
                                            onClick={() =>
                                                void enqueue([
                                                    specOf(
                                                        ep.chatId,
                                                        ep.messageId,
                                                        ep.documentId,
                                                        ep.name,
                                                        detail.data.series.title
                                                    ),
                                                ])
                                            }
                                        >
                                            下载本集
                                        </button>
                                    </span>
                                </div>
                            );
                        })}
                    </div>
                </div>
            ) : !status || status.resources === 0 ? null : (
                <div className="res-list" ref={listRef} onScroll={
                    tab === "series" ? series.onScroll : tab === "photos" ? photos.onScroll : hints.onScroll
                }>
                    {tab === "series" && (
                        <>
                            {series.err && <ErrorAlert text={series.err} />}
                            {series.items.map((it) => (
                                <div
                                    className="res-series"
                                    key={it.id}
                                    onClick={() => void openDetail(it)}
                                    title={`点开看 ${it.title} 的集列表`}
                                >
                                    <span className="res-series-title">
                                        {/* 标题自己一个盒子做省略号：把角标塞进带 ellipsis 的
                                            盒子里，长标题会把「缺 N 集」一起截掉。 */}
                                        <span className="res-series-name">{it.title}</span>
                                        {it.season > 0 && (
                                            <span className="badge">第{it.season}季</span>
                                        )}
                                        {/* P1：缺集在列表就能看见，不用点进去。
                                            只在「够条件判断且有缺口」时出现：
                                            missingSummary 为空串 = 真实集号不足 2 个，不做判断。 */}
                                        {it.missingCount > 0 && (
                                            <span
                                                className="res-gap-badge"
                                                title={it.missingSummary}
                                            >
                                                缺 {it.missingCount} 集
                                            </span>
                                        )}
                                    </span>
                                    <span className="muted res-series-meta">
                                        <span className="res-series-stat">
                                            {it.episodeCount} 集 · {it.resourceCount} 文件
                                            {it.guessedCount > 0
                                                ? `（含 ${it.guessedCount} 推测）`
                                                : ""}
                                        </span>
                                        {/* P1：大小 / 集数 / 来源频道三件都上列表行 */}
                                        <span className="res-series-stat">
                                            {formatSize(it.totalSize)}
                                        </span>
                                        <span
                                            className="res-series-src"
                                            title={sourceChannelsTitle(it)}
                                        >
                                            {sourceChannelsText(it)}
                                        </span>
                                        <span className="res-series-stat res-series-recent">
                                            最近 {formatDateTime(it.lastSeenAt)}
                                        </span>
                                    </span>
                                </div>
                            ))}
                            {series.items.length === 0 && !series.loading && !series.err && (
                                <div className="empty res-empty">
                                    <div>没有匹配的剧</div>
                                    <div className="hint">
                                        本地库里还没有；点上方「在线搜索」会真去 Telegram 搜，
                                        顺手把「文本清单」线索里的 t.me 链接也取回来，不用先去线索 tab 手动取。
                                    </div>
                                </div>
                            )}
                            <div className="res-more" ref={series.markerRef}>
                                {series.loading ? (
                                    <span className="muted">加载中…</span>
                                ) : series.hasMore ? (
                                    <span className="muted">
                                        继续向下滚动自动加载（已显示 {series.items.length}
                                        {series.total > 0 ? ` / ${series.total}` : ""}）
                                    </span>
                                ) : series.items.length > 0 ? (
                                    <span className="muted">
                                        已经到底（共 {series.total > 0 ? series.total : series.items.length} 部）
                                    </span>
                                ) : null}
                            </div>
                        </>
                    )}

                    {tab === "photos" && (
                        <>
                            {photos.err && <ErrorAlert text={photos.err} />}
                            <div className="res-photo-grid">
                                {photos.items.map((it, idx) => (
                                    <div
                                        className="res-photo"
                                        key={it.resourceId}
                                        onClick={() => void openInViewer(idx, it.chatId, it.name)}
                                        title={`${it.name} · ${formatSize(it.size)}（点开看原图）`}
                                    >
                                        <PhotoThumb item={it} />
                                        {/* P1：图片行也把大小摆在明面上，不再只藏在 tooltip 里 */}
                                        <span className="res-photo-name">{it.name}</span>
                                        <span className="res-photo-size muted">
                                            {formatSize(it.size)}
                                        </span>
                                    </div>
                                ))}
                            </div>
                            {photos.items.length === 0 && !photos.loading && !photos.err && (
                                <div className="empty res-empty">
                                    <div>没有匹配的图片</div>
                                    <div className="hint">图片是采集时按 kind=photo 登记的那些。</div>
                                </div>
                            )}
                            <div className="res-more" ref={photos.markerRef}>
                                {photos.loading ? (
                                    <span className="muted">加载中…</span>
                                ) : photos.hasMore ? (
                                    <span className="muted">
                                        继续向下滚动自动加载（已显示 {photos.items.length}
                                        {photos.total > 0 ? ` / ${photos.total}` : ""}）
                                    </span>
                                ) : photos.items.length > 0 ? (
                                    <span className="muted">
                                        已经到底（共 {photos.total > 0 ? photos.total : photos.items.length} 张）
                                    </span>
                                ) : null}
                            </div>
                        </>
                    )}

                    {tab === "hints" && (
                        <>
                            {hints.err && <ErrorAlert text={hints.err} />}
                            {hints.items.map((it) => {
                                const key = `${it.sourceId}:${it.messageId}`;
                                const open = Boolean(openHints[key]);
                                const lines = (it.text ?? "").split("\n");
                                const links = it.links ?? [];
                                const clipped = !open && lines.length > 6;
                                // 「展开」只管正文太长；链接不再藏进展开里——
                                // 链接是这张卡的可操作部分，藏起来等于让人找不到入口。
                                const canExpand = lines.length > 6;
                                const busy = expandingKey === key;
                                return (
                                    <div className="res-hint" key={key}>
                                        <div className="res-hint-head">
                                            <span className="res-hint-source">
                                                {it.sourceLabel || it.sourceId}
                                            </span>
                                            <span className="muted res-hint-meta">
                                                {formatDateTime(it.createdAt)}
                                                {links.length > 0
                                                    ? ` · ${links.length} 个链接`
                                                    : ""}
                                            </span>
                                            {/* 没有 URL 的线索（纯 caption）也要能一键复制，
                                                不能只靠链接区——那种线索没有链接行。 */}
                                            <button
                                                className="btn btn-ghost btn-xs"
                                                title="复制这条线索的全文"
                                                onClick={() => void copyLink(it.text ?? "", key)}
                                            >
                                                {copiedLink === key ? "已复制" : "复制"}
                                            </button>
                                            {/* 线索里的链接「取回来」才算真资源：点了才会去
                                                逐条取消息并入库，剧集 tab 才会多起来。 */}
                                            {links.length > 0 && (
                                                <button
                                                    className="btn btn-ghost btn-xs"
                                                    title="把这些链接对应的消息逐条取回并入库"
                                                    disabled={busy}
                                                    onClick={() => void expandHint(it)}
                                                >
                                                    {busy
                                                        ? "取回中…"
                                                        : `取回 ${links.length} 条链接`}
                                                </button>
                                            )}
                                            {canExpand && (
                                                <button
                                                    className="btn btn-ghost btn-xs"
                                                    onClick={() =>
                                                        setOpenHints((prev) => ({
                                                            ...prev,
                                                            [key]: !open,
                                                        }))
                                                    }
                                                >
                                                    {open ? "收起" : "展开"}
                                                </button>
                                            )}
                                        </div>
                                        {/* 文案与链接是同一个整体（用户给的参照就是 Telegram 消息气泡）：
                                            链接**内嵌在正文里**、按原文位置高亮可点，不再单独列一串
                                            「https://t.me/… ［复制］」清单。
                                            点链接留在当前客户端里跳到那条消息，不开浏览器、不唤起官方客户端。
                                            只有正文那段会被 6 行折叠。 */}
                                        <div className="res-hint-text">
                                            <span className={clipped ? "res-hint-clip" : ""}>
                                                {hintLinkNodes(
                                                    (open ? lines : lines.slice(0, 6)).join("\n"),
                                                    (url) => void openLink(url),
                                                    links
                                                )}
                                            </span>
                                        </div>
                                    </div>
                                );
                            })}
                            {hints.items.length === 0 && !hints.loading && !hints.err && (
                                <div className="empty res-empty">
                                    <div>没有匹配的线索</div>
                                    <div className="hint">
                                        线索是采集时判定为「文本清单 / 片单」的那些消息。
                                    </div>
                                </div>
                            )}
                            <div className="res-more" ref={hints.markerRef}>
                                {hints.loading ? (
                                    <span className="muted">加载中…</span>
                                ) : hints.hasMore ? (
                                    <span className="muted">
                                        继续向下滚动自动加载（已显示 {hints.items.length}
                                        {hints.total > 0 ? ` / ${hints.total}` : ""}）
                                    </span>
                                ) : hints.items.length > 0 ? (
                                    <span className="muted">
                                        已经到底（共 {hints.total > 0 ? hints.total : hints.items.length} 条）
                                    </span>
                                ) : null}
                            </div>
                        </>
                    )}
                </div>
            )}

            {/* 图片 / 集预览：复用现有浮层（缩放、拖动、Esc 关闭都在里面） */}
            {viewerIndex >= 0 &&
                (tab === "photos" && !detail
                    ? photos.items.length > 0
                    : episodeViewerItems.length > 0) && (
                    <MediaViewer
                        items={
                            detail || tab !== "photos"
                                ? episodeViewerItems
                                : photos.items.map((it) => ({
                                      chatId: it.chatId,
                                      messageId: it.messageId,
                                      name: it.name,
                                      size: it.size,
                                      kind: "photo",
                                  }))
                        }
                        index={Math.min(
                            viewerIndex,
                            (detail || tab !== "photos"
                                ? episodeViewerItems.length
                                : photos.items.length) - 1
                        )}
                        onIndex={setViewerIndex}
                        onClose={() => setViewerIndex(-1)}
                        onDownload={(item) => {
                            const src = detail
                                ? episodes.find(
                                      (e) =>
                                          e.chatId === item.chatId && e.messageId === item.messageId
                                  )
                                : null;
                            const docId = src?.documentId ?? 0;
                            void enqueue([
                                specOf(
                                    item.chatId,
                                    item.messageId,
                                    docId,
                                    item.name,
                                    detail?.data.series.title ?? ""
                                ),
                            ]);
                        }}
                    />
                )}
        </div>
    );
}
