// 片库页：本地索引过的消息在这里查。
//
// 与「会话」页的区别：这一页的数据来自本地 SQLite（msg_index），
// 关掉客户端/断网也能搜索、筛选、多选、入队；同步只是把新消息补进来。
import {useCallback, useEffect, useMemo, useRef, useState} from "react";
import {chats, history, library, player} from "../api";
import type {IndexChat, ItemSpec, MsgEntry, MsgQuery} from "../api";
import {errorMessage, extIcon, formatSize, formatTime, isNearBottom} from "../utils";

const PAGE = 100;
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

const ORDER_FILTERS = [
    {key: "new", label: "最新在前"},
    {key: "old", label: "最早在前"},
    {key: "big", label: "大文件在前"},
] as const;

/** 一个会话在「同步目标」下拉里的选项。 */
interface ChatOption {
    id: number;
    title: string;
    indexed?: IndexChat;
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
}: {
    entry: MsgEntry;
    isSel: boolean;
    /** 是否是相册展开出来的成员行（缩进、不再重复「相册」徽标）。 */
    inAlbum: boolean;
    onToggle: (entry: MsgEntry) => void;
}) {
    const dur = durationText(entry.duration);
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
            <LibThumb entry={entry} />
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
    // ---- 会话与同步 ----
    const [options, setOptions] = useState<ChatOption[]>([]);
    const [chatId, setChatId] = useState(0); // 0 = 全部已索引会话
    const [syncing, setSyncing] = useState(false);
    const [error, setError] = useState("");
    const [notice, setNotice] = useState("");

    // ---- 查询条件 ----
    const [keyword, setKeyword] = useState("");
    const [debounced, setDebounced] = useState("");
    const [kind, setKind] = useState("");
    const [sizeKey, setSizeKey] = useState<string>("all");
    const [order, setOrder] = useState<string>("new");
    // 只看重复：同一份文件（document_id 相同）在索引里出现多次的条目。
    const [onlyDup, setOnlyDup] = useState(false);

    // ---- 结果 ----
    const [rows, setRows] = useState<MsgEntry[]>([]);
    const [total, setTotal] = useState(0);
    const [kinds, setKinds] = useState<Record<string, number>>({});
    const [offset, setOffset] = useState(0);
    const [hasMore, setHasMore] = useState(false);
    const [loading, setLoading] = useState(false);

    // 多选：key 是 chatId:messageId，值保留整条记录，入队时不用再查。
    const [selected, setSelected] = useState<Record<string, MsgEntry>>({});
    // 相册整组是否展开（默认折叠成一行）。
    const [expanded, setExpanded] = useState<Record<string, boolean>>({});
    const [verifying, setVerifying] = useState(false);

    const reqSeq = useRef(0);

    // 关键词防抖：输入即搜，但不停顿就不发请求。
    useEffect(() => {
        const timer = window.setTimeout(() => setDebounced(keyword.trim()), 300);
        return () => window.clearTimeout(timer);
    }, [keyword]);

    const refreshChats = useCallback(async () => {
        try {
            const indexed = await library.chats();
            const remote = await chats.list(0, 200, "");
            const byId = new Map<number, ChatOption>();
            for (const c of indexed) {
                byId.set(c.chatId, {
                    id: c.chatId,
                    title: c.title || `会话 ${c.chatId}`,
                    indexed: c,
                });
            }
            for (const c of remote) {
                const prev = byId.get(c.id);
                byId.set(c.id, {
                    id: c.id,
                    title: c.title || prev?.title || `会话 ${c.id}`,
                    indexed: prev?.indexed,
                });
            }
            const list = Array.from(byId.values()).sort((a, b) => {
                // 已索引的排前面，其次按名字。
                const ai = a.indexed ? 1 : 0;
                const bi = b.indexed ? 1 : 0;
                if (ai !== bi) {
                    return bi - ai;
                }
                return a.title.localeCompare(b.title, "zh-CN");
            });
            setOptions(list);
        } catch (err) {
            // 会话列表拉不到不影响本地查询，只提示一次。
            setError(errorMessage(err));
        }
    }, []);

    useEffect(() => {
        void refreshChats();
    }, [refreshChats]);

    const current = useMemo(
        () => options.find((o) => o.id === chatId)?.indexed,
        [options, chatId]
    );

    // 查询：条件变化或翻页时都走这里。reqSeq 保证只采用最后一次请求的结果。
    const runQuery = useCallback(
        async (nextOffset: number, append: boolean) => {
            const seq = ++reqSeq.current;
            const size = SIZE_FILTERS.find((s) => s.key === sizeKey) ?? SIZE_FILTERS[0];
            const query: MsgQuery = {
                chatId,
                keyword: debounced,
                kinds: kind ? [kind] : [],
                minSize: size.min,
                maxSize: size.max,
                since: 0,
                until: 0,
                order,
                onlyDup,
                limit: PAGE,
                offset: nextOffset,
            };
            setLoading(true);
            setError("");
            try {
                const page = await library.search(query);
                if (seq !== reqSeq.current) {
                    return;
                }
                const list = page.messages ?? [];
                setRows((prev) => (append ? [...prev, ...list] : list));
                setTotal(page.total ?? 0);
                setKinds((page.kinds ?? {}) as Record<string, number>);
                setHasMore(Boolean(page.hasMore));
                setOffset(nextOffset + list.length);
            } catch (err) {
                if (seq === reqSeq.current) {
                    setError(errorMessage(err));
                }
            } finally {
                if (seq === reqSeq.current) {
                    setLoading(false);
                }
            }
        },
        [chatId, debounced, kind, sizeKey, order, onlyDup]
    );

    // 条件一变就回到第一页（保留已选，方便连续挑）。
    useEffect(() => {
        void runQuery(0, false);
    }, [runQuery]);

    const listRef = useRef<HTMLDivElement | null>(null);

    // 滚到底部自动续页：不用再点按钮。
    const onListScroll = (e: React.UIEvent<HTMLDivElement>) => {
        if (!hasMore || loading) {
            return;
        }
        if (isNearBottom(e.currentTarget, 240)) {
            void runQuery(offset, true);
        }
    };

    // 首页没填满容器时（大屏 / 筛选命中很少），滚不动也就触发不了滚动事件，
    // 这里主动续一页，直到填满或者没有更多。
    useEffect(() => {
        const el = listRef.current;
        if (!el || loading || !hasMore) {
            return;
        }
        if (el.scrollHeight <= el.clientHeight + 40) {
            void runQuery(offset, true);
        }
    }, [rows.length, loading, hasMore, offset, runQuery]);

    const doSync = async (mode: "head" | "deep") => {
        if (chatId === 0) {
            setError("先选一个会话，再同步它的消息");
            return;
        }
        setSyncing(true);
        setError("");
        setNotice("");
        try {
            const res = await library.sync(chatId, mode, mode === "head" ? 5 : 10);
            const label = mode === "head" ? "同步最新" : "继续往前挖";
            setNotice(
                `${label}完成：新增 ${res.added} 条（写入 ${res.written} 条），` +
                    `本会话共 ${res.messages} 条 · ${formatSize(res.bytes)}` +
                    (res.exhausted ? "，已到历史尽头" : "")
            );
            await refreshChats();
            await runQuery(0, false);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setSyncing(false);
        }
    };

    const clearChatIndex = async () => {
        if (chatId === 0) {
            setError("先选一个会话，再清空它的索引");
            return;
        }
        const title = options.find((o) => o.id === chatId)?.title ?? "";
        if (!window.confirm(`清空「${title}」的本地索引？已下载的文件不受影响。`)) {
            return;
        }
        try {
            await library.clearChat(chatId);
            setSelected({});
            setNotice("已清空该会话的本地索引");
            await refreshChats();
            await runQuery(0, false);
        } catch (err) {
            setError(errorMessage(err));
        }
    };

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

    const groups = useMemo(() => groupRows(rows), [rows]);

    const selectedList = useMemo(() => Object.values(selected), [selected]);
    const selectedBytes = useMemo(
        () => selectedList.reduce((sum, e) => sum + (e.size || 0), 0),
        [selectedList]
    );
    const allVisibleSelected = rows.length > 0 && rows.every((r) => selected[`${r.chatId}:${r.messageId}`]);

    const toggleAllVisible = () => {
        if (allVisibleSelected) {
            setSelected((prev) => {
                const next = {...prev};
                for (const r of rows) {
                    delete next[`${r.chatId}:${r.messageId}`];
                }
                return next;
            });
            return;
        }
        setSelected((prev) => {
            const next = {...prev};
            for (const r of rows) {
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

    const chatsTotal = useMemo(
        () => options.reduce((sum, o) => sum + (o.indexed?.messages ?? 0), 0),
        [options]
    );

    // 当前范围内的索引总数：用各类型计数相加，避免「全部」的数和其它 chip 口径不一致。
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
                        {current
                            ? `${current.messages} 条 · ${formatSize(current.bytes)}`
                            : `${options.filter((o) => o.indexed).length} 个会话 · ${chatsTotal} 条`}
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
                        title="选择会话：同步它，或只看它的条目"
                    >
                        <option value={0}>全部已索引会话</option>
                        {options.map((o) => (
                            <option key={o.id} value={o.id}>
                                {o.indexed ? `${o.title}（${o.indexed.messages}）` : o.title}
                            </option>
                        ))}
                    </select>
                    <button
                        className="btn btn-primary btn-sm"
                        disabled={syncing || chatId === 0}
                        onClick={() => void doSync("head")}
                        title="只补这个会话的新消息"
                    >
                        {syncing ? "同步中…" : "同步最新"}
                    </button>
                    <button
                        className="btn btn-ghost btn-sm"
                        disabled={syncing || chatId === 0}
                        onClick={() => void doSync("deep")}
                        title="从已索引的最旧一条继续往前挖，补更早的历史"
                    >
                        继续往前挖
                    </button>
                    <button
                        className="btn btn-ghost btn-sm"
                        disabled={syncing || chatId === 0 || !current}
                        onClick={() => void clearChatIndex()}
                        title="只删本地索引，不动已下载的文件"
                    >
                        清空索引
                    </button>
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
                            // 会话列表和「已下载」标记都会变，两样一起刷。
                            void refreshChats();
                            void runQuery(0, false);
                        }}
                        title="重新读取会话列表，并刷新「已下载」标记"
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
                    title="按大小筛选"
                >
                    {SIZE_FILTERS.map((f) => (
                        <option key={f.key} value={f.key}>
                            {f.label}
                        </option>
                    ))}
                </select>

                <select
                    className="input library-select library-select-sm"
                    value={order}
                    onChange={(e) => setOrder(e.target.value)}
                    title="排序方式"
                >
                    {ORDER_FILTERS.map((f) => (
                        <option key={f.key} value={f.key}>
                            {f.label}
                        </option>
                    ))}
                </select>

                <button
                    className={
                        onlyDup
                            ? "library-chip library-chip-dup active"
                            : "library-chip library-chip-dup"
                    }
                    onClick={() => setOnlyDup((v) => !v)}
                    title="同一份文件（转发 / 多会话搬运）在片库里出现多次的条目；下载时只会占一份空间"
                >
                    只看重复
                </button>
            </div>

            <div className="library-list" ref={listRef} onScroll={onListScroll}>
                {rows.length === 0 && !loading && (
                    <div className="empty library-empty">
                        {scopeTotal > 0 ? (
                            <>
                                <div>没有符合条件的条目</div>
                                <div className="hint">
                                    把关键词或类型放宽一点，或者先清空筛选。
                                </div>
                            </>
                        ) : (
                            <>
                                <div>片库还是空的</div>
                                <div className="hint">
                                    上面选一个会话 → 点「同步最新」，把它的媒体消息收进本地索引。
                                    同步一次之后，搜索和筛选都不用再联网。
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
                                <LibThumb entry={first} />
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
                                    />
                                ))}
                        </div>
                    );
                })}

                {rows.length > 0 && (
                    <div className="library-more">
                        {loading ? (
                            <span className="muted">加载中…</span>
                        ) : hasMore ? (
                            <span className="muted">
                                向下滚动自动加载（已显示 {rows.length} / {total}）
                            </span>
                        ) : (
                            <span className="muted">
                                已经到底（共 {total} 条）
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
                            disabled={rows.length === 0}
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
        </div>
    );
}
