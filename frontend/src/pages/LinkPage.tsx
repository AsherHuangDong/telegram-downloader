// 链接与导出页：对齐 tdl 的三个「不靠点选会话」的入口。
//
//   - 从消息链接下载（tdl download -u）
//   - 从导出 JSON 下载（tdl download -f）
//   - 导出消息（tdl chat export）
import {useEffect, useMemo, useState} from "react";
import {dialogs, exporter, links} from "../api";
import type {
    ItemSpec,
    JSONInspect,
    LinkItem,
    LinkPreview,
    MessageExportResult,
} from "../api";
import {errorMessage, formatSize} from "../utils";
import {batchRename, rangePresetOptions, validateRegex} from "../lib/rename";

type Section = "link" | "json" | "export";

/** 本页记住的下载目录：可以直接打字，也可以浏览选择，下次打开还在。 */
const DIR_KEY = "td.link.dir";

export function LinkPage({defaultDir}: {defaultDir: string}) {
    const [section, setSection] = useState<Section>("link");
    // 三个入口共用一个目录：用户一般就是往同一个地方下。
    // 优先用上次在这里填的目录，其次才是设置页的默认目录。
    const [dir, setDir] = useState(() => {
        try {
            return localStorage.getItem(DIR_KEY) || defaultDir;
        } catch {
            return defaultDir;
        }
    });

    useEffect(() => {
        if (dir) {
            try {
                localStorage.setItem(DIR_KEY, dir);
            } catch {
                // 隐私模式下写不了，用内存里的就够。
            }
        }
    }, [dir]);

    useEffect(() => {
        if (defaultDir && !dir) {
            setDir(defaultDir);
        }
    }, [defaultDir]);

    const pickDir = async () => {
        const picked = await dialogs.chooseDirectory("选择下载目录", dir);
        if (picked) {
            setDir(picked);
        }
    };

    return (
        <div className="page tool-page">
            <div className="page-header">
                <div>
                    <h2>链接与导出</h2>
                    <div className="hint">
                        粘贴消息链接直接下载、导入导出 JSON、导出会话消息
                    </div>
                </div>
            </div>

            <div className="tool-tabs">
                <button
                    className={section === "link" ? "tool-tab active" : "tool-tab"}
                    onClick={() => setSection("link")}
                >
                    从链接下载
                </button>
                <button
                    className={section === "json" ? "tool-tab active" : "tool-tab"}
                    onClick={() => setSection("json")}
                >
                    从 JSON 下载
                </button>
                <button
                    className={
                        section === "export" ? "tool-tab active" : "tool-tab"
                    }
                    onClick={() => setSection("export")}
                >
                    导出消息
                </button>
            </div>

            <div className="dir-picker">
                <span className="dir-chip">下载目录</span>
                <input
                    className="input dir-path"
                    value={dir}
                    onChange={(e) => setDir(e.target.value)}
                    placeholder="D:\\downloads（批量下载落这里，可直接输入）"
                    title="批量下载（含 JSON 导入）落到这个目录；单个文件的「下载」会弹出保存窗口，可以当场改目录和文件名"
                />
                <button className="btn btn-ghost" onClick={pickDir}>
                    浏览…
                </button>
            </div>

            {section === "link" && (
                <LinkSection dir={dir} onPickDir={setDir} />
            )}
            {section === "json" && <JSONSection dir={dir} />}
            {section === "export" && <ExportSection defaultDir={dir} />}
        </div>
    );
}

function LinkSection({
    dir,
    onPickDir,
}: {
    dir: string;
    onPickDir: (dir: string) => void;
}) {
    const [raw, setRaw] = useState("");
    const [expandGroup, setExpandGroup] = useState(false);
    const [newestFirst, setNewestFirst] = useState(true);
    const [preview, setPreview] = useState<LinkPreview | null>(null);
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState("");
    const [ok, setOk] = useState("");
    // 勾选状态：键为 chatId-messageId，默认全选，用户可以取消不想下的那几个。
    const [picked, setPicked] = useState<Record<string, boolean>>({});
    // 每个文件的目标文件名：默认原名，可以直接在列表里改，也可以批量改。
    // 之前只能靠逐条「下载」弹系统另存为去改名，一次下多个就得开好几次文件管理器。
    const [names, setNames] = useState<Record<string, string>>({});
    const [oneBusy, setOneBusy] = useState("");
    // 批量重命名面板
    const [batchOpen, setBatchOpen] = useState(false);
    const [findText, setFindText] = useState("");
    const [replaceText, setReplaceText] = useState("");
    const [template, setTemplate] = useState("{name}");
    const [startIndex, setStartIndex] = useState("1");
    const [pad, setPad] = useState("2");
    const [useRegex, setUseRegex] = useState(false);

    const keyOf = (item: LinkItem) => `${item.chatId}-${item.messageId}`;

    /** defaultName 是这条消息在 Telegram 上的原始文件名。 */
    const defaultName = (item: LinkItem) =>
        item.fileName || `file_${item.messageId}`;

    /** nameOf 取当前编辑值（没改过就是原名）。 */
    const nameOf = (item: LinkItem) =>
        names[keyOf(item)] ?? defaultName(item);

    /** customOf 只在用户真的改过名字时才填自定义名，没改的仍走设置里的命名模板。 */
    const customOf = (item: LinkItem) => {
        const cur = nameOf(item).trim();
        if (!cur || cur === defaultName(item)) {
            return "";
        }
        return cur;
    };

    /** toItem 把链接预览条目变成下载条目（原文件名 + 用户改过的名字）。 */
    const toItem = (item: LinkItem): ItemSpec => ({
        chatId: item.chatId,
        chatName: item.chatName,
        messageId: item.messageId,
        originalName: nameOf(item).trim() || defaultName(item),
        customName: customOf(item),
        caption: item.caption ?? "",
    });

    const runPreview = async () => {
        setBusy(true);
        setError("");
        setOk("");
        try {
            const result = await links.preview(raw, expandGroup);
            setPreview(result);
            const next: Record<string, boolean> = {};
            const nextNames: Record<string, string> = {};
            (result.items ?? []).forEach((item) => {
                next[keyOf(item)] = true;
                nextNames[keyOf(item)] = defaultName(item);
            });
            setPicked(next);
            setNames(nextNames);
        } catch (err) {
            setError(errorMessage(err));
            setPreview(null);
            setPicked({});
            setNames({});
        } finally {
            setBusy(false);
        }
    };

    const items = preview?.items ?? [];
    const chosen = items.filter((item) => picked[keyOf(item)]);
    const chosenBytes = chosen.reduce((sum, item) => sum + (item.size ?? 0), 0);
    const allPicked = items.length > 0 && chosen.length === items.length;

    /** batchOpts 是面板上当前这套改名规则，示例行和「应用到已选」共用。 */
    const batchOpts = {
        find: findText,
        replace: replaceText,
        template,
        start: Math.max(0, Number(startIndex) || 1),
        pad: Math.min(6, Math.max(1, Number(pad) || 1)),
        useRegex,
    };

    /** regexError 在勾了正则但写法不合法时提前拦下，不等到点「应用」。 */
    const regexError = useRegex ? validateRegex(findText) : "";

    /** useRangePreset 一键套用「剧名1-2 → 剧名 第1-2集」的区间整理规则。 */
    const useRangePreset = () => {
        const preset = rangePresetOptions();
        setUseRegex(true);
        setFindText(preset.find);
        setReplaceText(preset.replace);
        setTemplate(preset.template);
        setStartIndex(String(preset.start));
        setPad(String(preset.pad));
    };

    /** applyBatch 对已勾选的条目统一改名：先查找替换，再套模板（{name} {n} {ext}）。 */
    const applyBatch = () => {
        if (chosen.length === 0) {
            setError("请先勾选要改名的文件");
            return;
        }
        if (regexError) {
            setError(regexError);
            return;
        }
        const next = {...names};
        chosen.forEach((item, i) => {
            next[keyOf(item)] = batchRename(nameOf(item), i, batchOpts);
        });
        setNames(next);
        setError("");
    };

    /** restoreBatch 把已勾选的条目恢复成原始文件名。 */
    const restoreBatch = () => {
        if (chosen.length === 0) {
            return;
        }
        const next = {...names};
        chosen.forEach((item) => {
            next[keyOf(item)] = defaultName(item);
        });
        setNames(next);
    };

    const toggleAll = () => {
        const next: Record<string, boolean> = {};
        items.forEach((item) => {
            next[keyOf(item)] = !allPicked;
        });
        setPicked(next);
    };

    /** dirOf 取路径所在目录（Windows 反斜杠和 / 都认）。 */
    const dirOf = (path: string) => {
        const idx = Math.max(path.lastIndexOf("\\"), path.lastIndexOf("/"));
        return idx > 0 ? path.slice(0, idx) : "";
    };

    /** withExt 在用户把扩展名删掉时补回原名里的扩展名，避免存成无后缀文件。 */
    const withExt = (path: string, fallbackName: string) => {
        const base = path.slice(dirOf(path).length + 1);
        if (base.includes(".")) {
            return path;
        }
        const dot = fallbackName.lastIndexOf(".");
        return dot > 0 ? path + fallbackName.slice(dot) : path;
    };

    /**
     * saveOneLink 下载单个文件：先弹系统「另存为」，目录和文件名都能当场改，
     * 默认目录取页面上填的下载目录、默认文件名取列表里那一格（原名或改过的名）。
     * 批量下载仍走上面的目录，不会一次弹一堆窗口。
     */
    const saveOneLink = async (item: LinkItem) => {
        setError("");
        setOk("");
        setOneBusy(keyOf(item));
        try {
            const name = nameOf(item).trim() || defaultName(item);
            const picked = await dialogs.saveFile("保存到", dir.trim(), name);
            if (!picked) {
                // 用户取消，不算错误。
                return;
            }
            const targetPath = withExt(picked, name);
            const saveDir = dirOf(targetPath) || dir.trim();
            const res = await links.startItems(saveDir, [
                {...toItem(item), targetPath},
            ]);
            // 记住这次选的目录，下次单条下载和批量下载都从这儿开始。
            if (saveDir && saveDir !== dir.trim()) {
                onPickDir(saveDir);
            }
            setOk(`已加入下载队列：${targetPath}（${res.count} 个文件）`);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setOneBusy("");
        }
    };

    /** runStart 只下勾选的那些，落到当前目录，名字用列表里填好的（没改就是原名）。 */
    const runStart = async () => {
        if (chosen.length === 0) {
            setError("请至少勾选一个文件");
            return;
        }
        if (!dir) {
            setError("请先选择下载目录");
            return;
        }
        setBusy(true);
        setError("");
        setOk("");
        try {
            const res = await links.startItems(dir, chosen.map(toItem));
            setOk(`已创建下载任务：${res.count} 个文件，共 ${formatSize(chosenBytes)}`);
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
                        <div>消息链接</div>
                        <div className="settings-hint">
                            每行一条，支持 t.me/name/123、t.me/c/1234567890/123、
                            ?thread= / ?comment= 形式；整段聊天记录粘进来也能自动挑出链接
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <textarea
                            className="input tool-textarea"
                            rows={5}
                            value={raw}
                            onChange={(e) => setRaw(e.target.value)}
                            placeholder={"https://t.me/xck999/123"}
                        />
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>整组下载相册</div>
                        <div className="settings-hint">
                            默认只下链接指向的那一个文件；开启后预览和下载都会带上同组其它图片/视频（tdl --group）
                        </div>
                    </div>
                    <div className="settings-control">
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={expandGroup}
                                onChange={(e) => setExpandGroup(e.target.checked)}
                            />
                            启用
                        </label>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>下载顺序</div>
                        <div className="settings-hint">
                            入队顺序；旧→新对应 tdl 的 --desc（会影响续传的先后）
                        </div>
                    </div>
                    <div className="settings-control">
                        <select
                            className="input"
                            value={newestFirst ? "new" : "old"}
                            onChange={(e) =>
                                setNewestFirst(e.target.value === "new")
                            }
                        >
                            <option value="new">新 → 旧（默认）</option>
                            <option value="old">旧 → 新（--desc）</option>
                        </select>
                    </div>
                </div>
            </div>

            <div className="tool-actions">
                <button
                    className="btn btn-ghost"
                    disabled={busy || raw.trim() === ""}
                    onClick={runPreview}
                >
                    {busy ? "处理中…" : "预览"}
                </button>
                <button
                    className="btn btn-primary"
                    disabled={busy || items.length === 0 || chosen.length === 0}
                    onClick={runStart}
                >
                    {busy
                        ? "处理中…"
                        : items.length > 0
                          ? `下载勾选的 ${chosen.length} 个`
                          : "开始下载"}
                </button>
            </div>

            {error && <div className="alert alert-error">{error}</div>}
            {ok && <div className="alert alert-ok">{ok}</div>}

            {preview && (
                <div className="settings-card">
                    <div className="tool-summary">
                        共 {preview.count} 个文件 · {formatSize(preview.bytes)}
                        {items.length > 0 && (
                            <>
                                {" "}
                                · 已选 {chosen.length} 个（
                                {formatSize(chosenBytes)}）
                            </>
                        )}
                        {items.length > 0 && (
                            <label
                                className="checkbox"
                                style={{marginLeft: 12, verticalAlign: "middle"}}
                                title="勾选后下载全部列出的文件"
                            >
                                <input
                                    type="checkbox"
                                    checked={allPicked}
                                    onChange={toggleAll}
                                />
                                全选
                            </label>
                        )}
                        {items.length > 0 && (
                            <button
                                className="btn btn-ghost btn-sm"
                                style={{marginLeft: 12}}
                                onClick={() => setBatchOpen((v) => !v)}
                            >
                                {batchOpen ? "收起批量重命名" : "批量重命名"}
                            </button>
                        )}
                    </div>

                    {batchOpen && items.length > 0 && (
                        <div className="rename-panel">
                            <div className="rename-row">
                                <span className="rename-label">查找</span>
                                <input
                                    className="input rename-input"
                                    value={findText}
                                    onChange={(e) => setFindText(e.target.value)}
                                    placeholder="原名里要替换的文字"
                                />
                                <span className="rename-label">替换为</span>
                                <input
                                    className="input rename-input"
                                    value={replaceText}
                                    onChange={(e) =>
                                        setReplaceText(e.target.value)
                                    }
                                    placeholder="留空 = 删掉"
                                />
                            </div>
                            <div className="rename-row">
                                <span className="rename-label">名称模板</span>
                                <input
                                    className="input rename-template"
                                    value={template}
                                    onChange={(e) => setTemplate(e.target.value)}
                                    placeholder="{name}"
                                />
                                <label className="checkbox rename-regex">
                                    <input
                                        type="checkbox"
                                        checked={useRegex}
                                        onChange={(e) =>
                                            setUseRegex(e.target.checked)
                                        }
                                    />
                                    查找用正则
                                </label>
                                <button
                                    className="btn btn-ghost btn-sm"
                                    title="把名字末尾的「1-2」当成第1到第2集，改写成「剧名 第1-2集」，区间不拆"
                                    onClick={useRangePreset}
                                >
                                    按集数区间整理
                                </button>
                            </div>
                            <div className="rename-row">
                                <span className="rename-label">起始</span>
                                <input
                                    className="input input-num"
                                    value={startIndex}
                                    onChange={(e) =>
                                        setStartIndex(e.target.value)
                                    }
                                />
                                <span className="rename-label">位数</span>
                                <input
                                    className="input input-num"
                                    value={pad}
                                    onChange={(e) => setPad(e.target.value)}
                                />
                            </div>
                            <div className="rename-hint">
                                {"{name}"} 原名　{"{n}"} 序号　{"{ext}"} 扩展名
                                （模板里没写 {"{ext}"} 会自动补上）；只作用于已勾选的{" "}
                                {chosen.length} 个
                                {useRegex && (
                                    <>
                                        <br />
                                        正则模式：替换里可用 $1、$2 引用括号里的内容，比如
                                        查找 <code>^剧名(\d+)-(\d+)$</code> 换成{" "}
                                        <code>新剧名 第$1季第$2集</code>
                                    </>
                                )}
                            </div>
                            {regexError && (
                                <div className="rename-hint rename-error">
                                    {regexError}
                                </div>
                            )}
                            {chosen.length > 0 && (
                                <div className="rename-sample">
                                    示例：
                                    <span className="rename-sample-old">
                                        {nameOf(chosen[0])}
                                    </span>
                                    {" → "}
                                    <span className="rename-sample-new">
                                        {batchRename(nameOf(chosen[0]), 0, batchOpts)}
                                    </span>
                                </div>
                            )}
                            <div className="rename-actions">
                                <button
                                    className="btn btn-primary btn-sm"
                                    onClick={applyBatch}
                                >
                                    应用到已选
                                </button>
                                <button
                                    className="btn btn-ghost btn-sm"
                                    onClick={restoreBatch}
                                >
                                    恢复原名
                                </button>
                            </div>
                        </div>
                    )}
                    <div className="history-list">
                        {items.map((item) => (
                            <div
                                className="history-item"
                                key={keyOf(item)}
                            >
                                <label className="history-check">
                                    <input
                                        type="checkbox"
                                        checked={!!picked[keyOf(item)]}
                                        onChange={(e) =>
                                            setPicked((prev) => ({
                                                ...prev,
                                                [keyOf(item)]:
                                                    e.target.checked,
                                            }))
                                        }
                                    />
                                </label>
                                <div className="history-main">
                                    <input
                                        className="input history-name-input"
                                        value={nameOf(item)}
                                        onChange={(e) =>
                                            setNames((prev) => ({
                                                ...prev,
                                                [keyOf(item)]: e.target.value,
                                            }))
                                        }
                                        title="可直接改名；下载时按这个名字保存"
                                    />
                                    <div className="history-meta">
                                        {item.chatName || item.chatId} · 消息{" "}
                                        {item.messageId} ·{" "}
                                        {formatSize(item.size)}
                                        {item.groupedId
                                            ? " · 相册"
                                            : ""}
                                    </div>
                                </div>
                                <button
                                    className="btn btn-ghost btn-sm"
                                    disabled={oneBusy === keyOf(item)}
                                    title="弹出保存窗口，可以改目录和文件名；默认用列表里填的名字"
                                    onClick={() => void saveOneLink(item)}
                                >
                                    {oneBusy === keyOf(item) ? "…" : "下载"}
                                </button>
                            </div>
                        ))}
                    </div>
                    {(preview.missing ?? []).length > 0 && (
                        <div className="alert alert-error">
                            {(preview.missing ?? []).length} 条链接未解析：
                            {(preview.missing ?? []).slice(0, 3).join("；")}
                        </div>
                    )}
                </div>
            )}
        </>
    );
}

function JSONSection({dir}: {dir: string}) {
    const [paths, setPaths] = useState<string[]>([]);
    const [inspect, setInspect] = useState<JSONInspect | null>(null);
    const [expandGroup, setExpandGroup] = useState(false);
    const [newestFirst, setNewestFirst] = useState(true);
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState("");
    const [ok, setOk] = useState("");

    const pick = async () => {
        setError("");
        try {
            const picked = await dialogs.chooseJSONFiles(
                "选择 Telegram 导出的 JSON 文件"
            );
            if (picked.length === 0) {
                return;
            }
            setPaths(picked);
            setInspect(await links.inspectJSON(picked));
        } catch (err) {
            setError(errorMessage(err));
            setInspect(null);
        }
    };

    const start = async () => {
        setBusy(true);
        setError("");
        setOk("");
        try {
            const res = await links.startJSON(
                paths,
                dir,
                expandGroup,
                newestFirst
            );
            setOk(`已创建下载任务：${res.count} 个文件`);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setBusy(false);
        }
    };

    const total = useMemo(
        () => (inspect ? inspect.count : 0),
        [inspect]
    );

    return (
        <>
            <div className="settings-card">
                <div className="settings-row">
                    <div className="settings-label">
                        <div>导出文件</div>
                        <div className="settings-hint">
                            支持官方客户端导出的 result.json，以及应用「导出消息」生成的
                            JSON（tdl 导出格式同样兼容）
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <button className="btn btn-ghost" onClick={pick}>
                            选择 JSON 文件
                        </button>
                        <span className="muted">
                            {paths.length > 0
                                ? `已选 ${paths.length} 个文件`
                                : "未选择"}
                        </span>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>整组下载相册</div>
                        <div className="settings-hint">
                            默认只下 JSON 里记录的那几条；开启后命中相册会补齐同组文件
                        </div>
                    </div>
                    <div className="settings-control">
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={expandGroup}
                                onChange={(e) => setExpandGroup(e.target.checked)}
                            />
                            启用
                        </label>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>下载顺序</div>
                        <div className="settings-hint">
                            旧→新对应 tdl 的 --desc
                        </div>
                    </div>
                    <div className="settings-control">
                        <select
                            className="input"
                            value={newestFirst ? "new" : "old"}
                            onChange={(e) =>
                                setNewestFirst(e.target.value === "new")
                            }
                        >
                            <option value="new">新 → 旧（默认）</option>
                            <option value="old">旧 → 新（--desc）</option>
                        </select>
                    </div>
                </div>
            </div>

            <div className="tool-actions">
                <button
                    className="btn btn-primary"
                    disabled={busy || total === 0}
                    onClick={start}
                >
                    {busy ? "入队中…" : `开始下载（${total} 个）`}
                </button>
            </div>

            {error && <div className="alert alert-error">{error}</div>}
            {ok && <div className="alert alert-ok">{ok}</div>}

            {inspect && (
                <div className="settings-card">
                    <div className="tool-summary">
                        共 {(inspect.files ?? []).length} 个会话 · {inspect.count} 条消息
                    </div>
                    <div className="history-list">
                        {(inspect.files ?? []).map((file) => (
                            <div className="history-item" key={file.path}>
                                <div className="history-main">
                                    <div className="history-name">
                                        {file.chatName || file.chatId}
                                    </div>
                                    <div className="history-meta">
                                        {(file.messages ?? []).length} 条 ·{" "}
                                        {file.path}
                                    </div>
                                </div>
                            </div>
                        ))}
                    </div>
                </div>
            )}
        </>
    );
}

function ExportSection({defaultDir}: {defaultDir: string}) {
    const [chatRef, setChatRef] = useState("");
    const [type, setType] = useState("last");
    const [from, setFrom] = useState("");
    const [to, setTo] = useState("");
    const [thread, setThread] = useState("");
    const [filter, setFilter] = useState("true");
    const [withContent, setWithContent] = useState(true);
    const [raw, setRaw] = useState(false);
    const [all, setAll] = useState(false);
    const [fields, setFields] = useState<string[]>([]);
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState("");
    const [result, setResult] = useState<MessageExportResult | null>(null);

    useEffect(() => {
        exporter.fields().then(setFields).catch(() => undefined);
    }, []);

    const run = async () => {
        setBusy(true);
        setError("");
        setResult(null);
        try {
            const input =
                type === "last"
                    ? [Number(from) || 1000]
                    : [Number(from) || 0, Number(to) || 0];
            const res = await exporter.export({
                chatId: 0,
                chatRef,
                type,
                input,
                thread: Number(thread) || 0,
                filter,
                withContent,
                raw,
                all,
                outputDir: defaultDir,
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
                        <div>会话</div>
                        <div className="settings-hint">
                            留空表示收藏夹；也可以填会话 ID 或 @用户名
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <input
                            className="input"
                            value={chatRef}
                            onChange={(e) => setChatRef(e.target.value)}
                            placeholder="留空 = 收藏夹，或 @xck999"
                        />
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>区间类型</div>
                        <div className="settings-hint">
                            对应 tdl -T：time 按时间戳、id 按消息 ID、last 取最近 N 条
                        </div>
                    </div>
                    <div className="settings-control">
                        <select
                            className="input"
                            value={type}
                            onChange={(e) => setType(e.target.value)}
                        >
                            <option value="last">last（最近 N 条）</option>
                            <option value="time">time（时间戳区间）</option>
                            <option value="id">id（消息 ID 区间）</option>
                        </select>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>{type === "last" ? "数量" : "区间"}</div>
                        <div className="settings-hint">
                            {type === "last"
                                ? "导出最近多少条媒体消息"
                                : "起始值与结束值，留空表示不限制"}
                        </div>
                    </div>
                    <div className="settings-control">
                        <input
                            className="input input-num"
                            value={from}
                            onChange={(e) => setFrom(e.target.value)}
                            placeholder={type === "last" ? "1000" : "起始"}
                        />
                        {type !== "last" && (
                            <input
                                className="input input-num"
                                value={to}
                                onChange={(e) => setTo(e.target.value)}
                                placeholder="结束"
                            />
                        )}
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>话题 / 帖子 ID</div>
                        <div className="settings-hint">
                            对应 tdl --topic / --reply：填话题根消息 ID
                        </div>
                    </div>
                    <div className="settings-control">
                        <input
                            className="input input-num"
                            value={thread}
                            onChange={(e) => setThread(e.target.value)}
                            placeholder="0"
                        />
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>过滤表达式</div>
                        <div className="settings-hint">
                            可用字段：{fields.join("、") || "加载中"}。支持
                            contains / startsWith / endsWith / &amp;&amp; / || / !
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <input
                            className="input"
                            value={filter}
                            onChange={(e) => setFilter(e.target.value)}
                            placeholder={`Media.Name endsWith ".mp4"`}
                        />
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>内容选项</div>
                        <div className="settings-hint">
                            文本时间对应 --with-content，原始结构对应 --raw，全部消息对应
                            --all
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={withContent}
                                onChange={(e) => setWithContent(e.target.checked)}
                            />
                            含文本与时间
                        </label>
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={raw}
                                onChange={(e) => setRaw(e.target.checked)}
                            />
                            含原始结构
                        </label>
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={all}
                                onChange={(e) => setAll(e.target.checked)}
                            />
                            含非媒体消息
                        </label>
                    </div>
                </div>
            </div>

            <div className="tool-actions">
                <button
                    className="btn btn-primary"
                    disabled={busy}
                    onClick={run}
                >
                    {busy ? "导出中…" : "导出 JSON"}
                </button>
                {result && (
                    <span className="muted">
                        已导出 {result.count} 条 → {result.path}
                    </span>
                )}
            </div>

            {error && <div className="alert alert-error">{error}</div>}
        </>
    );
}