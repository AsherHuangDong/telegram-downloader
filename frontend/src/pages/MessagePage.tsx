// 消息页：浏览会话消息、搜索消息，勾选含媒体的消息加入下载队列。
import {useEffect, useMemo, useRef, useState} from "react";
import {batch, chats, dialogs, player, send} from "../api";
import {ChatType} from "../api";
import {ErrorAlert} from "../components/ErrorAlert";
import type {
    BatchPreview,
    Chat,
    ItemSpec,
    Message,
    SearchHit,
    TextLink,
} from "../api";
import {
    errorMessage,
    extIcon,
    formatSize,
    formatTime,
    isNearBottom,
} from "../utils";
import {ChatAvatar} from "../ChatAvatar";

interface Selection {
    messageId: number;
    originalName: string;
    customName: string;
    caption: string;
}

const PAGE_SIZE = 50;

// 每个会话的草稿与订阅状态都存在 localStorage：
// 切会话、关窗口都不丢，符合「每个对话一个输入框」的直觉。
const draftKey = (chatId: number) => `td.draft.${chatId}`;
const subKey = (chatId: number) => `td.sub.${chatId}`;

function readDraft(chatId: number): string {
    try {
        return localStorage.getItem(draftKey(chatId)) ?? "";
    } catch {
        return "";
    }
}

function writeDraft(chatId: number, text: string) {
    try {
        if (text) {
            localStorage.setItem(draftKey(chatId), text);
        } else {
            localStorage.removeItem(draftKey(chatId));
        }
    } catch {
        // 隐私模式下 localStorage 可能不可用，忽略即可。
    }
}

function readSubscription(chatId: number): boolean {
    try {
        return localStorage.getItem(subKey(chatId)) === "1";
    } catch {
        return false;
    }
}

function writeSubscription(chatId: number, on: boolean) {
    try {
        if (on) {
            localStorage.setItem(subKey(chatId), "1");
        } else {
            localStorage.removeItem(subKey(chatId));
        }
    } catch {
        // 同上。
    }
}

// 预览地址缓存：同一个本地服务端口下地址是稳定的，翻回来不重复问后台。
const previewUrlCache = new Map<string, string>();
// 缩略图地址缓存：与上面的原图地址分开存，滚动时直接复用。
const thumbUrlCache = new Map<string, string>();

/** useInView 返回元素是否在视口附近，以及是否曾经进入过（用于懒加载 + 离开视口后卸载图片）。
 *  离开后卸载是关键：一屏几十张图全留在 DOM 里会把内存吃满，滑动就卡。 */
function useInView() {
    const ref = useRef<HTMLDivElement | null>(null);
    const [visible, setVisible] = useState(false);
    const [seen, setSeen] = useState(false);
    useEffect(() => {
        const el = ref.current;
        if (!el) {
            return;
        }
        if (typeof IntersectionObserver === "undefined") {
            setVisible(true);
            setSeen(true);
            return;
        }
        const io = new IntersectionObserver(
            (entries) => {
                const on = entries.some((e) => e.isIntersecting);
                setVisible(on);
                if (on) {
                    setSeen(true);
                }
            },
            {rootMargin: "800px 0px"}
        );
        io.observe(el);
        return () => io.disconnect();
    }, []);
    return {ref, visible, seen};
}

/** MediaPreview 显示消息里的媒体：先出服务器缩略图（快），失败再退回原图/原视频首帧。 */
function MediaPreview({
    chatId,
    msg,
    className,
}: {
    chatId: number;
    msg: Message;
    className?: string;
}) {
    const media = msg.media!;
    const video = media.kind === "document" && isVideoExt(media.ext);
    const key = `${chatId}:${msg.id}`;
    const thumbKey = `t:${key}`;
    const {ref, visible, seen} = useInView();
    const [src, setSrc] = useState(thumbUrlCache.get(thumbKey) ?? "");
    const [fallback, setFallback] = useState(previewUrlCache.get(key) ?? "");
    const [failed, setFailed] = useState(false);

    useEffect(() => {
        if (!seen || src) {
            return;
        }
        let alive = true;
        void (async () => {
            try {
                const url = await player.thumb(chatId, msg.id, 640);
                if (!alive) {
                    return;
                }
                thumbUrlCache.set(thumbKey, url);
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
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [seen, chatId, msg.id]);

    // 缩略图取不到（有些视频没有服务端缩略图）时，退回原文件首帧。
    useEffect(() => {
        if (!failed || fallback || !seen) {
            return;
        }
        let alive = true;
        void (async () => {
            try {
                const url = await player.url(chatId, msg.id, media.name);
                if (!alive) {
                    return;
                }
                previewUrlCache.set(key, url);
                setFallback(url);
            } catch {
                /* 保持占位图标 */
            }
        })();
        return () => {
            alive = false;
        };
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [failed, seen, chatId, msg.id]);

    const imgClass = className ? `media-preview ${className}` : "media-preview";

    return (
        <div className="media-frame" ref={ref}>
            {!visible ? null : failed && !fallback ? (
                <span className="media-cell-icon" title="取不到预览图">
                    {extIcon(media.ext)}
                </span>
            ) : fallback && video ? (
                <video
                    className={imgClass}
                    src={`${fallback}#t=0.1`}
                    preload="metadata"
                    muted
                    playsInline
                />
            ) : src || fallback ? (
                <img
                    className={imgClass}
                    src={src || fallback}
                    alt={media.name}
                    decoding="async"
                    draggable={false}
                    onError={() => {
                        if (src) {
                            setSrc("");
                            setFailed(true);
                        }
                    }}
                />
            ) : (
                <div className="media-preview-loading">…</div>
            )}
        </div>
    );
}

/** isVideoExt 按扩展名判断是不是视频（决定显示播放按钮、用 <video> 渲染）。 */
function isVideoExt(ext: string) {
    switch ((ext || "").toLowerCase().replace(/^\./, "")) {
        case "mp4":
        case "m4v":
        case "mov":
        case "webm":
        case "mkv":
        case "avi":
        case "ts":
            return true;
        default:
            return false;
    }
}

/** MediaViewer 是全屏预览：图片可滚轮/按钮缩放拖动，视频可直接播放。 */
function MediaViewer({
    chatId,
    msgs,
    index,
    onIndex,
    onClose,
    onDownload,
}: {
    chatId: number;
    msgs: Message[];
    index: number;
    onIndex: (next: number) => void;
    onClose: () => void;
    onDownload: (msg: Message) => void;
}) {
    const msg = msgs[index];
    const [url, setUrl] = useState("");
    const [error, setError] = useState("");
    // 视频的其它清晰度（Telegram alt_documents），有就给出切换按钮。
    const [variants, setVariants] = useState<
        {label: string; url: string; size: number}[]
    >([]);
    const [activeVariant, setActiveVariant] = useState("");
    // 图片缩放：scale 是当前倍数，pos 是拖动偏移。
    const [scale, setScale] = useState(1);
    const [pos, setPos] = useState({x: 0, y: 0});
    const drag = useRef<{x: number; y: number; ox: number; oy: number} | null>(
        null
    );

    const video = msg ? isVideoExt(msg.media?.ext ?? "") : false;

    // 切换条目时重新取地址。
    useEffect(() => {
        if (!msg) {
            return;
        }
        let alive = true;
        setUrl("");
        setError("");
        setVariants([]);
        setActiveVariant("");
        setScale(1);
        setPos({x: 0, y: 0});
        void (async () => {
            try {
                const info = await player.open(chatId, msg.id);
                if (!alive) {
                    return;
                }
                setUrl(info?.url ?? "");
                const list = (info?.variants ?? []).map((v) => ({
                    label: v.label,
                    url: v.url,
                    size: v.size ?? 0,
                }));
                setVariants(list);
            } catch (err) {
                if (alive) {
                    setError(errorMessage(err));
                }
            }
        })();
        return () => {
            alive = false;
        };
    }, [chatId, msg?.id]);

    // 键盘：Esc 关闭，左右切换，+/- 缩放。
    useEffect(() => {
        const onKey = (e: KeyboardEvent) => {
            if (e.key === "Escape") {
                onClose();
            } else if (e.key === "ArrowLeft" && index > 0) {
                onIndex(index - 1);
            } else if (e.key === "ArrowRight" && index < msgs.length - 1) {
                onIndex(index + 1);
            } else if (!video && (e.key === "+" || e.key === "=")) {
                setScale((s) => Math.min(8, s * 1.25));
            } else if (!video && e.key === "-") {
                setScale((s) => Math.max(1, s / 1.25));
            }
        };
        window.addEventListener("keydown", onKey);
        return () => window.removeEventListener("keydown", onKey);
    }, [index, msgs.length, onClose, onIndex, video]);

    if (!msg) {
        return null;
    }

    const zoomBy = (factor: number) =>
        setScale((s) => Math.min(8, Math.max(1, s * factor)));

    // 选了某个清晰度后，标题下面那行改成显示这一版的真实大小。
    const activeInfo = variants.find((v) => v.url === activeVariant);

    return (
        <div className="viewer-backdrop" onClick={onClose}>
            <div className="viewer-head" onClick={(e) => e.stopPropagation()}>
                <div className="viewer-title">
                    <strong>{msg.media?.name}</strong>
                    <span className="muted">
                        {activeInfo
                            ? `${activeInfo.label} · ${formatSize(activeInfo.size)}`
                            : mediaMeta(msg.media)}
                    </span>
                </div>
                <div className="viewer-actions">
                    {index > 0 && (
                        <button
                            className="btn btn-ghost btn-xs"
                            onClick={() => onIndex(index - 1)}
                        >
                            ‹ 上一个
                        </button>
                    )}
                    {index < msgs.length - 1 && (
                        <button
                            className="btn btn-ghost btn-xs"
                            onClick={() => onIndex(index + 1)}
                        >
                            下一个 ›
                        </button>
                    )}
                    {!video && (
                        <>
                            <button
                                className="btn btn-ghost btn-xs"
                                onClick={() => zoomBy(1 / 1.25)}
                                title="缩小"
                            >
                                −
                            </button>
                            <span className="muted viewer-scale">
                                {Math.round(scale * 100)}%
                            </span>
                            <button
                                className="btn btn-ghost btn-xs"
                                onClick={() => zoomBy(1.25)}
                                title="放大"
                            >
                                +
                            </button>
                            <button
                                className="btn btn-ghost btn-xs"
                                onClick={() => {
                                    setScale(1);
                                    setPos({x: 0, y: 0});
                                }}
                            >
                                适应窗口
                            </button>
                        </>
                    )}
                    {video && variants.length > 0 && (
                        <span className="viewer-qualities">
                            <span className="muted">清晰度</span>
                            <button
                                className={
                                    activeVariant === ""
                                        ? "btn btn-xs btn-primary"
                                        : "btn btn-xs btn-ghost"
                                }
                                title="原始文件"
                                onClick={() => setActiveVariant("")}
                            >
                                原画
                            </button>
                            {variants.map((v) => (
                                <button
                                    key={v.url}
                                    className={
                                        activeVariant === v.url
                                            ? "btn btn-xs btn-primary"
                                            : "btn btn-xs btn-ghost"
                                    }
                                    title={`${v.label} · ${formatSize(v.size)}`}
                                    onClick={() => setActiveVariant(v.url)}
                                >
                                    {v.label}
                                </button>
                            ))}
                        </span>
                    )}
                    <button
                        className="btn btn-ghost btn-xs"
                        onClick={() => onDownload(msg)}
                    >
                        下载
                    </button>
                    <button className="btn btn-ghost btn-xs" onClick={onClose}>
                        关闭
                    </button>
                </div>
            </div>

            <div
                className="viewer-stage"
                onClick={(e) => e.stopPropagation()}
                onWheel={(e) => {
                    if (video) {
                        return;
                    }
                    zoomBy(e.deltaY < 0 ? 1.15 : 1 / 1.15);
                }}
            >
                {error && <div className="viewer-error">{error}</div>}
                {!url && !error && <div className="viewer-hint">加载中…</div>}

                {url && video && (
                    <video
                        // key 绑定源地址：切换清晰度时重建元素，避免 WebView 复用旧缓冲。
                        key={activeVariant || url}
                        className="viewer-video"
                        src={activeVariant || url}
                        controls
                        autoPlay
                        onError={() =>
                            setError(
                                "这个编码 WebView 播不了（常见于 mkv/avi），点「下载」后用本地播放器看"
                            )
                        }
                    />
                )}

                {url && !video && (
                    <img
                        className="viewer-img"
                        src={url}
                        alt={msg.media?.name ?? ""}
                        draggable={false}
                        style={{
                            transform: `translate(${pos.x}px, ${pos.y}px) scale(${scale})`,
                            cursor: scale > 1 ? "grab" : "zoom-in",
                        }}
                        onDoubleClick={() => {
                            if (scale > 1) {
                                setScale(1);
                                setPos({x: 0, y: 0});
                            } else {
                                setScale(2);
                            }
                        }}
                        onMouseDown={(e) => {
                            if (scale <= 1) {
                                return;
                            }
                            drag.current = {
                                x: e.clientX,
                                y: e.clientY,
                                ox: pos.x,
                                oy: pos.y,
                            };
                        }}
                        onMouseMove={(e) => {
                            const d = drag.current;
                            if (!d) {
                                return;
                            }
                            setPos({
                                x: d.ox + (e.clientX - d.x),
                                y: d.oy + (e.clientY - d.y),
                            });
                        }}
                        onMouseUp={() => {
                            drag.current = null;
                        }}
                        onMouseLeave={() => {
                            drag.current = null;
                        }}
                    />
                )}
            </div>
        </div>
    );
}

/** TAG_RE 抓 #标签：字母、数字、下划线，够覆盖 Telegram 的标签规则。 */
const TAG_RE = /(#[\p{L}\p{N}_]+)/gu;

/** renderText 把消息文本里的 #标签 变成可点的片段。 */
function renderText(text: string, onTag?: (tag: string) => void) {
    if (!onTag) {
        return text;
    }
    const parts = text.split(TAG_RE);
    return parts.map((part, i) =>
        i % 2 === 1 ? (
            <span
                key={i}
                className="tag-link"
                title={`在这个会话里搜索 ${part}`}
                onClick={(e) => {
                    e.stopPropagation();
                    onTag(part);
                }}
            >
                {part}
            </span>
        ) : (
            part
        )
    );
}

/** LinkRows 把一条消息里的链接逐条列出来，一条占一行。
 *
 * 之前是把链接混在正文里（inline），正文一长、链接一多就眼花。
 * 现在正文按原样排版，#标签 照旧可点；链接统一在正文下方一行一条：
 * 类型图标 + 链接文字 + 真实地址 + 复制。
 */
function LinkRows({
    links,
    onLink,
}: {
    links: TextLink[] | null | undefined;
    onLink?: (link: TextLink) => void;
}) {
    const list = (links ?? []).filter((l) => l.url);
    if (list.length === 0) {
        return null;
    }
    return (
        <div className="msg-links">
            {list.map((link, i) => (
                <div className="msg-link-row" key={`${i}-${link.url}`}>
                    <span className="msg-link-kind" title={link.kind}>
                        {link.kind === "tg" ? "↗" : link.kind === "invite" ? "⛨" : "🌐"}
                    </span>
                    <button
                        className="msg-link-main"
                        title={
                            link.kind === "tg"
                                ? `点这里跳到 ${link.url}`
                                : link.kind === "invite"
                                ? `频道邀请链接，需要先在 Telegram 里加入（${link.url}）`
                                : `用浏览器打开 ${link.url}`
                        }
                        onClick={(e) => {
                            // 点链接不能顺带触发「定位到这条消息」。
                            e.stopPropagation();
                            onLink?.(link);
                        }}
                    >
                        <span className="msg-link-text">{link.text || link.url}</span>
                        <span className="msg-link-url">{link.url}</span>
                    </button>
                    <button
                        className="msg-link-copy"
                        title="复制这条链接"
                        onClick={async (e) => {
                            e.stopPropagation();
                            try {
                                await navigator.clipboard.writeText(link.url);
                            } catch {
                                /* 剪贴板不可用时静默 */
                            }
                        }}
                    >
                        复制
                    </button>
                </div>
            ))}
        </div>
    );
}

/** chatTypeLabel 会话类型的中文名：标题右侧的小徽标，和主流客户端一致。 */
function chatTypeLabel(chat: Chat) {
    switch (chat.type) {
        case ChatType.ChatChannel:
            return "频道";
        case ChatType.ChatGroup:
            return "群组";
        default:
            return "私聊";
    }
}

/** formatDuration 把秒数转成 mm:ss / h:mm:ss。 */
function formatDuration(seconds: number) {
    const s = Math.max(0, Math.round(seconds));
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    const sec = s % 60;
    const mm = String(m).padStart(h > 0 ? 2 : 1, "0");
    const ss = String(sec).padStart(2, "0");
    return h > 0 ? `${h}:${mm}:${ss}` : `${mm}:${ss}`;
}

/** mediaMeta 拼出「大小 · 分辨率 · 时长 · 上传时间」。 */
function mediaMeta(media: Message["media"]) {
    if (!media) {
        return "";
    }
    const bits = [formatSize(media.size)];
    if (media.width > 0 && media.height > 0) {
        bits.push(`${media.width}×${media.height}`);
    }
    if (media.duration > 0) {
        bits.push(formatDuration(media.duration));
    }
    if (media.date > 0) {
        bits.push(formatTime(media.date));
    }
    return bits.join(" · ");
}

/** MessageGroup 是一条「行」：普通消息只有一条，相册（同 groupedId）有多条。 */
interface MessageGroup {
    key: string;
    msgs: Message[];
}

/** groupMessages 把同一相册的消息合成一行，相册内按消息 ID 升序。
 *
 * 按 groupedId 全局归组，而不是只看「相邻」：翻页、按类型过滤、搜索结果
 * 都可能让同一相册的成员在数组里不再挨着，一旦拆开，同一条消息的媒体就会
 * 显示成两块、文案只跟着其中一块（用户看到的「文字和媒体分开了」）。
 * 相册归到第一次出现的位置，其余成员从原位置摘掉。
 */
function groupMessages(list: Message[]): MessageGroup[] {
    const groups: MessageGroup[] = [];
    const albums = new Map<number, MessageGroup>();
    for (const msg of list) {
        if (msg.groupedId) {
            const exist = albums.get(msg.groupedId);
            if (exist) {
                exist.msgs.push(msg);
                continue;
            }
            const grp: MessageGroup = {
                key: `album-${msg.groupedId}`,
                msgs: [msg],
            };
            albums.set(msg.groupedId, grp);
            groups.push(grp);
            continue;
        }
        groups.push({key: String(msg.id), msgs: [msg]});
    }
    groups.forEach((g) => {
        if (g.msgs.length > 1) {
            g.msgs.sort((a, b) => a.id - b.id);
        }
    });
    return groups;
}

/** cellRatio 按原始宽高比定格子，过窄过宽的极端比例压一压，免得一行被撑太高。 */
function cellRatio(media: Message["media"]) {
    if (!media || media.width <= 0 || media.height <= 0) {
        return 1;
    }
    const ratio = media.width / media.height;
    return Math.min(2.4, Math.max(0.8, ratio));
}

/** isImageExt 按扩展名判断是不是图片。 */
function isImageExt(ext: string) {
    switch ((ext || "").toLowerCase().replace(/^\./, "")) {
        case "jpg":
        case "jpeg":
        case "png":
        case "gif":
        case "webp":
        case "bmp":
            return true;
        default:
            return false;
    }
}

/** isVisual 判断这条媒体能不能直接当图片/视频预览（照片与视频都是）。 */
function isVisual(media: Message["media"]) {
    if (!media) {
        return false;
    }
    if (media.kind === "photo") {
        return true;
    }
    return isVideoExt(media.ext) || isImageExt(media.ext);
}

/** MediaCell 是相册里的一个格子：预览图 + 文件名。
 *  点格子打开大图/播放器，左上角小方框负责勾选，右上角悬停可单独下载。 */
function MediaCell({
    chatId,
    msg,
    selected,
    onToggle,
    onDownload,
    onOpen,
}: {
    chatId: number;
    msg: Message;
    selected: boolean;
    onToggle: (msg: Message) => void;
    onDownload: (msg: Message) => void;
    onOpen: (msg: Message) => void;
}) {
    const media = msg.media!;
    const video = media.kind === "document" && isVideoExt(media.ext);
    return (
        <div
            className={selected ? "media-cell is-selected" : "media-cell"}
            style={{aspectRatio: String(cellRatio(media))}}
            title={`${media.name}\n${mediaMeta(media)}`}
            onClick={() => onOpen(msg)}
        >
            <MediaPreview chatId={chatId} msg={msg} />
            {video && <span className="media-cell-play">▶</span>}
            <label
                className="media-cell-check"
                title={selected ? "取消选中这个文件" : "选中这个文件"}
                onClick={(e) => e.stopPropagation()}
            >
                <input
                    type="checkbox"
                    checked={selected}
                    onChange={() => onToggle(msg)}
                />
            </label>
            <button
                className="btn btn-ghost btn-xs media-cell-dl"
                title="只下载这一个文件"
                onClick={(e) => {
                    e.stopPropagation();
                    onDownload(msg);
                }}
            >
                下载
            </button>
            <span className="media-cell-name">{media.name}</span>
        </div>
    );
}

/** MessageRow 渲染一条消息（或一个相册），历史列表与搜索结果共用。 */
function MessageRow({
    chatId,
    grp,
    sel,
    highlight,
    hint,
    downloading,
    onToggleGroup,
    onToggleOne,
    onRename,
    onLocate,
    onQuickDownload,
    onSaveAs,
    onForward,
    onTag,
    onLink,
    onOpen,
    onDelete,
    onReply,
}: {
    chatId: number;
    grp: MessageGroup;
    sel: Record<number, Selection>;
    highlight: boolean;
    hint?: string;
    downloading?: boolean;
    onToggleGroup: (msgs: Message[]) => void;
    onToggleOne: (msg: Message) => void;
    onRename: (messageId: number, name: string) => void;
    onLocate?: (msg: Message) => void;
    onQuickDownload?: (msgs: Message[]) => void;
    onSaveAs?: (msg: Message) => void;
    onForward?: (msgs: Message[]) => void;
    onTag?: (tag: string) => void;
    /** onLink 点正文里的链接（跳频道 / 开浏览器）。 */
    onLink?: (link: TextLink) => void;
    onOpen: (msg: Message) => void;
    onDelete?: (grp: MessageGroup) => void;
    onReply?: (msg: Message) => void;
}) {
    const msgs = grp.msgs;
    const mediaMsgs = msgs.filter((m) => m.hasMedia && m.media);
    const multi = mediaMsgs.length > 1;
    const primary = msgs[0];
    // 相册的文案通常只挂在其中一条上，取第一条有文字的。
    // 链接的位置是相对「这条文案」算的，所以文案和链接必须取自同一条消息。
    const textMsg = msgs.find((m) => m.text);
    const text = textMsg?.text ?? "";
    const textLinks = textMsg?.links;
    const allSelected =
        mediaMsgs.length > 0 && mediaMsgs.every((m) => sel[m.id]);
    const selectedItems = mediaMsgs.filter((m) => sel[m.id]);
    const totalBytes = mediaMsgs.reduce(
        (sum, m) => sum + (m.media?.size ?? 0),
        0
    );

    const className = [
        "message-item",
        selectedItems.length > 0 ? "selected" : "",
        highlight ? "highlight" : "",
    ]
        .filter(Boolean)
        .join(" ");

    return (
        <div className={className} data-msg-id={primary.id}>
            <label className="message-check">
                <input
                    type="checkbox"
                    checked={allSelected}
                    disabled={mediaMsgs.length === 0}
                    title={
                        multi
                            ? `全选这条消息的 ${mediaMsgs.length} 个文件`
                            : "选中这个文件"
                    }
                    onChange={() => onToggleGroup(msgs)}
                />
            </label>

            <div
                className="message-body"
                onClick={(e) => {
                    // 输入框（自定义文件名）和已选行里的点击不能冒泡成「定位到这条消息」，
                    // 否则在搜索结果里点一下重命名就会把列表刷掉。
                    const el = e.target as HTMLElement;
                    if (
                        el.closest(
                            "input, textarea, .group-selected, .media-rename-row"
                        )
                    ) {
                        return;
                    }
                    onLocate?.(primary);
                }}
                title={hint}
            >
                {hint && <div className="message-hint">{hint}</div>}

                {multi ? (
                    <>
                        <div className="media-grid">
                            {mediaMsgs.map((m) => (
                                <MediaCell
                                    key={m.id}
                                    chatId={chatId}
                                    msg={m}
                                    selected={!!sel[m.id]}
                                    onToggle={onToggleOne}
                                    onDownload={(one) =>
                                        onQuickDownload?.([one])
                                    }
                                    onOpen={onOpen}
                                />
                            ))}
                        </div>
                        <div className="media-grid-meta">
                            {mediaMsgs.length} 个文件 ·{" "}
                            {formatSize(totalBytes)}
                        </div>
                        {text && (
                            <div className="message-text media-caption">
                                {renderText(text, onTag)}
                            </div>
                        )}
                        <LinkRows links={textLinks} onLink={onLink} />
                        {selectedItems.length > 0 && (
                            <div className="group-selected">
                                {selectedItems.map((m) => (
                                    <div className="media-row" key={m.id}>
                                        <span className="media-icon">
                                            {extIcon(m.media!.ext)}
                                        </span>
                                        <div className="media-info">
                                            <div className="media-name">
                                                {m.media!.name}
                                            </div>
                                            <div className="media-meta">
                                                {mediaMeta(m.media)}
                                            </div>
                                        </div>
                                        <input
                                            className="input input-rename"
                                            placeholder="自定义文件名（可留空）"
                                            value={sel[m.id]?.customName ?? ""}
                                            onChange={(e) =>
                                                onRename(m.id, e.target.value)
                                            }
                                        />
                                    </div>
                                ))}
                            </div>
                        )}
                    </>
                ) : (
                    <>
                        {mediaMsgs.length === 1 &&
                            isVisual(mediaMsgs[0].media!) && (
                                <button
                                    className="media-single"
                                    style={{
                                        aspectRatio: String(
                                            cellRatio(mediaMsgs[0].media!)
                                        ),
                                    }}
                                    title={`${mediaMsgs[0].media!.name}\n${mediaMeta(
                                        mediaMsgs[0].media
                                    )}`}
                                    onClick={() => onOpen(mediaMsgs[0])}
                                >
                                    <MediaPreview
                                        chatId={chatId}
                                        msg={mediaMsgs[0]}
                                    />
                                    {isVideoExt(mediaMsgs[0].media!.ext) && (
                                        <span className="thumb-play">▶</span>
                                    )}
                                    <span className="media-overlay">
                                        <span className="media-overlay-name">
                                            {mediaMsgs[0].media!.name}
                                        </span>
                                        <span className="media-overlay-meta">
                                            {mediaMeta(mediaMsgs[0].media)}
                                        </span>
                                    </span>
                                </button>
                            )}

                        {mediaMsgs.length === 1 && !isVisual(mediaMsgs[0].media!) && (
                            <div className="media-row">
                                <span className="media-icon">
                                    {extIcon(mediaMsgs[0].media!.ext)}
                                </span>
                                <div className="media-info">
                                    <div className="media-name">
                                        {mediaMsgs[0].media!.name}
                                    </div>
                                    <div className="media-meta">
                                        {mediaMeta(mediaMsgs[0].media)}
                                    </div>
                                </div>

                                {sel[mediaMsgs[0].id] && (
                                    <input
                                        className="input input-rename"
                                        placeholder="自定义文件名（可留空）"
                                        value={
                                            sel[mediaMsgs[0].id].customName
                                        }
                                        onChange={(e) =>
                                            onRename(
                                                mediaMsgs[0].id,
                                                e.target.value
                                            )
                                        }
                                    />
                                )}
                            </div>
                        )}

                        {/* 文案跟在媒体后面：Telegram 的说明文字永远在媒体下方，
                            放到上面会让人以为「文字」和「文件」是两条消息。 */}
                        {text && (
                            <div className="message-text media-caption">
                                {renderText(text, onTag)}
                            </div>
                        )}
                        <LinkRows links={textLinks} onLink={onLink} />

                        {mediaMsgs.length === 1 &&
                            isVisual(mediaMsgs[0].media!) &&
                            sel[mediaMsgs[0].id] && (
                                <div className="media-rename-row">
                                    <input
                                        className="input input-rename"
                                        placeholder="自定义文件名（可留空，默认用原名）"
                                        value={
                                            sel[mediaMsgs[0].id].customName
                                        }
                                        onChange={(e) =>
                                            onRename(
                                                mediaMsgs[0].id,
                                                e.target.value
                                            )
                                        }
                                    />
                                </div>
                            )}
                    </>
                )}
            </div>

            <div className="message-side">
                <div className="message-time">{formatTime(primary.date)}</div>
                <div className="message-actions">
                    {mediaMsgs.length > 0 && (
                        <button
                            className="btn btn-ghost btn-xs"
                            disabled={downloading}
                            title={
                                multi
                                    ? `下载这条消息的全部 ${mediaMsgs.length} 个文件`
                                    : "直接下到当前下载目录"
                            }
                            onClick={() => onQuickDownload?.(mediaMsgs)}
                        >
                            {downloading ? "…" : multi ? "全部下载" : "下载"}
                        </button>
                    )}
                    {mediaMsgs.length === 1 && onSaveAs && (
                        <button
                            className="btn btn-ghost btn-xs"
                            title="弹系统窗口挑目录和文件名再下载"
                            onClick={() => onSaveAs(mediaMsgs[0])}
                        >
                            另存为
                        </button>
                    )}
                    {mediaMsgs.length > 0 && (
                        <button
                            className="btn btn-ghost btn-xs"
                            title={
                                multi
                                    ? `转发这条消息的全部 ${mediaMsgs.length} 个文件`
                                    : "转发这条消息"
                            }
                            onClick={() => onForward?.(mediaMsgs)}
                        >
                            转发
                        </button>
                    )}
                    <button
                        className="btn btn-ghost btn-xs"
                        title="回复这条消息"
                        onClick={() => onReply?.(primary)}
                    >
                        回复
                    </button>
                    <button
                        className="btn btn-ghost btn-xs btn-danger-text msg-action-danger"
                        title="删除这条消息（会先弹确认）"
                        onClick={() => onDelete?.(grp)}
                    >
                        删除
                    </button>
                </div>
            </div>
        </div>
    );
}

export function MessagePage({
    chat,
    defaultDir,
    initialMessageId = 0,
    jumpNonce = 0,
    seedKeyword = "",
    onStartDownload,
    onStartChat,
    onOpenChat,
    onAnchor,
    canGoBack = false,
    onBack,
    active = true,
}: {
    chat: Chat;
    /** defaultDir 来自设置页的默认下载目录。 */
    defaultDir: string;
    /** initialMessageId 从搜索结果跳进来时要定位的消息。 */
    initialMessageId?: number;
    /** jumpNonce 每次点击左侧搜索结果都 +1：连点同一条消息也能重新定位。 */
    jumpNonce?: number;
    /** seedKeyword 从左侧全局搜索点频道时带进来的关键词，频道内直接按它搜。 */
    seedKeyword?: string;
    onStartDownload: (dir: string, items: ItemSpec[]) => Promise<void>;
    onStartChat: (chatName: string, dir: string, kind: string, limit: number) => Promise<void>;
    /** onOpenChat 点消息里的 Telegram 链接时，切到目标会话并定位到消息。 */
    onOpenChat?: (chat: Chat, messageId: number) => void;
    /** onAnchor 滚动时把「正在看的那条」报给上层，返回上一个会话时用来回原位。 */
    onAnchor?: (messageId: number) => void;
    /** active 当前这个会话页是否正在显示（隐藏的标签页不再轮询）。 */
    active?: boolean;
    /** canGoBack 返回栈里还有没有上一个会话（决定左上角「返回」显不显示）。 */
    canGoBack?: boolean;
    onBack?: () => void;
}) {
    const [messages, setMessages] = useState<Message[]>([]);
    const [offsetId, setOffsetId] = useState(0);
    const [hasMore, setHasMore] = useState(true);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState("");
    // filter 同时决定列表显示哪些消息和「整会话下载」的类型：
    // all=全部消息（默认）、media=全部媒体、document=视频/文件、photo=图片。
    const [filter, setFilter] = useState("all");
    const onlyMedia = filter !== "all";
    // 整会话下载只认 all / document / photo，「全部媒体」等价于 all。
    const batchKind = filter === "media" ? "all" : filter;
    const [selection, setSelection] = useState<Record<number, Selection>>({});
    const [dir, setDir] = useState(defaultDir);
    const [starting, setStarting] = useState(false);
    const [bulkLoading, setBulkLoading] = useState(false);
    // limit 0 = 全部；100 / 500 = 只取最近若干条
    const [bulkLimit, setBulkLimit] = useState(0);
    const [preview, setPreview] = useState<BatchPreview | null>(null);
    // 当前高亮（从搜索结果跳转过来）的消息 ID。
    const [highlightId, setHighlightId] = useState(0);
    // 每点一次搜索结果都 +1：同一条消息再点也要重新滚到视野里。
    const [scrollTick, setScrollTick] = useState(0);

    // 单条下载 / 转发：quickKey 是正在提交的那一行，forwardMsgs 是转发弹窗里的消息（相册可能多条）。
    const [quickKey, setQuickKey] = useState("");
    const [forwardMsgs, setForwardMsgs] = useState<Message[]>([]);
    const [forwardTo, setForwardTo] = useState("");
    const [forwardMode, setForwardMode] = useState("forward");
    const [forwarding, setForwarding] = useState(false);
    const [note, setNote] = useState("");
    // viewer 是全屏预览：msgs 是同一行（相册）里的媒体，index 是当前看的那条。
    const [viewer, setViewer] = useState<{
        msgs: Message[];
        index: number;
    } | null>(null);
    // 单文件下载默认直接落到当前下载目录（不弹系统窗口），想要系统窗口用行内「另存为」。
    const listRef = useRef<HTMLDivElement | null>(null);
    const footRef = useRef<HTMLTextAreaElement | null>(null);
    // 返回栈用的「正在看哪条」：滚动时按时间节流上报，避免每帧都往上抛。
    const lastAnchor = useRef({at: 0, id: 0});

    // 搜索状态：keyword 是输入框，activeKeyword 是已提交的查询；
    // activeKeyword 非空即进入「搜索结果」模式。
    const [keyword, setKeyword] = useState("");
    const [activeKeyword, setActiveKeyword] = useState("");
    const [hits, setHits] = useState<SearchHit[]>([]);
    const [searchOffset, setSearchOffset] = useState(0);
    const [searchHasMore, setSearchHasMore] = useState(false);
    const [searchScanned, setSearchScanned] = useState(0);
    const [searchTotal, setSearchTotal] = useState(0);
    const [searchLoading, setSearchLoading] = useState(false);

    // 发送：每个会话一份草稿（存 localStorage），切换会话时互不影响。
    const [draft, setDraft] = useState(() => readDraft(chat.id));
    const [sending, setSending] = useState(false);
    const [replyTo, setReplyTo] = useState<Message | null>(null);
    const [confirmDelete, setConfirmDelete] = useState<MessageGroup | null>(null);
    const [deleting, setDeleting] = useState(false);
    // 订阅：开着就定时拉最新消息（每 15 秒）。
    const [subscribed, setSubscribed] = useState(() =>
        readSubscription(chat.id)
    );
    const [unread, setUnread] = useState(0);

    // 列表请求用序号区分先后：后发起的请求赢，先回来的旧结果直接丢掉。
    // 之前用「正在请求就直接 return」，从搜索结果点进来的定位请求会被
    // 上一次翻页请求吞掉，表现就是「点了右边不动」。
    const loadSeq = useRef(0);
    const searchBusy = useRef(false);
    // skipMediaReload 用于「程序自己改范围」时跳过重载（定位消息用）。
    const skipMediaReload = useRef(false);

    // 订阅轮询要用到最新消息列表，用 ref 避免把 messages 塞进 effect 依赖里反复重建定时器。
    const messagesRef = useRef<Message[]>([]);
    useEffect(() => {
        messagesRef.current = messages;
    }, [messages]);

    // 切会话：清空上一会话的草稿视图、回复目标、未读计数与待确认删除。
    useEffect(() => {
        setDraft(readDraft(chat.id));
        setSubscribed(readSubscription(chat.id));
        setReplyTo(null);
        setUnread(0);
        setConfirmDelete(null);
    }, [chat.id]);

    const searching = activeKeyword !== "";

    const load = async (
        nextOffset: number,
        append: boolean,
        anchorId = 0,
        listKind = filter
    ) => {
        const seq = ++loadSeq.current;
        setLoading(true);
        setError("");
        try {
            const page = await chats.messages(
                chat.id,
                nextOffset,
                PAGE_SIZE,
                listKind,
                anchorId
            );
            // 期间又发起了新的请求（换会话、点另一条命中），这次的结果已经过期。
            if (seq !== loadSeq.current) {
                return;
            }
            const list = page?.messages ?? [];
            setMessages((prev) => {
                // 按消息 ID 去重 + 倒序：翻页边界上偶尔会重复下发同一条，
                // 重复会让相册成员错位（同一条消息被拆成两块）。
                const merged = append ? [...prev, ...list] : list;
                const byId = new Map<number, Message>();
                for (const m of merged) {
                    byId.set(m.id, m);
                }
                return [...byId.values()].sort((a, b) => b.id - a.id);
            });
            setOffsetId(page?.oldestId ?? 0);
            setHasMore(page?.hasMore ?? false);
            if (anchorId > 0) {
                setHighlightId(anchorId);
            }
        } catch (err) {
            if (seq === loadSeq.current) {
                setError(errorMessage(err));
            }
        } finally {
            if (seq === loadSeq.current) {
                setLoading(false);
            }
        }
    };

    const runSearch = async (
        query: string,
        offset: number,
        append: boolean,
        attempt = 0
    ) => {
        if (searchBusy.current) {
            // 连续输入时上一个请求还没回来，稍后重试，避免结果被丢掉。
            if (!append && attempt < 6) {
                setTimeout(() => runSearch(query, offset, append, attempt + 1), 200);
            }
            return;
        }
        searchBusy.current = true;
        setSearchLoading(true);
        setError("");
        try {
            // 范围交给后端（服务端过滤器），前端不再二次过滤，
            // 否则「图片 / 视频文件」会被前端再筛一遍，看着比官方客户端少。
            const page = await chats.search(
                chat.id,
                query,
                filter,
                PAGE_SIZE,
                offset
            );
            const list = page?.hits ?? [];
            setHits((prev) => {
                // 同一条消息可能因相册补全、翻页边界被重复下发，
                // 重复会让相册整组被展开两次，看起来就是「消息乱了」。
                const merged = append ? [...prev, ...list] : list;
                const byId = new Map<number, SearchHit>();
                for (const h of merged) {
                    if (!byId.has(h.message.id)) {
                        byId.set(h.message.id, h);
                    }
                }
                return [...byId.values()];
            });
            setSearchOffset(page?.oldestId ?? 0);
            setSearchHasMore(page?.hasMore ?? false);
            setSearchScanned((prev) =>
                append ? prev + (page?.scanned ?? 0) : (page?.scanned ?? 0)
            );
            setSearchTotal(page?.total ?? 0);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            searchBusy.current = false;
            setSearchLoading(false);
        }
    };

    // 换会话才清列表；同一个会话里点别的命中不清，避免每点一次都白屏重拉。
    const lastChatId = useRef(chat.id);
    useEffect(() => {
        const chatChanged = lastChatId.current !== chat.id;
        lastChatId.current = chat.id;
        setSelection({});
        setKeyword("");
        setActiveKeyword("");
        setHits([]);
        setSearchHasMore(false);
        setSearchScanned(0);
        setHighlightId(0);
        if (chatChanged) {
            setMessages([]);
            setOffsetId(0);
            if (listRef.current) {
                listRef.current.scrollTop = 0;
            }
        }
        // 从左侧全局搜索点进来的会话：右栏直接用同一关键词在频道内搜，
        // 结果就是刚才那批命中的消息，不用再手动输一遍。
        if (seedKeyword) {
            setKeyword(seedKeyword);
            setActiveKeyword(seedKeyword);
            setSearchOffset(0);
            runSearch(seedKeyword, 0, false);
            return;
        }
        if (initialMessageId > 0) {
            // 这条消息已经在列表里了：直接滚动 + 高亮，不再发请求重新加载。
            // 之前每点一次都从锚点重新取一页，列表整个刷一遍，看着就是「刷新」。
            if (
                !chatChanged &&
                messagesRef.current.some((m) => m.id === initialMessageId)
            ) {
                setHighlightId(initialMessageId);
                setScrollTick((n) => n + 1);
                return;
            }
            // 没加载过：以它为锚点取一页（相册同组会一起带回来），取回来再滚过去。
            if (onlyMedia) {
                skipMediaReload.current = true;
                setFilter("all");
                load(0, false, initialMessageId, "all");
                return;
            }
            load(0, false, initialMessageId);
            return;
        }
        load(0, false, 0);
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [chat.id, initialMessageId, jumpNonce, seedKeyword]);

    // 下拉筛选变化时重载列表；正在搜索就保留关键词重搜一次首页。
    // 首次挂载由上面的 effect 负责，这里跳过，避免重复请求。
    const firstMediaRun = useRef(true);
    useEffect(() => {
        if (firstMediaRun.current) {
            firstMediaRun.current = false;
            return;
        }
        if (skipMediaReload.current) {
            skipMediaReload.current = false;
            return;
        }
        if (activeKeyword) {
            setHits([]);
            setSearchOffset(0);
            setSearchHasMore(false);
            runSearch(activeKeyword, 0, false);
            return;
        }
        setMessages([]);
        setOffsetId(0);
        load(0, false);
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [filter]);

    // 高亮 3 秒后自动淡出。
    useEffect(() => {
        if (!highlightId) {
            return;
        }
        const timer = setTimeout(() => setHighlightId(0), 3000);
        return () => clearTimeout(timer);
    }, [highlightId]);

    // 定位到的那条消息要滚进视野：锚点前面还会带几条更新的消息（相册同组），
    // 不滚的话命中行落在一屏之外，用户看到的就是「点进来没定位」。
    useEffect(() => {
        if (!highlightId || searching) {
            return;
        }
        const box = listRef.current;
        if (!box) {
            return;
        }
        const el = box.querySelector<HTMLElement>(".message-item.highlight");
        if (!el) {
            return;
        }
        // 用相对位移手算，避免 scrollIntoView 把外层页面也一起滚。
        const delta =
            el.getBoundingClientRect().top - box.getBoundingClientRect().top;
        box.scrollTop = Math.max(
            0,
            box.scrollTop + delta - Math.round(box.clientHeight / 4)
        );
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [highlightId, messages, scrollTick]);

    const submitSearch = () => {
        const q = keyword.trim();
        if (!q) {
            return;
        }
        setActiveKeyword(q);
        setHits([]);
        setSearchOffset(0);
        setSearchHasMore(false);
        setSearchScanned(0);
        runSearch(q, 0, false);
    };

    /** searchTag 点标签时立刻搜（不等输入防抖），并回到结果顶部。 */
    const searchTag = (tag: string) => {
        const q = tag.trim();
        if (!q) {
            return;
        }
        setKeyword(q);
        setActiveKeyword(q);
        setHits([]);
        setSearchOffset(0);
        setSearchHasMore(false);
        setSearchScanned(0);
        runSearch(q, 0, false);
        if (listRef.current) {
            listRef.current.scrollTop = 0;
        }
    };

    /** openMsgLink 点正文里的链接：Telegram 链接跳到对应频道（带消息 ID 就定位那条），
     * 普通网页交给系统浏览器；打不开时（没加入频道 / 用户名失效）用提示条说清楚。 */
    const openMsgLink = async (link: TextLink) => {
        if (link.kind === "invite") {
            // 邀请链接没法用用户名解析，只能先把链接给浏览器，让人在 Telegram 里加入。
            setNote(
                "这是频道邀请链接：先在 Telegram 里加入该频道，之后点它就能跳过去"
            );
            try {
                await dialogs.openUrl(link.url);
            } catch {
                // 提示已经给过了，这里不再覆盖。
            }
            return;
        }
        if (link.kind !== "tg") {
            try {
                await dialogs.openUrl(link.url);
            } catch (err) {
                setNote(errorMessage(err));
            }
            return;
        }
        setNote(`正在打开 ${link.url} …`);
        try {
            const target = await chats.openLink(link.url);
            if (onOpenChat) {
                onOpenChat(target.chat, target.messageId);
            }
            setNote(
                target.messageId > 0
                    ? `已跳到「${target.chat.title}」第 ${target.messageId} 条`
                    : `已跳到「${target.chat.title}」`
            );
        } catch (err) {
            setNote(`打不开这个链接：${errorMessage(err)}`);
        }
    };

    /** reportAnchor 把当前列表顶上那条消息报给上层：返回上一个会话时靠它回到原位。
     * 抬手指的是「正在看的那条」，不是最后一次跳转的那条。 */
    const reportAnchor = (el: HTMLDivElement) => {
        if (!onAnchor) {
            return;
        }
        const now = Date.now();
        if (now - lastAnchor.current.at < 600) {
            return;
        }
        const slate = el.getBoundingClientRect().top;
        const rows = el.querySelectorAll<HTMLElement>(".message-item[data-msg-id]");
        for (const row of rows) {
            if (row.getBoundingClientRect().bottom > slate + 8) {
                const id = Number(row.dataset.msgId);
                if (id > 0 && id !== lastAnchor.current.id) {
                    lastAnchor.current = {at: now, id};
                    onAnchor(id);
                }
                break;
            }
        }
    };

    // 输入即搜：停顿 350ms 就查一次，清空输入回到历史列表。
    useEffect(() => {
        const q = keyword.trim();
        const timer = setTimeout(() => {
            if (!q) {
                if (activeKeyword) {
                    setActiveKeyword("");
                    setHits([]);
                    setSearchHasMore(false);
                    if (messages.length === 0) {
                        setOffsetId(0);
                        load(0, false);
                    }
                }
                return;
            }
            if (q === activeKeyword) {
                return;
            }
            submitSearch();
        }, 350);
        return () => clearTimeout(timer);
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [keyword]);

    const exitSearch = () => {
        setKeyword("");
        setActiveKeyword("");
        setHits([]);
        setSearchHasMore(false);
        // 退出搜索要回到历史消息。之前只清了关键词：如果这次会话是从搜索命中点进来的
        // （或消息还没加载过），列表本来就是空的，退出后就只剩「没有消息」。
        if (messagesRef.current.length === 0) {
            setOffsetId(0);
            load(0, false, 0, filter);
        }
    };

    /** locate 从搜索结果跳回历史列表，并以该消息为起点。 */
    const locate = (msg: Message) => {
        setSelection({});
        setMessages([]);
        exitSearch();
        // 纯文本消息在「全部媒体」下会被过滤，切到「全部消息」才能看到它。
        if (!msg.hasMedia && onlyMedia) {
            skipMediaReload.current = true;
            setFilter("all");
            load(0, false, msg.id, "all");
            return;
        }
        load(0, false, msg.id);
    };

    const onListScroll = (e: React.UIEvent<HTMLDivElement>) => {
        reportAnchor(e.currentTarget);
        if (!isNearBottom(e.currentTarget)) {
            return;
        }
        if (searching) {
            if (searchHasMore && !searchLoading) {
                runSearch(activeKeyword, searchOffset, true);
            }
            return;
        }
        if (hasMore && !loading) {
            load(offsetId, true);
        }
    };

    const selected = useMemo(() => Object.values(selection), [selection]);

    // 相册（同一 groupedId 的连续消息）合成一行显示。
    // 搜索命中落在相册里时，后端把同组其它媒体放在 hit.album，这里按相册展开。
    const hitMsgs = useMemo(() => {
        const out: Message[] = [];
        const seenId = new Set<number>();
        const seenGroup = new Set<number>();
        for (const hit of hits) {
            const album = hit.album ?? [];
            const gid = hit.message.groupedId;
            // 同一个相册只需要展开一次：命中的可能是相册里任意一张，
            // 每条都展开会让整组重复出现好几遍。
            if (gid && seenGroup.has(gid)) {
                continue;
            }
            const batch = album.length > 1 ? album : [hit.message];
            if (gid) {
                seenGroup.add(gid);
            }
            for (const m of batch) {
                if (seenId.has(m.id)) {
                    continue;
                }
                seenId.add(m.id);
                out.push(m);
            }
        }
        return out;
    }, [hits]);

    const sourceMsgs = useMemo(
        () => (searching ? hitMsgs : messages),
        [hitMsgs, messages, searching]
    );
    const groups = useMemo(() => groupMessages(sourceMsgs), [sourceMsgs]);

    /** openMedia 打开大图/播放器：把同一条消息里的媒体都带上，方便左右切换。 */
    const openMedia = (msg: Message) => {
        const grp = groups.find((g) => g.msgs.some((m) => m.id === msg.id));
        const mediaMsgs = (grp?.msgs ?? [msg]).filter(
            (m) => m.hasMedia && m.media
        );
        const index = Math.max(
            0,
            mediaMsgs.findIndex((m) => m.id === msg.id)
        );
        setViewer({msgs: mediaMsgs.length > 0 ? mediaMsgs : [msg], index});
    };

    const closeViewer = () => {
        setViewer(null);
        void player.stop();
    };

    // 当前页里所有含媒体的消息，用于「本页全选」。
    const pageMediaIds = useMemo(() => {
        const source = searching ? hitMsgs : messages;
        return source.filter((m) => m.hasMedia && m.media).map((m) => m.id);
    }, [messages, hitMsgs, searching]);

    const allPageSelected =
        pageMediaIds.length > 0 && pageMediaIds.every((id) => selection[id]);

    // 本页全选：选中是「可逆动作」，但这里一次能选中一整个频道的本页文件，
    // 误点一下等于批量入队，所以先弹确认、写清影响多少个文件。
    const [confirmSelectAll, setConfirmSelectAll] = useState(false);

    const selectAllPage = () => {
        setSelection((prev) => {
            const next = {...prev};
            const source = searching ? hitMsgs : messages;
            source.forEach((msg) => {
                if (!msg.hasMedia || !msg.media || next[msg.id]) {
                    return;
                }
                next[msg.id] = {
                    messageId: msg.id,
                    originalName: msg.media.name,
                    customName: "",
                    caption: msg.text ?? "",
                };
            });
            return next;
        });
    };

    const toggleAllPage = () => {
        if (allPageSelected) {
            setSelection((prev) => {
                const next = {...prev};
                pageMediaIds.forEach((id) => delete next[id]);
                return next;
            });
            return;
        }
        setConfirmSelectAll(true);
    };

    // 本页待选文件的总体积，确认框里一起报出来。
    const pageMediaBytes = useMemo(() => {
        const source = searching ? hitMsgs : messages;
        return source.reduce(
            (sum, m) => (m.hasMedia && m.media ? sum + (m.media.size || 0) : sum),
            0
        );
    }, [messages, hitMsgs, searching]);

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
                    caption: msg.text ?? "",
                };
            }
            return next;
        });
    };

    /** toggleGroup 勾选/取消整行：一整条消息里的所有媒体一次选中。 */
    const toggleGroup = (msgs: Message[]) => {
        const mediaMsgs = msgs.filter((m) => m.hasMedia && m.media);
        if (mediaMsgs.length === 0) {
            return;
        }
        const allIn = mediaMsgs.every((m) => selection[m.id]);
        setSelection((prev) => {
            const next = {...prev};
            mediaMsgs.forEach((msg) => {
                if (allIn) {
                    delete next[msg.id];
                    return;
                }
                if (!next[msg.id]) {
                    next[msg.id] = {
                        messageId: msg.id,
                        originalName: msg.media!.name,
                        customName: "",
                        caption: msg.text ?? "",
                    };
                }
            });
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

    /** withExt 给自定义文件名补上扩展名：用户只打「测试」也能落成 测试.mp4。 */
    const withExt = (name: string, ext: string) => {
        const trimmed = name.trim();
        if (!trimmed || !ext) {
            return trimmed;
        }
        return /\.[A-Za-z0-9]{1,8}$/.test(trimmed)
            ? trimmed
            : `${trimmed}.${ext}`;
    };

    /** saveOne 下载单个文件。
     *
     *  默认直接落到当前「下载目录」，用列表里显示的名字（改过就用改过的），
     *  不再每次都弹系统「另存为」——单条下载、只勾一个文件、播放器里点下载
     *  走的都是这一条，之前每点一次都要在文件管理器里点两下才能开始下。
     *  askPath 为 true 时才弹系统另存为（行内「另存为…」用）。 */
    const saveOne = async (msg: Message, customName = "", askPath = false) => {
        const media = msg.media;
        if (!media) {
            return;
        }
        setError("");
        setQuickKey(String(msg.id));
        try {
            const preferred =
                withExt(customName, media.ext) || media.name;
            if (!askPath) {
                const targetDir = dir || defaultDir;
                if (!targetDir) {
                    setError("请先选择下载目录");
                    return;
                }
                await onStartDownload(targetDir, [
                    {
                        chatId: chat.id,
                        chatName: chat.title,
                        messageId: msg.id,
                        originalName: media.name,
                        customName:
                            preferred && preferred !== media.name
                                ? preferred
                                : "",
                        caption: msg.text ?? "",
                    } as ItemSpec,
                ]);
                setNote(`已加入下载队列：${preferred}`);
                setSelection({});
                return;
            }
            const target = await dialogs.saveFile(
                "保存文件",
                dir || defaultDir,
                preferred
            );
            if (!target) {
                return; // 用户取消
            }
            const sep = target.includes("\\") ? "\\" : "/";
            const at = target.lastIndexOf(sep);
            const folder = at > 0 ? target.slice(0, at) : dir || defaultDir;
            const fileName = at >= 0 ? target.slice(at + 1) : target;
            await onStartDownload(folder, [
                {
                    chatId: chat.id,
                    chatName: chat.title,
                    messageId: msg.id,
                    originalName: media.name,
                    customName: "",
                    caption: msg.text ?? "",
                    targetPath: target,
                } as ItemSpec,
            ]);
            setNote(`已加入下载队列：${fileName}`);
            setSelection({});
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setQuickKey("");
        }
    };

    const start = async () => {
        if (selected.length === 0) {
            setError("请至少选择一个文件");
            return;
        }
        // 勾了一个也走批量这条路：直接落到当前目录，不弹系统另存为。
        const targetDir = dir || defaultDir;
        if (!targetDir) {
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
                caption: s.caption,
            }));
            await onStartDownload(targetDir, items);
            setSelection({});
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setStarting(false);
        }
    };

    /** quickDownload 只下这一行的内容（单条或整个相册），不用先勾选再点右下角。
     *  单个文件：直接落到当前下载目录；多个文件（相册）：同样目录 + 原始文件名。 */
    const quickDownload = async (msgs: Message[]) => {
        const items = msgs.filter((m) => m.media);
        if (items.length === 0) {
            return;
        }
        if (items.length === 1) {
            await saveOne(items[0], selection[items[0].id]?.customName ?? "");
            return;
        }
        const targetDir = dir || defaultDir;
        if (!targetDir) {
            setError("请先选择下载目录");
            return;
        }
        setQuickKey(String(msgs[0].id));
        setError("");
        try {
            await onStartDownload(
                targetDir,
                items.map((m) => ({
                    chatId: chat.id,
                    chatName: chat.title,
                    messageId: m.id,
                    originalName: m.media!.name,
                    customName: selection[m.id]?.customName ?? "",
                    caption: m.text ?? "",
                }))
            );
            setNote(`已加入下载队列：${items.length} 个文件`);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setQuickKey("");
        }
    };

    /** submitForward 把弹窗里选中的那条（或整个相册）转出去（留空 = 收藏夹）。 */
    const submitForward = async () => {
        if (forwardMsgs.length === 0) {
            return;
        }
        const target = forwardTo.trim();
        setForwarding(true);
        setError("");
        try {
            const result = await send.forward({
                from: forwardMsgs.map((m) => ({
                    chatId: chat.id,
                    messageId: m.id,
                })),
                toRef: target,
                mode: forwardMode,
                silent: false,
                dryRun: false,
                topic: 0,
            });
            if (result.failed > 0) {
                setError(`转发失败：${result.errors?.[0] ?? "未知原因"}`);
                return;
            }
            setNote(target ? `已转发到 ${target}` : "已转发到收藏夹");
            setForwardMsgs([]);
            setForwardTo("");
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setForwarding(false);
        }
    };

    // 操作提示 4 秒后自动消失。
    useEffect(() => {
        if (!note) {
            return;
        }
        const timer = setTimeout(() => setNote(""), 4000);
        return () => clearTimeout(timer);
    }, [note]);

    /** previewChat 先统计规模，确认后才真正入队。 */
    const previewChat = async (nextLimit = bulkLimit) => {
        if (!(defaultDir || dir)) {
            setError("请先在设置里指定默认下载目录");
            return;
        }
        setBulkLoading(true);
        setError("");
        try {
            const result = await batch.preview(chat.id, batchKind, nextLimit);
            setPreview(result);
        } catch (err) {
            setError(errorMessage(err));
            setPreview(null);
        } finally {
            setBulkLoading(false);
        }
    };

    const changeBulkLimit = (value: number) => {
        setBulkLimit(value);
        if (preview) {
            previewChat(value);
        }
    };

    /** confirmBatch 按预览结果真正入队。 */
    const confirmBatch = async () => {
        // 整会话批量下载：目录固定用默认目录，文件名保持原始名。
        const targetDir = defaultDir || dir;
        if (!targetDir) {
            setError("请先在设置里指定默认下载目录");
            return;
        }
        setBulkLoading(true);
        setError("");
        try {
            await onStartChat(chat.title, targetDir, batchKind, bulkLimit);
            setPreview(null);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setBulkLoading(false);
        }
    };

    /** sendText 发送输入框里的内容；成功后刷新最新一页。 */
    const sendText = async () => {
        const text = draft.trim();
        if (!text || sending) {
            return;
        }
        setSending(true);
        setError("");
        try {
            await send.text({
                chatId: chat.id,
                text,
                replyTo: replyTo?.id ?? 0,
                topic: 0,
            });
            setDraft("");
            writeDraft(chat.id, "");
            setReplyTo(null);
            setNote("已发送");
            if (!searching) {
                await load(0, false);
                if (listRef.current) {
                    listRef.current.scrollTop = 0;
                }
            }
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setSending(false);
        }
    };

    /** deleteGroup 删除整条消息（相册一次删干净）。 */
    const deleteGroup = async (grp: MessageGroup) => {
        const ids = grp.msgs.map((m) => m.id);
        setDeleting(true);
        setError("");
        try {
            await send.remove({
                chatId: chat.id,
                messageIds: ids,
                revoke: true,
            });
            setMessages((prev) => prev.filter((m) => !ids.includes(m.id)));
            setHits((prev) => prev.filter((h) => !ids.includes(h.message.id)));
            setSelection((prev) => {
                const next = {...prev};
                ids.forEach((id) => delete next[id]);
                return next;
            });
            setConfirmDelete(null);
            setNote(ids.length > 1 ? `已删除 ${ids.length} 条消息` : "已删除");
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setDeleting(false);
        }
    };

    /** toggleSubscribe 打开后每 15 秒拉一次最新消息，新消息插到顶部。 */
    const toggleSubscribe = () => {
        const next = !subscribed;
        setSubscribed(next);
        writeSubscription(chat.id, next);
        setNote(next ? "已订阅，新消息会自动出现" : "已取消订阅");
    };

    useEffect(() => {
        // 隐藏的标签页不轮询：会话开着但没在看时没必要一直拉。
        if (!subscribed || !active) {
            return;
        }
        let stopped = false;
        const tick = async () => {
            if (stopped || searching || sending) {
                return;
            }
            try {
                const page = await chats.messages(chat.id, 0, PAGE_SIZE, filter, 0);
                const list = page?.messages ?? [];
                const newest = messagesRef.current[0]?.id ?? 0;
                const fresh = newest ? list.filter((m) => m.id > newest) : [];
                if (fresh.length > 0) {
                    setMessages((prev) => [...fresh, ...prev]);
                    setUnread((prev) => prev + fresh.length);
                }
            } catch {
                // 轮询失败不打扰用户，下一轮再试。
            }
        };
        const timer = setInterval(tick, 15000);
        return () => {
            stopped = true;
            clearInterval(timer);
        };
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [subscribed, active, chat.id, filter, searching, sending]);

    const footerText = searching
        ? searchHasMore
            ? "滚动到底部自动加载更多结果…"
            : hits.length > 0
              ? "没有更多结果"
              : ""
        : hasMore
          ? "滚动到底部自动加载更多消息…"
          : messages.length > 0
            ? "已经到底了"
            : "";

    return (
        <div className="page message-page">
            <div className="page-header chat-header">
                {canGoBack && (
                    <button
                        className="btn-back"
                        title="返回上一个会话（Alt+←）"
                        onClick={onBack}
                    >
                        <span className="btn-back-arrow">←</span>
                        返回
                    </button>
                )}
                <div className="header-title">
                    <ChatAvatar chat={chat} size={34} />
                    <h2 title={chat.title}>{chat.title}</h2>
                    {chat.username && (
                        <span className="muted">@{chat.username}</span>
                    )}
                    <span className="chat-type-badge" title="会话类型">
                        {chatTypeLabel(chat)}
                    </span>
                </div>
                <div className="batch-controls">
                    <button
                        className={
                            subscribed
                                ? "btn btn-primary btn-sm"
                                : "btn btn-ghost btn-sm"
                        }
                        title={
                            subscribed
                                ? "已订阅：每 15 秒自动拉取新消息"
                                : "订阅这个会话，有新消息自动显示"
                        }
                        onClick={toggleSubscribe}
                    >
                        {subscribed ? "已订阅" : "订阅"}
                        {unread > 0 ? ` ${unread}` : ""}
                    </button>
                    <select
                        className="input input-sm"
                        value={filter}
                        onChange={(e) => setFilter(e.target.value)}
                        title="列表显示范围，同时决定「整会话下载」的类型"
                    >
                        <option value="all">全部消息</option>
                        <option value="media">全部媒体</option>
                        <option value="document">视频 / 文件</option>
                        <option value="photo">图片</option>
                    </select>
                    <button
                        className="btn btn-ghost"
                        disabled={bulkLoading || !(defaultDir || dir)}
                        title={
                            defaultDir || dir
                                ? `统计本会话媒体后批量下载到 ${defaultDir || dir}`
                                : "请先在设置里指定默认下载目录"
                        }
                        onClick={() => previewChat()}
                    >
                        {bulkLoading ? "统计中…" : "整会话下载"}
                    </button>
                </div>
            </div>

            <div className="search-bar">
                <div className="search-wrap">
                    <input
                        className="input"
                        placeholder="搜索本会话消息（输入即搜）"
                        value={keyword}
                        onChange={(e) => setKeyword(e.target.value)}
                        onKeyDown={(e) => {
                            if (e.key === "Escape") {
                                exitSearch();
                            }
                        }}
                    />
                    {keyword !== "" && (
                        <button
                            className="input-clear"
                            title="清空搜索"
                            onClick={exitSearch}
                        >
                            ×
                        </button>
                    )}
                </div>
                {searching && (
                    <button className="btn btn-ghost" onClick={exitSearch}>
                        退出搜索
                    </button>
                )}
                {searching && (
                    <span className="muted">
                        {searchLoading
                            ? "搜索中…"
                            : `${searchTotal > 0 ? `共 ${searchTotal} 条命中 · ` : ""}已载入 ${hits.length} 条 · 扫描 ${searchScanned} 条`}
                    </span>
                )}
            </div>

            {error && <ErrorAlert text={error} onClose={() => setError("")} />}

            <div className="message-list" onScroll={onListScroll} ref={listRef}>
                {searching
                    ? hits.length === 0 &&
                      !searchLoading && (
                          <div className="empty">
                              {filter !== "all" && searchScanned > 0
                                  ? "没有匹配的媒体消息；把右上角切到「全部消息」可搜文本"
                                  : "没有匹配的消息"}
                          </div>
                      )
                    : messages.length === 0 &&
                      !loading && <div className="empty">没有消息</div>}

                {groups.map((grp) => (
                    <MessageRow
                        key={grp.key}
                        chatId={chat.id}
                        grp={grp}
                        sel={selection}
                        highlight={grp.msgs.some((m) => m.id === highlightId)}
                        hint={searching ? "点击定位到这条消息" : undefined}
                        downloading={quickKey === grp.key}
                        onToggleGroup={toggleGroup}
                        onToggleOne={toggle}
                        onRename={rename}
                        onLocate={searching ? locate : undefined}
                        onQuickDownload={quickDownload}
                        onSaveAs={(msg) =>
                            saveOne(msg, selection[msg.id]?.customName ?? "", true)
                        }
                        onForward={setForwardMsgs}
                        onTag={searchTag}
                        onLink={openMsgLink}
                        onOpen={openMedia}
                        onDelete={(g) => setConfirmDelete(g)}
                        onReply={(m) => {
                            setReplyTo(m);
                            requestAnimationFrame(() =>
                                footRef.current?.focus()
                            );
                        }}
                    />
                ))}

                {footerText && (
                    <div className="list-footer muted">
                        {(searching ? searchLoading : loading)
                            ? "加载中…"
                            : footerText}
                    </div>
                )}
            </div>

            {note && <div className="toast-inline">{note}</div>}

            <div className="composer">
                {replyTo && (
                    <div className="composer-reply">
                        <span className="composer-reply-label">回复</span>
                        <span className="composer-reply-text">
                            {replyTo.text
                                ? replyTo.text.slice(0, 60)
                                : replyTo.media
                                  ? replyTo.media.name
                                  : `消息 ${replyTo.id}`}
                        </span>
                        <button
                            className="input-clear"
                            title="取消回复"
                            onClick={() => setReplyTo(null)}
                        >
                            ×
                        </button>
                    </div>
                )}
                <div className="composer-row">
                    <textarea
                        ref={footRef}
                        className="input composer-input"
                        placeholder="发消息给这个会话（Enter 发送，Shift+Enter 换行）"
                        value={draft}
                        rows={1}
                        onChange={(e) => {
                            setDraft(e.target.value);
                            writeDraft(chat.id, e.target.value);
                        }}
                        onKeyDown={(e) => {
                            if (e.key === "Enter" && !e.shiftKey) {
                                e.preventDefault();
                                void sendText();
                            }
                        }}
                    />
                    <button
                        className="btn btn-primary"
                        disabled={sending || draft.trim() === ""}
                        onClick={() => void sendText()}
                    >
                        {sending ? "发送中…" : "发送"}
                    </button>
                </div>
            </div>

            {confirmSelectAll && (
                <div
                    className="modal-backdrop"
                    onClick={() => setConfirmSelectAll(false)}
                >
                    <div
                        className="modal-card"
                        onClick={(e) => e.stopPropagation()}
                    >
                        <h3>本页全选</h3>
                        <div className="muted modal-sub">
                            将从 {chat.title} 的这一页选中{" "}
                            <strong>{pageMediaIds.length}</strong> 个文件（共{" "}
                            {formatSize(pageMediaBytes)}）。选中只是打勾，还要点
                            「开始下载」才会入队；入队后可随时在任务页暂停或取消。
                        </div>
                        <div className="modal-actions">
                            <button
                                className="btn btn-ghost"
                                onClick={() => setConfirmSelectAll(false)}
                            >
                                取消
                            </button>
                            <button
                                className="btn btn-primary"
                                onClick={() => {
                                    selectAllPage();
                                    setConfirmSelectAll(false);
                                }}
                            >
                                选中这 {pageMediaIds.length} 个
                            </button>
                        </div>
                    </div>
                </div>
            )}

            {confirmDelete && (
                <div
                    className="modal-backdrop"
                    onClick={() => setConfirmDelete(null)}
                >
                    <div
                        className="modal-card"
                        onClick={(e) => e.stopPropagation()}
                    >
                        <h3>删除消息</h3>
                        <div className="muted modal-sub">
                            将从 {chat.title} 删除{" "}
                            {confirmDelete.msgs.length > 1
                                ? `这 ${confirmDelete.msgs.length} 条消息`
                                : `消息 ${confirmDelete.msgs[0].id}`}
                            ，同时删除对方那边的副本，不可恢复。
                        </div>
                        <div className="modal-actions">
                            <button
                                className="btn btn-ghost"
                                onClick={() => setConfirmDelete(null)}
                            >
                                取消
                            </button>
                            <button
                                className="btn btn-danger"
                                disabled={deleting}
                                onClick={() => void deleteGroup(confirmDelete)}
                            >
                                {deleting ? "删除中…" : "删除"}
                            </button>
                        </div>
                    </div>
                </div>
            )}

            {forwardMsgs.length > 0 && (
                <div
                    className="modal-backdrop"
                    onClick={() => setForwardMsgs([])}
                >
                    <div
                        className="modal-card"
                        onClick={(e) => e.stopPropagation()}
                    >
                        <h3>转发消息</h3>
                        <div className="muted modal-sub">
                            {chat.title} ·{" "}
                            {forwardMsgs.length > 1
                                ? `相册 ${forwardMsgs.length} 个文件`
                                : `消息 ${forwardMsgs[0].id}`}
                            {forwardMsgs[0].media
                                ? ` · ${forwardMsgs[0].media.name}`
                                : ""}
                        </div>
                        <label className="form-row">
                            <span>目标会话</span>
                            <input
                                className="input"
                                placeholder="留空 = 收藏夹，或 @用户名 / 会话 ID"
                                value={forwardTo}
                                onChange={(e) => setForwardTo(e.target.value)}
                                autoFocus
                            />
                        </label>
                        <label className="form-row">
                            <span>模式</span>
                            <select
                                className="input"
                                value={forwardMode}
                                onChange={(e) => setForwardMode(e.target.value)}
                            >
                                <option value="forward">转发（保留来源）</option>
                                <option value="copy">复制（不显示来源）</option>
                            </select>
                        </label>
                        <div className="modal-actions">
                            <button
                                className="btn btn-ghost"
                                onClick={() => setForwardMsgs([])}
                            >
                                取消
                            </button>
                            <button
                                className="btn btn-primary"
                                disabled={forwarding}
                                onClick={submitForward}
                            >
                                {forwarding ? "发送中…" : "转发"}
                            </button>
                        </div>
                    </div>
                </div>
            )}

            {preview && (
                <div className="batch-confirm">
                    <span className="batch-summary">
                        将影响 <strong>{preview.count}</strong> 个文件，共{" "}
                        {formatSize(preview.bytes)}（确认后立即入队，可在任务页暂停或取消）
                    </span>
                    <select
                        className="input input-sm"
                        value={bulkLimit}
                        onChange={(e) =>
                            changeBulkLimit(Number(e.target.value))
                        }
                    >
                        <option value={100}>最近 100 个</option>
                        <option value={500}>最近 500 个</option>
                        <option value={0}>全部</option>
                    </select>
                    <button
                        className="btn btn-primary"
                        disabled={bulkLoading || preview.count === 0}
                        onClick={confirmBatch}
                    >
                        {bulkLoading ? "创建中…" : "开始批量下载"}
                    </button>
                    <button
                        className="btn btn-ghost"
                        onClick={() => setPreview(null)}
                    >
                        取消
                    </button>
                </div>
            )}

            {viewer && (
                <MediaViewer
                    chatId={chat.id}
                    msgs={viewer.msgs}
                    index={viewer.index}
                    onIndex={(next) =>
                        setViewer((prev) =>
                            prev ? {...prev, index: next} : prev
                        )
                    }
                    onClose={closeViewer}
                    onDownload={(msg) => quickDownload([msg])}
                />
            )}

            <div className="download-bar">
                <div className="download-bar-left">
                    <span className="selected-count">
                        已选 {selected.length} 个文件
                    </span>
                    <button
                        className="btn btn-ghost btn-sm"
                        disabled={pageMediaIds.length === 0}
                        onClick={toggleAllPage}
                    >
                        {allPageSelected ? "取消本页全选" : "本页全选"}
                    </button>
                    {selected.length > 0 && (
                        <button
                            className="btn btn-ghost btn-sm"
                            onClick={() => setSelection({})}
                        >
                            清空选择
                        </button>
                    )}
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