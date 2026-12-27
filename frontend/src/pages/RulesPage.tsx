// 规则页：给「自动追新」配条件和动作。
//
// 一条规则盯一个会话：比水位（last_seen_id）新的媒体消息里，
// 关键词 / 类型 / 大小都满足的，就按动作处理（下载到指定目录，或只记一条命中）。
// 真正的巡检在后端后台跑，这里只负责增删改 + 手动试跑。
import {useCallback, useEffect, useMemo, useState} from "react";
import {chats, dialogs, rules} from "../api";
import type {Chat, Rule, RuleHit} from "../api";
import {errorMessage, formatSize, formatTime} from "../utils";

const MB = 1024 * 1024;

/** 类型选项：与片库、规则后端保持同一套取值。 */
const KIND_OPTIONS = [
    {key: "video", label: "视频"},
    {key: "photo", label: "图片"},
    {key: "audio", label: "音频"},
    {key: "file", label: "文件"},
] as const;

/** 编辑中的草稿：大小用文本输入，保存时再换算成字节。 */
interface Draft {
    id: number;
    name: string;
    enabled: boolean;
    chatId: number;
    chatName: string;
    keyword: string;
    kinds: string[];
    minSize: string;
    maxSize: string;
    action: string;
    targetDir: string;
}

/** emptyDraft 返回一条新规则草稿。 */
function emptyDraft(dir: string): Draft {
    return {
        id: 0,
        name: "",
        enabled: true,
        chatId: 0,
        chatName: "",
        keyword: "",
        kinds: [],
        minSize: "",
        maxSize: "",
        action: "download",
        targetDir: dir,
    };
}

/** draftOf 把已存在的规则转成草稿。 */
function draftOf(r: Rule): Draft {
    return {
        id: r.id,
        name: r.name,
        enabled: r.enabled,
        chatId: r.chatId,
        chatName: r.chatName,
        keyword: r.keyword,
        kinds: r.kinds ? r.kinds.split(",").filter(Boolean) : [],
        minSize: r.minSize > 0 ? String(Math.round(r.minSize / MB)) + "MB" : "",
        maxSize: r.maxSize > 0 ? String(Math.round(r.maxSize / MB)) + "MB" : "",
        action: r.action || "download",
        targetDir: r.targetDir,
    };
}

/** parseSize 把「500MB」「1.5G」转成字节数，空串 / 非法值按 0（不限）。 */
function parseSize(s: string): number {
    const text = s.trim().toLowerCase();
    if (!text) {
        return 0;
    }
    let mult = 1;
    let body = text;
    if (text.endsWith("gb") || text.endsWith("g")) {
        mult = 1024 * 1024 * 1024;
        body = text.replace(/gb$|g$/, "");
    } else if (text.endsWith("mb") || text.endsWith("m")) {
        mult = 1024 * 1024;
        body = text.replace(/mb$|m$/, "");
    } else if (text.endsWith("kb") || text.endsWith("k")) {
        mult = 1024;
        body = text.replace(/kb$|k$/, "");
    }
    const v = Number(body);
    if (!Number.isFinite(v) || v <= 0) {
        return 0;
    }
    return Math.round(v * mult);
}

/** condText 把规则条件写成人话。 */
function condText(r: Rule): string {
    const parts: string[] = [];
    parts.push(r.keyword ? `关键词：${r.keyword}` : "关键词：不限");
    if (r.kinds) {
        parts.push(`类型：${r.kinds.split(",").map((k) => KIND_OPTIONS.find((o) => o.key === k)?.label ?? k).join("/")}`);
    } else {
        parts.push("类型：全部");
    }
    if (r.minSize > 0 || r.maxSize > 0) {
        const min = r.minSize > 0 ? formatSize(r.minSize) : "0";
        const max = r.maxSize > 0 ? formatSize(r.maxSize) : "不限";
        parts.push(`大小：${min} – ${max}`);
    }
    return parts.join(" · ");
}

export function RulesPage({defaultDir}: {defaultDir: string}) {
    const [list, setList] = useState<Rule[]>([]);
    const [chatOptions, setChatOptions] = useState<Chat[]>([]);
    const [draft, setDraft] = useState<Draft | null>(null);
    const [error, setError] = useState("");
    const [notice, setNotice] = useState("");
    const [busy, setBusy] = useState(false);
    const [hits, setHits] = useState<RuleHit[]>([]);
    const [hitsRule, setHitsRule] = useState(0);
    const [keyword, setKeyword] = useState("");

    const refresh = useCallback(async () => {
        try {
            const rows = await rules.list();
            setList(rows);
        } catch (err) {
            setError(errorMessage(err));
        }
    }, []);

    const refreshHits = useCallback(async (ruleID: number) => {
        try {
            setHits(await rules.hits(ruleID, 80));
        } catch (err) {
            setError(errorMessage(err));
        }
    }, []);

    useEffect(() => {
        void refresh();
        void refreshHits(0);
        // 会话下拉：一次拉一页够用，规则本来就该盯具体会话。
        chats
            .list(0, 200, "")
            .then((rows) => setChatOptions(rows ?? []))
            .catch(() => undefined);
    }, [refresh, refreshHits]);

    // 默认目录可能还没读到（设置是异步加载的），草稿打开后再补。
    useEffect(() => {
        if (draft && !draft.targetDir && defaultDir) {
            setDraft({...draft, targetDir: defaultDir});
        }
    }, [defaultDir, draft]);

    const filteredChats = useMemo(() => {
        const q = keyword.trim().toLowerCase();
        if (!q) {
            return chatOptions;
        }
        return chatOptions.filter((c) => (c.title ?? "").toLowerCase().includes(q));
    }, [chatOptions, keyword]);

    const startCreate = () => {
        setError("");
        setNotice("");
        setDraft(emptyDraft(defaultDir));
    };

    const startEdit = (r: Rule) => {
        setError("");
        setNotice("");
        setKeyword("");
        setDraft(draftOf(r));
    };

    const save = async () => {
        if (!draft) {
            return;
        }
        if (!draft.name.trim()) {
            setError("给规则起个名字");
            return;
        }
        if (!draft.chatId) {
            setError("先选一个会话");
            return;
        }
        const picked = chatOptions.find((c) => c.id === draft.chatId);
        const payload: Rule = {
            id: draft.id,
            name: draft.name.trim(),
            enabled: draft.enabled,
            chatId: draft.chatId,
            chatName: picked?.title ?? draft.chatName,
            keyword: draft.keyword,
            kinds: draft.kinds.join(","),
            minSize: parseSize(draft.minSize),
            maxSize: parseSize(draft.maxSize),
            action: draft.action,
            targetDir: draft.targetDir,
            lastSeenId: 0,
            lastRun: 0,
            hits: 0,
            createdAt: 0,
        };
        setBusy(true);
        try {
            await rules.save(payload);
            setDraft(null);
            setNotice(draft.id ? "规则已更新" : "规则已创建，后台每分钟巡检一次");
            await refresh();
            await refreshHits(hitsRule);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setBusy(false);
        }
    };

    const toggle = async (r: Rule) => {
        try {
            await rules.save({...r, enabled: !r.enabled});
            await refresh();
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const remove = async (r: Rule) => {
        if (!window.confirm(`删除规则「${r.name}」？命中记录一起删掉，已下载的文件不动。`)) {
            return;
        }
        try {
            await rules.remove(r.id);
            await refresh();
            await refreshHits(hitsRule);
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const run = async (r: Rule, includeOld: boolean) => {
        setBusy(true);
        setError("");
        try {
            const out = await rules.run(r.id, includeOld);
            setNotice(
                `「${out.ruleName}」${out.message}` +
                    (out.taskId ? ` · 任务 ${out.taskId}` : "")
            );
            await refresh();
            await refreshHits(hitsRule);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setBusy(false);
        }
    };

    const runAll = async () => {
        setBusy(true);
        setError("");
        try {
            const outs = await rules.runAll();
            const matched = outs.reduce((n, o) => n + o.matched, 0);
            setNotice(outs.length === 0 ? "没有启用的规则" : `跑了 ${outs.length} 条规则，共命中 ${matched} 条`);
            await refresh();
            await refreshHits(hitsRule);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setBusy(false);
        }
    };

    const chooseDir = async () => {
        if (!draft) {
            return;
        }
        try {
            const dir = await dialogs.chooseDirectory("选择这条规则的下载目录", draft.targetDir || defaultDir);
            if (dir) {
                setDraft({...draft, targetDir: dir});
            }
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    return (
        <div className="page rules-page">
            <div className="page-header">
                <div className="header-title">
                    <h2>规则</h2>
                    <span className="muted">
                        盯会话里的新消息，命中条件就自动下载或记一条命中；关掉页面也在后台跑
                    </span>
                </div>
                <div className="header-actions">
                    <button className="btn btn-ghost btn-sm" onClick={() => void runAll()} disabled={busy}>
                        立即巡检一次
                    </button>
                    <button className="btn btn-primary btn-sm" onClick={startCreate}>
                        新建规则
                    </button>
                </div>
            </div>

            {error && <div className="alert alert-error">{error}</div>}
            {notice && !error && <div className="alert alert-info">{notice}</div>}

            {draft && (
                <div className="rule-draft">
                    <div className="rule-draft-row">
                        <label className="rule-field">
                            <span>规则名</span>
                            <input
                                className="input"
                                value={draft.name}
                                placeholder="例如：修仙合集追更"
                                onChange={(e) => setDraft({...draft, name: e.target.value})}
                            />
                        </label>
                        <label className="rule-field">
                            <span>会话</span>
                            <input
                                className="input"
                                placeholder="搜会话名…"
                                value={keyword}
                                onChange={(e) => setKeyword(e.target.value)}
                            />
                            <select
                                className="input rule-select"
                                value={draft.chatId}
                                onChange={(e) => setDraft({...draft, chatId: Number(e.target.value)})}
                            >
                                <option value={0}>选一个会话</option>
                                {filteredChats.map((c) => (
                                    <option key={c.id} value={c.id}>
                                        {c.title}
                                    </option>
                                ))}
                            </select>
                        </label>
                    </div>

                    <div className="rule-draft-row">
                        <label className="rule-field rule-field-wide">
                            <span>关键词（逗号 / 空格分隔，任意一个命中即可；留空表示不限）</span>
                            <input
                                className="input"
                                value={draft.keyword}
                                placeholder="修仙, 合集"
                                onChange={(e) => setDraft({...draft, keyword: e.target.value})}
                            />
                        </label>
                    </div>

                    <div className="rule-draft-row">
                        <div className="rule-field">
                            <span>类型</span>
                            <div className="library-chips">
                                {KIND_OPTIONS.map((o) => {
                                    const on = draft.kinds.includes(o.key);
                                    return (
                                        <button
                                            key={o.key}
                                            className={on ? "library-chip active" : "library-chip"}
                                            onClick={() =>
                                                setDraft({
                                                    ...draft,
                                                    kinds: on
                                                        ? draft.kinds.filter((k) => k !== o.key)
                                                        : [...draft.kinds, o.key],
                                                })
                                            }
                                        >
                                            {o.label}
                                        </button>
                                    );
                                })}
                            </div>
                        </div>
                        <label className="rule-field rule-field-sm">
                            <span>最小大小</span>
                            <input
                                className="input"
                                value={draft.minSize}
                                placeholder="例如 10MB"
                                onChange={(e) => setDraft({...draft, minSize: e.target.value})}
                            />
                        </label>
                        <label className="rule-field rule-field-sm">
                            <span>最大大小</span>
                            <input
                                className="input"
                                value={draft.maxSize}
                                placeholder="留空不限"
                                onChange={(e) => setDraft({...draft, maxSize: e.target.value})}
                            />
                        </label>
                    </div>

                    <div className="rule-draft-row">
                        <label className="rule-field">
                            <span>动作</span>
                            <select
                                className="input rule-select"
                                value={draft.action}
                                onChange={(e) => setDraft({...draft, action: e.target.value})}
                            >
                                <option value="download">下载到目录</option>
                                <option value="notify">只记命中（不下载）</option>
                            </select>
                        </label>
                        {draft.action === "download" && (
                            <label className="rule-field rule-field-wide">
                                <span>下载目录（留空用设置里的默认目录）</span>
                                <div className="rule-dir">
                                    <input
                                        className="input"
                                        value={draft.targetDir}
                                        placeholder={defaultDir || "默认下载目录"}
                                        onChange={(e) => setDraft({...draft, targetDir: e.target.value})}
                                    />
                                    <button className="btn btn-ghost btn-sm" onClick={() => void chooseDir()}>
                                        选择
                                    </button>
                                </div>
                            </label>
                        )}
                        <label className="rule-field rule-field-sm">
                            <span>启用</span>
                            <input
                                type="checkbox"
                                checked={draft.enabled}
                                onChange={(e) => setDraft({...draft, enabled: e.target.checked})}
                            />
                        </label>
                    </div>

                    <div className="rule-draft-actions">
                        <button className="btn btn-ghost btn-sm" onClick={() => setDraft(null)} disabled={busy}>
                            取消
                        </button>
                        <button className="btn btn-primary btn-sm" onClick={() => void save()} disabled={busy}>
                            {busy ? "保存中…" : "保存"}
                        </button>
                    </div>
                </div>
            )}

            <div className="rule-list">
                {list.length === 0 && !draft && (
                    <div className="empty library-empty">
                        <div>还没有规则</div>
                        <div className="hint">
                            点「新建规则」，选一个会话，填关键词（可留空），保存后每分钟自动巡检一次新消息。
                        </div>
                    </div>
                )}
                {list.map((r) => (
                    <div key={r.id} className={r.enabled ? "rule-card" : "rule-card is-off"}>
                        <label className="rule-check" title={r.enabled ? "已启用" : "已停用"}>
                            <input type="checkbox" checked={r.enabled} onChange={() => void toggle(r)} />
                        </label>
                        <div className="rule-main">
                            <div className="rule-name">
                                {r.name}
                                <span className="badge">{r.chatName || `会话 ${r.chatId}`}</span>
                                <span className="badge">
                                    {r.action === "notify" ? "只记录" : "下载"}
                                </span>
                                {r.action !== "notify" && r.targetDir && (
                                    <span className="badge" title={r.targetDir}>
                                        {r.targetDir.split(/[\\/]/).filter(Boolean).pop()}
                                    </span>
                                )}
                            </div>
                            <div className="rule-cond muted">{condText(r)}</div>
                            <div className="rule-meta muted">
                                {r.lastRun > 0 ? `上次巡检 ${formatTime(r.lastRun)}` : "还没跑过"}
                                {" · "}累计命中 {r.hits}
                                {r.lastSeenId > 0 && ` · 水位 #${r.lastSeenId}`}
                            </div>
                        </div>
                        <div className="rule-actions">
                            <button className="btn btn-ghost btn-sm" disabled={busy} onClick={() => void run(r, false)}>
                                巡检
                            </button>
                            <button className="btn btn-ghost btn-sm" disabled={busy} onClick={() => void run(r, true)} title="忽略水位，扫最近一页，验证条件写得对不对">
                                试跑
                            </button>
                            <button className="btn btn-ghost btn-sm" onClick={() => startEdit(r)}>
                                编辑
                            </button>
                            <button className="btn btn-ghost btn-sm" onClick={() => void remove(r)}>
                                删除
                            </button>
                        </div>
                    </div>
                ))}
            </div>

            <div className="rule-hits-header">
                <span>最近命中</span>
                <select
                    className="input library-select library-select-sm"
                    value={hitsRule}
                    onChange={(e) => {
                        const v = Number(e.target.value);
                        setHitsRule(v);
                        void refreshHits(v);
                    }}
                >
                    <option value={0}>全部规则</option>
                    {list.map((r) => (
                        <option key={r.id} value={r.id}>
                            {r.name}
                        </option>
                    ))}
                </select>
            </div>
            <div className="rule-hits">
                {hits.length === 0 && <div className="muted rule-hits-empty">还没有命中记录</div>}
                {hits.map((h) => (
                    <div key={h.id} className="rule-hit-row">
                        <span className="rule-hit-time muted">{formatTime(h.createdAt)}</span>
                        <span className="rule-hit-rule">{h.ruleName || `规则 ${h.ruleId}`}</span>
                        <span className="rule-hit-name" title={h.fileName}>
                            {h.fileName || `消息 #${h.messageId}`}
                        </span>
                        <span className="muted">{formatSize(h.size)}</span>
                        <span className={h.status === "ok" ? "badge badge-done" : "badge badge-dup"}>
                            {h.status === "ok" ? "已处理" : "失败"}
                        </span>
                        {h.detail && (
                            <span className="rule-hit-detail muted" title={h.detail}>
                                {h.detail}
                            </span>
                        )}
                    </div>
                ))}
            </div>
        </div>
    );
}
