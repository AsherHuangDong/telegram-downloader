// 发送页：转发（tdl forward）、上传（tdl upload）与本地 HTTP 服务（tdl --serve）。
import {useEffect, useState} from "react";
import {Events} from "@wailsio/runtime";
import {SendProgress} from "../../bindings/events";
import {dialogs, send, serveHttp} from "../api";
import type {
    ForwardResult,
    ServeStatus,
    TargetPreview,
    UploadProgress,
    UploadResult,
} from "../api";
import {errorMessage, formatSize} from "../utils";

type Section = "forward" | "upload" | "serve";

export function SendPage() {
    const [section, setSection] = useState<Section>("forward");

    return (
        <div className="page tool-page">
            <div className="page-header">
                <div>
                    <h2>发送与上传</h2>
                    <div className="hint">
                        把消息转发到别处、把本地文件传到 Telegram、或把媒体暴露成 HTTP 链接
                    </div>
                </div>
            </div>

            <div className="tool-tabs">
                <button
                    className={
                        section === "forward" ? "tool-tab active" : "tool-tab"
                    }
                    onClick={() => setSection("forward")}
                >
                    转发消息
                </button>
                <button
                    className={section === "upload" ? "tool-tab active" : "tool-tab"}
                    onClick={() => setSection("upload")}
                >
                    上传文件
                </button>
                <button
                    className={section === "serve" ? "tool-tab active" : "tool-tab"}
                    onClick={() => setSection("serve")}
                >
                    本地 HTTP 服务
                </button>
            </div>

            {section === "forward" && <ForwardSection />}
            {section === "upload" && <UploadSection />}
            {section === "serve" && <ServeSection />}
        </div>
    );
}

function ForwardSection() {
    const [raw, setRaw] = useState("");
    const [toRef, setToRef] = useState("");
    const [mode, setMode] = useState("forward");
    const [silent, setSilent] = useState(false);
    const [dryRun, setDryRun] = useState(true);
    const [topic, setTopic] = useState("");
    const [preview, setPreview] = useState<TargetPreview | null>(null);
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState("");
    const [result, setResult] = useState<ForwardResult | null>(null);

    const parse = async () => {
        setBusy(true);
        setError("");
        setResult(null);
        try {
            setPreview(await send.parseTargets(raw));
        } catch (err) {
            setError(errorMessage(err));
            setPreview(null);
        } finally {
            setBusy(false);
        }
    };

    const run = async () => {
        setBusy(true);
        setError("");
        setResult(null);
        try {
            const refs = preview?.refs ?? [];
            setResult(
                await send.forward({
                    from: refs,
                    toRef,
                    mode,
                    silent,
                    dryRun,
                    topic: Number(topic) || 0,
                })
            );
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setBusy(false);
        }
    };

    return (
        <>
            <div className="settings-card">
                <div className="settings-row">
                    <div className="settings-label">
                        <div>来源消息</div>
                        <div className="settings-hint">
                            消息链接，或 chatID:messageID（每行一条）
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <textarea
                            className="input tool-textarea"
                            rows={4}
                            value={raw}
                            onChange={(e) => setRaw(e.target.value)}
                            placeholder={"https://t.me/xck999/123"}
                        />
                        <button
                            className="btn btn-ghost"
                            disabled={busy || raw.trim() === ""}
                            onClick={parse}
                        >
                            解析
                        </button>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>目标会话</div>
                        <div className="settings-hint">
                            留空 = 发送到收藏夹（与 tdl 一致）；也可填 @用户名 或 -100 开头的会话 ID
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <input
                            className="input"
                            value={toRef}
                            onChange={(e) => setToRef(e.target.value)}
                            placeholder="留空 = 收藏夹，或 @mychannel / -1001234567890"
                        />
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>模式</div>
                        <div className="settings-hint">
                            forward 保留「转发自」，copy 以新消息发出（不显示来源）
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <select
                            className="input"
                            value={mode}
                            onChange={(e) => setMode(e.target.value)}
                        >
                            <option value="forward">forward（转发）</option>
                            <option value="copy">copy（复制为新消息）</option>
                        </select>
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={silent}
                                onChange={(e) => setSilent(e.target.checked)}
                            />
                            静默发送
                        </label>
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={dryRun}
                                onChange={(e) => setDryRun(e.target.checked)}
                            />
                            只演练不发送
                        </label>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>目标话题 ID</div>
                        <div className="settings-hint">
                            仅 forward 模式支持；0 表示发到会话主区
                        </div>
                    </div>
                    <div className="settings-control">
                        <input
                            className="input input-num"
                            value={topic}
                            onChange={(e) => setTopic(e.target.value)}
                            placeholder="0"
                        />
                    </div>
                </div>
            </div>

            <div className="tool-actions">
                <button
                    className="btn btn-primary"
                    disabled={busy || (preview?.refs ?? []).length === 0}
                    onClick={run}
                >
                    {busy ? "执行中…" : dryRun ? "演练" : "执行转发"}
                </button>
                {preview && (
                    <span className="muted">
                        已解析 {(preview.refs ?? []).length} 条消息
                        {(preview.missing ?? []).length > 0
                            ? `，${(preview.missing ?? []).length} 条失败`
                            : ""}
                    </span>
                )}
            </div>

            {error && <div className="alert alert-error">{error}</div>}
            {preview && (preview.missing ?? []).length > 0 && (
                <div className="alert alert-error">
                    {(preview.missing ?? []).slice(0, 3).join("；")}
                </div>
            )}

            {result && (
                <div className="settings-card">
                    <div className="tool-summary">
                        成功 {result.sent} 条
                        {result.failed > 0 ? ` · 失败 ${result.failed} 条` : ""}
                    </div>
                    <div className="history-list">
                        {(result.plan ?? []).map((line, idx) => (
                            <div className="history-item" key={idx}>
                                <div className="history-main">
                                    <div className="history-name">{line}</div>
                                </div>
                            </div>
                        ))}
                    </div>
                    {(result.errors ?? []).length > 0 && (
                        <div className="alert alert-error">
                            {(result.errors ?? []).slice(0, 5).join("；")}
                        </div>
                    )}
                </div>
            )}
        </>
    );
}

function UploadSection() {
    const [paths, setPaths] = useState<string[]>([]);
    const [toRef, setToRef] = useState("");
    const [topic, setTopic] = useState("");
    const [includes, setIncludes] = useState("");
    const [excludes, setExcludes] = useState("");
    const [photo, setPhoto] = useState(false);
    const [group, setGroup] = useState(false);
    const [remove, setRemove] = useState(false);
    const [caption, setCaption] = useState("<code>{name}</code>");
    const [progress, setProgress] = useState<Record<string, UploadProgress>>(
        {}
    );
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState("");
    const [result, setResult] = useState<UploadResult | null>(null);

    useEffect(() => {
        const cancel = Events.On(SendProgress, (event: any) => {
            const p = event.data as UploadProgress;
            if (!p?.name) {
                return;
            }
            setProgress((prev) => ({...prev, [p.name]: p}));
        });
        return () => {
            cancel();
        };
    }, []);

    const pickFiles = async () => {
        try {
            const picked = await dialogs.chooseFiles("选择要上传的文件");
            if (picked.length > 0) {
                setPaths((prev) => Array.from(new Set([...prev, ...picked])));
            }
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const pickDir = async () => {
        try {
            const picked = await dialogs.chooseDirectory(
                "选择要上传的目录（会递归）",
                ""
            );
            if (picked) {
                setPaths((prev) => Array.from(new Set([...prev, picked])));
            }
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const run = async () => {
        setBusy(true);
        setError("");
        setResult(null);
        setProgress({});
        try {
            const res = await send.upload({
                toRef,
                topic: Number(topic) || 0,
                paths,
                includes: includes ? includes.split(",") : [],
                excludes: excludes ? excludes.split(",") : [],
                remove,
                photo,
                group,
                caption,
            });
            setResult(res);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setBusy(false);
        }
    };

    return (
        <>
            <div className="settings-card">
                <div className="settings-row">
                    <div className="settings-label">
                        <div>本地文件 / 目录</div>
                        <div className="settings-hint">
                            目录会递归展开；上传顺序按路径排序
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <button className="btn btn-ghost" onClick={pickFiles}>
                            选择文件
                        </button>
                        <button className="btn btn-ghost" onClick={pickDir}>
                            选择目录
                        </button>
                        <button
                            className="btn btn-ghost btn-sm"
                            disabled={paths.length === 0}
                            onClick={() => setPaths([])}
                        >
                            清空（{paths.length}）
                        </button>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>目标会话</div>
                        <div className="settings-hint">
                            留空表示收藏夹；也可填会话 ID 或 @用户名
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <input
                            className="input"
                            value={toRef}
                            onChange={(e) => setToRef(e.target.value)}
                            placeholder="留空 = 收藏夹"
                        />
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>话题 ID</div>
                        <div className="settings-hint">
                            发到论坛话题时填话题根消息 ID，0 表示不指定
                        </div>
                    </div>
                    <div className="settings-control">
                        <input
                            className="input input-num"
                            value={topic}
                            onChange={(e) => setTopic(e.target.value)}
                            placeholder="0"
                        />
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>扩展名过滤</div>
                        <div className="settings-hint">
                            白名单与黑名单只填一个，逗号分隔，例如 mp4,mkv
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <input
                            className="input input-num"
                            value={includes}
                            onChange={(e) => setIncludes(e.target.value)}
                            placeholder="包含：mp4,mp3"
                        />
                        <input
                            className="input input-num"
                            value={excludes}
                            onChange={(e) => setExcludes(e.target.value)}
                            placeholder="排除：tmp,part"
                        />
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>发送选项</div>
                        <div className="settings-hint">
                            照片模式只对 jpg/png/webp 生效；相册模式每组最多 10 个
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={photo}
                                onChange={(e) => setPhoto(e.target.checked)}
                            />
                            图片按照片发送
                        </label>
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={group}
                                onChange={(e) => setGroup(e.target.checked)}
                            />
                            合成相册
                        </label>
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={remove}
                                onChange={(e) => setRemove(e.target.checked)}
                            />
                            上传后删除本地文件
                        </label>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>说明文字</div>
                        <div className="settings-hint">
                            支持占位符 {"{name}"} {"{mime}"} {"{size}"}
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <input
                            className="input"
                            value={caption}
                            onChange={(e) => setCaption(e.target.value)}
                        />
                    </div>
                </div>
            </div>

            <div className="tool-actions">
                <button
                    className="btn btn-primary"
                    disabled={busy || paths.length === 0}
                    onClick={run}
                >
                    {busy ? "上传中…" : `开始上传（${paths.length} 项）`}
                </button>
            </div>

            {error && <div className="alert alert-error">{error}</div>}

            {Object.keys(progress).length > 0 && (
                <div className="settings-card">
                    <div className="tool-summary">上传进度</div>
                    <div className="history-list">
                        {Object.values(progress).map((p) => {
                            const percent =
                                p.size > 0
                                    ? Math.min(
                                          100,
                                          Math.round(
                                              (p.uploaded / p.size) * 100
                                          )
                                      )
                                    : 0;
                            return (
                                <div className="history-item" key={p.name}>
                                    <div className="history-main">
                                        <div className="history-name">
                                            {p.status === "done"
                                                ? "✅ "
                                                : p.status === "failed"
                                                  ? "❌ "
                                                  : "⬆ "}
                                            {p.name}
                                        </div>
                                        <div className="history-meta">
                                            {formatSize(p.uploaded)} /{" "}
                                            {formatSize(p.size)} · {percent}%
                                            {p.error ? ` · ${p.error}` : ""}
                                        </div>
                                    </div>
                                </div>
                            );
                        })}
                    </div>
                </div>
            )}

            {result && (
                <div className="settings-card">
                    <div className="tool-summary">
                        成功 {result.sent} 个
                        {result.failed > 0 ? ` · 失败 ${result.failed} 个` : ""}
                    </div>
                    {(result.errors ?? []).length > 0 && (
                        <div className="alert alert-error">
                            {(result.errors ?? []).slice(0, 5).join("；")}
                        </div>
                    )}
                </div>
            )}
        </>
    );
}

function ServeSection() {
    const [raw, setRaw] = useState("");
    const [port, setPort] = useState("8080");
    const [status, setStatus] = useState<ServeStatus | null>(null);
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState("");
    const [copied, setCopied] = useState("");

    useEffect(() => {
        serveHttp
            .status()
            .then(setStatus)
            .catch(() => undefined);
    }, []);

    const start = async () => {
        setBusy(true);
        setError("");
        try {
            setStatus(
                await serveHttp.start({
                    port: Number(port) || 8080,
                    chatId: 0,
                    messageIds: [],
                    raw,
                })
            );
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setBusy(false);
        }
    };

    const stop = async () => {
        setBusy(true);
        try {
            setStatus(await serveHttp.stop());
        } finally {
            setBusy(false);
        }
    };

    const copy = async (url: string) => {
        try {
            await navigator.clipboard.writeText(url);
            setCopied(url);
            setTimeout(() => setCopied(""), 1500);
        } catch {
            setCopied("");
        }
    };

    return (
        <>
            <div className="settings-card">
                <div className="settings-row">
                    <div className="settings-label">
                        <div>要暴露的消息</div>
                        <div className="settings-hint">
                            粘贴消息链接（每行一条），或上传页解析出来的链接；
                            服务只在本机 127.0.0.1 上监听
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <textarea
                            className="input tool-textarea"
                            rows={4}
                            value={raw}
                            onChange={(e) => setRaw(e.target.value)}
                            placeholder={"https://t.me/xck999/123"}
                        />
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>端口</div>
                        <div className="settings-hint">
                            默认 8080；被占用时换一个
                        </div>
                    </div>
                    <div className="settings-control">
                        <input
                            className="input input-num"
                            value={port}
                            onChange={(e) => setPort(e.target.value)}
                        />
                    </div>
                </div>
            </div>

            <div className="tool-actions">
                <button
                    className="btn btn-primary"
                    disabled={busy || raw.trim() === ""}
                    onClick={start}
                >
                    {busy ? "处理中…" : "启动服务"}
                </button>
                <button
                    className="btn btn-ghost"
                    disabled={busy || !status?.running}
                    onClick={stop}
                >
                    停止服务
                </button>
                {status?.running && (
                    <span className="muted">
                        正在 {status.baseUrl} 提供 {status.count} 个文件
                    </span>
                )}
            </div>

            {error && <div className="alert alert-error">{error}</div>}

            {status?.running && (
                <div className="settings-card">
                    <div className="tool-summary">
                        把下面的地址丢给 aria2 / IDM / 迅雷即可下载（支持 Range 断点续传）
                    </div>
                    <div className="history-list">
                        {(status.urls ?? []).map((url) => (
                            <div className="history-item" key={url}>
                                <div className="history-main">
                                    <div className="history-name url-line">
                                        {decodeURIComponent(url)}
                                    </div>
                                </div>
                                <div className="history-actions">
                                    <button
                                        className="btn btn-ghost btn-sm"
                                        onClick={() => copy(url)}
                                    >
                                        {copied === url ? "已复制" : "复制"}
                                    </button>
                                </div>
                            </div>
                        ))}
                    </div>
                </div>
            )}
        </>
    );
}