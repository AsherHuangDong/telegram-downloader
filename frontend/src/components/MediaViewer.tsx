// 通用媒体预览 / 播放浮层：消息页看消息里的媒体、片库看搜索到的媒体都用它。
//
// 地址来自 Go 侧的 PlayerService：本地 HTTP 直传 Telegram 文件，视频走 Range
// 边下边播，图片给原图。所以「预览」不需要先把文件下载到磁盘。
import {useEffect, useRef, useState} from "react";
import {player} from "../api";
import {errorMessage, formatSize} from "../utils";

/** ViewerItem 是要看的一条媒体。片库行、消息行都能映射成这个结构。 */
export interface ViewerItem {
    chatId: number;
    messageId: number;
    /** 文件名，仅用于标题与扩展名兜底。 */
    name: string;
    /** 已知字节数（服务端解析后会覆盖）。 */
    size?: number;
    /** 列表里的类型（video/photo/audio/file），只用于加载中的提示。 */
    kind?: string;
}

/** introOf 给加载中的标题一行说明。 */
function introOf(item: ViewerItem): string {
    const parts: string[] = [];
    if (item.kind) {
        parts.push(
            item.kind === "video"
                ? "视频"
                : item.kind === "photo"
                  ? "图片"
                  : item.kind === "audio"
                    ? "音频"
                    : "文件"
        );
    }
    if (item.size && item.size > 0) {
        parts.push(formatSize(item.size));
    }
    return parts.join(" · ");
}

/** MediaViewer 是一个全屏浮层：图片可缩放拖动，视频/音频可直接播。 */
export function MediaViewer({
    items,
    index,
    onIndex,
    onClose,
    onDownload,
}: {
    items: ViewerItem[];
    index: number;
    onIndex: (next: number) => void;
    onClose: () => void;
    /** 有多条时给「上一个 / 下一个」；不给就只显示当前这一条。 */
    onDownload?: (item: ViewerItem) => void;
}) {
    const item = items[index];
    const [url, setUrl] = useState("");
    const [kind, setKind] = useState(item?.kind ?? "");
    const [size, setSize] = useState(item?.size ?? 0);
    const [error, setError] = useState("");
    // 视频的其它清晰度（Telegram alt_documents），有就给切换按钮。
    const [variants, setVariants] = useState<
        {label: string; url: string; size: number}[]
    >([]);
    const [activeVariant, setActiveVariant] = useState("");
    // 图片缩放：scale 是倍数，pos 是拖动偏移。
    const [scale, setScale] = useState(1);
    const [pos, setPos] = useState({x: 0, y: 0});
    const drag = useRef<{x: number; y: number; ox: number; oy: number} | null>(
        null
    );

    const video = kind === "video";
    const audio = kind === "audio";

    // 换条目就重新解析地址，并把缩放、清晰度这些状态清干净。
    useEffect(() => {
        if (!item) {
            return;
        }
        let alive = true;
        setUrl("");
        setError("");
        setKind(item.kind ?? "");
        setSize(item.size ?? 0);
        setVariants([]);
        setActiveVariant("");
        setScale(1);
        setPos({x: 0, y: 0});
        void (async () => {
            try {
                const info = await player.open(item.chatId, item.messageId);
                if (!alive) {
                    return;
                }
                setUrl(info?.url ?? "");
                if (info?.kind) {
                    setKind(info.kind);
                }
                if (info?.size) {
                    setSize(info.size);
                }
                setVariants(
                    (info?.variants ?? []).map((v) => ({
                        label: v.label,
                        url: v.url,
                        size: v.size ?? 0,
                    }))
                );
            } catch (err) {
                if (alive) {
                    setError(errorMessage(err));
                }
            }
        })();
        return () => {
            alive = false;
        };
    }, [item?.chatId, item?.messageId]);

    // 键盘：Esc 关闭，←/→ 切条，+/- 缩放图片。
    useEffect(() => {
        const onKey = (e: KeyboardEvent) => {
            if (e.key === "Escape") {
                onClose();
            } else if (e.key === "ArrowLeft" && index > 0) {
                onIndex(index - 1);
            } else if (e.key === "ArrowRight" && index < items.length - 1) {
                onIndex(index + 1);
            } else if (!video && !audio && (e.key === "+" || e.key === "=")) {
                setScale((s) => Math.min(8, s * 1.25));
            } else if (!video && !audio && e.key === "-") {
                setScale((s) => Math.max(1, s / 1.25));
            }
        };
        window.addEventListener("keydown", onKey);
        return () => window.removeEventListener("keydown", onKey);
    }, [index, items.length, onClose, onIndex, video, audio]);

    if (!item) {
        return null;
    }

    const zoomBy = (factor: number) =>
        setScale((s) => Math.min(8, Math.max(1, s * factor)));
    const activeInfo = variants.find((v) => v.url === activeVariant);

    return (
        <div className="viewer-backdrop" onClick={onClose}>
            <div className="viewer-head" onClick={(e) => e.stopPropagation()}>
                <div className="viewer-title">
                    <strong>{item.name || `消息 ${item.messageId}`}</strong>
                    <span className="muted">
                        {activeInfo
                            ? `${activeInfo.label} · ${formatSize(activeInfo.size)}`
                            : size > 0
                              ? `${kindLabelOf(kind)} · ${formatSize(size)}`
                              : introOf(item)}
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
                    {index < items.length - 1 && (
                        <button
                            className="btn btn-ghost btn-xs"
                            onClick={() => onIndex(index + 1)}
                        >
                            下一个 ›
                        </button>
                    )}
                    {!video && !audio && (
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
                    {onDownload && (
                        <button
                            className="btn btn-ghost btn-xs"
                            onClick={() => onDownload(item)}
                        >
                            下载
                        </button>
                    )}
                    <button className="btn btn-ghost btn-xs" onClick={onClose}>
                        关闭
                    </button>
                </div>
            </div>

            <div
                className="viewer-stage"
                onClick={(e) => e.stopPropagation()}
                onWheel={(e) => {
                    if (video || audio) {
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

                {url && audio && (
                    <div className="viewer-audio-box">
                        <div className="viewer-audio-name">{item.name}</div>
                        <audio
                            key={url}
                            className="viewer-audio"
                            src={url}
                            controls
                            autoPlay
                            onError={() =>
                                setError("这个音频编码 WebView 放不了，点「下载」后用本地播放器听")
                            }
                        />
                    </div>
                )}

                {url && !video && !audio && (
                    <img
                        className="viewer-img"
                        src={url}
                        alt={item.name}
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
                        onError={() => {
                            if (kind === "other" || kind === "file") {
                                setError("这类文件不能直接预览，点「下载」后用本地程序打开");
                            }
                        }}
                    />
                )}

                {url && !video && !audio && (kind === "other" || kind === "file") && (
                    <div className="viewer-hint viewer-hint-foot">
                        这类文件（压缩包 / 文档 / mkv 等）浏览器里不能预览，点「下载」后用本地程序打开
                    </div>
                )}
            </div>
        </div>
    );
}

/** kindLabelOf 给标题一行中文类型名。 */
function kindLabelOf(kind: string): string {
    switch (kind) {
        case "photo":
            return "图片";
        case "video":
            return "视频";
        case "audio":
            return "音频";
        default:
            return "文件";
    }
}
