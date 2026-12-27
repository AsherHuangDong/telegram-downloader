// 治理页：库体检 + 重复副本清理 + 孤儿文件清理。
//
// 数据都来自本地库和下载目录本身，不联网：
// - 统计：索引里有多少条、磁盘上还占多少、有多少记录已经找不到文件。
// - 重复副本：同一份文件（document_id）被下了多次，留一份就够。
// - 孤儿文件：下载目录里有、但库里没有任何记录的文件（手动放进去的、旧任务残留的）。
import {useCallback, useEffect, useState} from "react";
import {Events} from "@wailsio/runtime";
import {dialogs, governance, settings} from "../api";
import type {Analysis, CleanResult, DupGroup, GovernanceRunRecord, Settings} from "../api";
import {errorMessage, formatDateTime, formatSize, formatTime} from "../utils";

/** 可选巡检间隔（小时）。 */
const INTERVAL_OPTIONS = [3, 6, 12, 24] as const;

/** cleanSummary 把一次清理结果说成一句话。 */
function cleanSummary(what: string, res: CleanResult): string {
    let line = `${what}：删掉 ${res.removed} 个文件，释放 ${formatSize(res.freed)}`;
    if (res.dropped > 0) {
        line += `，同步清掉 ${res.dropped} 条记录`;
    }
    if (res.failed && res.failed.length > 0) {
        line += `；${res.failed.length} 个没处理（${res.failed[0]}）`;
    }
    return line;
}

export function GovernancePage() {
    const [data, setData] = useState<Analysis | null>(null);
    const [runs, setRuns] = useState<GovernanceRunRecord[]>([]);
    const [conf, setConf] = useState<Settings | null>(null);
    const [loading, setLoading] = useState(false);
    const [busy, setBusy] = useState("");
    const [error, setError] = useState("");
    const [notice, setNotice] = useState("");
    // 重复副本：每组默认留最新一份，其余打勾待删。
    const [dupKeep, setDupKeep] = useState<Record<number, string>>({});
    // 孤儿文件：勾选的路径。
    const [orphanSel, setOrphanSel] = useState<Record<string, boolean>>({});

    /** applyData 把一次体检结果铺到界面上（保留已选的保留项，没变化就沿用）。 */
    const applyData = useCallback((res: Analysis) => {
        setData(res);
        setDupKeep((prev) => {
            const keep: Record<number, string> = {};
            for (const g of res.groups ?? []) {
                const copies = g.copies ?? [];
                if (copies.length === 0) {
                    continue;
                }
                const has = prev[g.docId] && copies.some((c) => c.path === prev[g.docId]);
                // 用户选过、且那一份还在 → 沿用；否则默认留最新一份。
                keep[g.docId] = has ? prev[g.docId] : copies[copies.length - 1].path;
            }
            return keep;
        });
        // 已经不存在的孤儿文件从勾选里去掉，避免删的时候报一堆失败。
        setOrphanSel((prev) => {
            const alive = new Set((res.orphans ?? []).map((o) => o.path));
            const next: Record<string, boolean> = {};
            for (const [k, v] of Object.entries(prev)) {
                if (v && alive.has(k)) {
                    next[k] = true;
                }
            }
            return next;
        });
    }, []);

    const loadRuns = useCallback(async () => {
        try {
            setRuns((await governance.runs(20)) ?? []);
        } catch {
            // 巡检历史读不到不影响体检结果，静默即可。
        }
    }, []);

    const analyze = async () => {
        setLoading(true);
        setError("");
        try {
            applyData(await governance.analyze());
            await loadRuns();
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setLoading(false);
        }
    };

    // 首次进页面：先看定时巡检有没有跑过，有就直接用缓存结果（不重复扫盘）。
    useEffect(() => {
        let alive = true;
        void (async () => {
            try {
                const cached = await governance.last();
                if (!alive) {
                    return;
                }
                if (cached) {
                    applyData(cached);
                } else {
                    await analyze();
                }
            } catch (err) {
                if (alive) {
                    setError(errorMessage(err));
                }
            }
            if (alive) {
                void loadRuns();
                try {
                    setConf(await settings.get());
                } catch {
                    // 设置读不到就只显示结果，不影响清理。
                }
            }
        })();
        return () => {
            alive = false;
        };
    }, [applyData, loadRuns]);

    // 后台巡检跑完会推事件：页面开着就实时刷新。
    useEffect(() => {
        const cancel = Events.On("governance:run", (event: any) => {
            const res = event.data as Analysis;
            if (res?.stats) {
                applyData(res);
                void loadRuns();
            }
        });
        return () => {
            cancel();
        };
    }, [applyData, loadRuns]);

    /** saveConf 改设置（开关 / 间隔），失败就回滚提示。 */
    const saveConf = async (patch: Partial<Settings>) => {
        if (!conf) {
            return;
        }
        const next = {...conf, ...patch};
        setConf(next);
        try {
            const saved = await settings.update(next);
            setConf(saved);
        } catch (err) {
            setError(errorMessage(err));
            try {
                setConf(await settings.get());
            } catch {
                // 读不回来就保持用户看到的选择，下次进页面会重新读。
            }
        }
    };

    const cleanGroup = async (group: DupGroup) => {
        const keep = dupKeep[group.docId] ?? "";
        if (!keep) {
            setError("先选要保留哪一份");
            return;
        }
        const others = (group.copies ?? []).filter((c) => c.path !== keep);
        if (others.length === 0) {
            return;
        }
        const ok = window.confirm(
            `留下这一份：\n${keep}\n\n永久删除另外 ${others.length} 份（不进回收站）：\n` +
                others.map((c) => c.path).join("\n")
        );
        if (!ok) {
            return;
        }
        setBusy(`dup-${group.docId}`);
        setError("");
        setNotice("");
        try {
            const res = await governance.deleteDuplicates(group.docId, keep);
            setNotice(cleanSummary("清理重复副本", res));
            await analyze();
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setBusy("");
        }
    };

    const cleanOrphans = async () => {
        const paths = Object.keys(orphanSel).filter((p) => orphanSel[p]);
        if (paths.length === 0) {
            return;
        }
        const ok = window.confirm(
            `永久删除 ${paths.length} 个没有记录的文件（不进回收站）？\n` +
                paths.slice(0, 5).join("\n") +
                (paths.length > 5 ? `\n… 另有 ${paths.length - 5} 个` : "")
        );
        if (!ok) {
            return;
        }
        setBusy("orphan");
        setError("");
        setNotice("");
        try {
            const res = await governance.deleteOrphans(paths);
            setNotice(cleanSummary("清理孤儿文件", res));
            await analyze();
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setBusy("");
        }
    };

    const stats = data?.stats;
    const groups = data?.groups ?? [];
    const orphans = data?.orphans ?? [];
    const orphanBytes = data?.orphanBytes ?? 0;
    const allOrphansSelected =
        orphans.length > 0 && orphans.every((o) => orphanSel[o.path]);
    const selectedOrphanBytes = orphans
        .filter((o) => orphanSel[o.path])
        .reduce((sum, o) => sum + o.size, 0);

    return (
        <div className="page governance-page">
            <div className="page-header">
                <div className="header-title">
                    <h2>治理</h2>
                    <span className="muted">
                        {data ? `体检于 ${formatDateTime(data.at)}` : "还没体检"}
                    </span>
                </div>
                <div className="header-actions">
                    <button
                        className="btn btn-primary btn-sm"
                        disabled={loading}
                        onClick={() => void analyze()}
                    >
                        {loading ? "体检中…" : "重新体检"}
                    </button>
                </div>
            </div>

            {error && <div className="alert alert-error">{error}</div>}
            {notice && !error && <div className="alert alert-info">{notice}</div>}

            <div className="gov-cards">
                <div className="gov-card">
                    <div className="gov-card-label">本地索引</div>
                    <div className="gov-card-value">
                        {(stats?.indexEntries ?? 0).toLocaleString()} 条
                    </div>
                    <div className="gov-card-sub">
                        {formatSize(stats?.indexBytes ?? 0)}
                    </div>
                </div>
                <div className="gov-card">
                    <div className="gov-card-label">磁盘上已下载</div>
                    <div className="gov-card-value">
                        {(stats?.downloadedFiles ?? 0).toLocaleString()} 份
                    </div>
                    <div className="gov-card-sub">
                        {formatSize(stats?.downloadedBytes ?? 0)}
                    </div>
                </div>
                <div className="gov-card gov-card-warn">
                    <div className="gov-card-label">重复副本可回收</div>
                    <div className="gov-card-value">
                        {(stats?.dupGroups ?? 0).toLocaleString()} 组
                    </div>
                    <div className="gov-card-sub">
                        {formatSize(stats?.reclaimableBytes ?? 0)}
                    </div>
                </div>
                <div className="gov-card">
                    <div className="gov-card-label">记录有、文件已不在</div>
                    <div className="gov-card-value">
                        {(stats?.missingFiles ?? 0).toLocaleString()} 条
                    </div>
                    <div className="gov-card-sub">片库里可重新下载</div>
                </div>
            </div>

            <div className="gov-auto">
                <label className="gov-switch">
                    <input
                        type="checkbox"
                        checked={conf?.governanceAuto ?? true}
                        disabled={!conf}
                        onChange={(e) =>
                            void saveConf({governanceAuto: e.target.checked})
                        }
                    />
                    <span>定时巡检</span>
                </label>
                <select
                    className="input library-select library-select-sm"
                    value={conf?.governanceIntervalHours ?? 6}
                    disabled={!conf || !(conf?.governanceAuto ?? true)}
                    onChange={(e) =>
                        void saveConf({
                            governanceIntervalHours: Number(e.target.value),
                        })
                    }
                    title="多久跑一次巡检"
                >
                    {INTERVAL_OPTIONS.map((h) => (
                        <option key={h} value={h}>
                            每 {h} 小时
                        </option>
                    ))}
                </select>
                <span className="muted">
                    定时巡检只读：扫库和下载目录，发现新的重复/孤儿才提醒，不会动任何文件。
                </span>
            </div>

            <section className="gov-section">
                <div className="gov-section-head">
                    <h3>重复副本</h3>
                    <span className="muted">
                        同一份文件被下了多次，留一份即可；删掉的是文件本身，永久删除。
                    </span>
                </div>
                <div className="gov-body">
                    {groups.length === 0 && !loading && (
                        <div className="gov-empty">没有重复副本，磁盘很干净。</div>
                    )}
                    {groups.map((g) => {
                        const copies = g.copies ?? [];
                        const keep = dupKeep[g.docId] ?? "";
                        const others = copies.filter((c) => c.path !== keep);
                        return (
                            <div key={g.docId} className="gov-group">
                                <div className="gov-group-head">
                                    <span className="gov-group-title">
                                        文件 {g.docId} · {formatSize(g.size)} · {copies.length} 份
                                    </span>
                                    <span className="muted">
                                        可回收 {formatSize(g.reclaimable)}
                                    </span>
                                    <button
                                        className="btn btn-ghost btn-sm"
                                        disabled={
                                            busy === `dup-${g.docId}` ||
                                            others.length === 0 ||
                                            !keep
                                        }
                                        onClick={() => void cleanGroup(g)}
                                    >
                                        {busy === `dup-${g.docId}`
                                            ? "清理中…"
                                            : copies.length < 2
                                              ? "只剩一份"
                                              : `保留所选，删其余 ${others.length} 份`}
                                    </button>
                                </div>
                                <div className="gov-copies">
                                    {copies.map((c) => (
                                        <label
                                            key={c.path}
                                            className={
                                                "gov-copy" +
                                                (c.path === keep ? " gov-copy-keep" : "")
                                            }
                                            title={c.path}
                                        >
                                            <input
                                                type="radio"
                                                name={`keep-${g.docId}`}
                                                checked={c.path === keep}
                                                onChange={() =>
                                                    setDupKeep((prev) => ({
                                                        ...prev,
                                                        [g.docId]: c.path,
                                                    }))
                                                }
                                            />
                                            <span className="gov-copy-name">
                                                {c.savedAs || c.path}
                                            </span>
                                            <span className="muted gov-copy-meta">
                                                {c.chatName}
                                                {c.chatName && " · "}
                                                {formatDateTime(c.createdAt)}
                                                {!c.exists && " · 文件已不在"}
                                            </span>
                                            <button
                                                className="btn btn-ghost btn-xs"
                                                onClick={(e) => {
                                                    e.preventDefault();
                                                    void dialogs
                                                        .revealFile(c.path)
                                                        .catch((err) =>
                                                            setError(errorMessage(err))
                                                        );
                                                }}
                                            >
                                                定位
                                            </button>
                                        </label>
                                    ))}
                                </div>
                            </div>
                        );
                    })}
                </div>
            </section>

            <section className="gov-section">
                <div className="gov-section-head">
                    <h3>孤儿文件</h3>
                    <span className="muted">
                        下载目录里存在、但库里没有任何记录的文件
                        {data?.dir ? ` · 扫的是 ${data.dir}` : ""}
                        {data?.truncated ? "（结果已截断）" : ""}
                        {data ? ` · 扫了 ${data.scanned.toLocaleString()} 个文件` : ""}
                    </span>
                </div>
                <div className="gov-body">
                    {orphans.length === 0 && !loading && (
                        <div className="gov-empty">
                            {data?.dir
                                ? "下载目录里没有孤儿文件。"
                                : "还没设置下载目录，先在「设置」里选一个。"}
                        </div>
                    )}
                    {orphans.length > 0 && (
                        <div className="gov-orphan-bar">
                            <label className="library-check">
                                <input
                                    type="checkbox"
                                    checked={allOrphansSelected}
                                    onChange={() =>
                                        setOrphanSel(
                                            allOrphansSelected
                                                ? {}
                                                : Object.fromEntries(
                                                      orphans.map((o) => [o.path, true])
                                                  )
                                        )
                                    }
                                />
                                <span>全选</span>
                            </label>
                            <span className="muted">
                                已选 {Object.values(orphanSel).filter(Boolean).length} 个 ·{" "}
                                {formatSize(selectedOrphanBytes)} · 共{" "}
                                {formatSize(orphanBytes)}
                            </span>
                            <button
                                className="btn btn-primary btn-sm"
                                disabled={
                                    busy === "orphan" ||
                                    Object.values(orphanSel).filter(Boolean).length === 0
                                }
                                onClick={() => void cleanOrphans()}
                            >
                                {busy === "orphan" ? "清理中…" : "永久删除所选"}
                            </button>
                        </div>
                    )}
                    {orphans.map((o) => (
                        <label key={o.path} className="gov-orphan" title={o.path}>
                            <input
                                type="checkbox"
                                checked={Boolean(orphanSel[o.path])}
                                onChange={() =>
                                    setOrphanSel((prev) => ({
                                        ...prev,
                                        [o.path]: !prev[o.path],
                                    }))
                                }
                            />
                            <span className="gov-copy-name">{o.path}</span>
                            <span className="muted gov-copy-meta">
                                {formatSize(o.size)} · {formatDateTime(o.modTime)}
                            </span>
                        </label>
                    ))}
                </div>
            </section>
            <section className="gov-section">
                <div className="gov-section-head">
                    <h3>巡检记录</h3>
                    <span className="muted">
                        最近 20 次（手动点「重新体检」与后台定时巡检都算）
                    </span>
                </div>
                <div className="gov-body">
                    {runs.length === 0 && (
                        <div className="gov-empty">还没有巡检记录。</div>
                    )}
                    {runs.map((r) => (
                        <div key={r.id} className="gov-run">
                            <span className="gov-run-at">{formatTime(r.at)}</span>
                            <span className={r.manual ? "badge" : "badge badge-done"}>
                                {r.manual ? "手动" : "定时"}
                            </span>
                            <span className="muted gov-run-meta">
                                重复 {r.dupGroups} 组（可回收 {formatSize(r.reclaimableBytes)}）
                                · 孤儿 {r.orphans} 个 · 丢失 {r.missingFiles} 条 · 扫{" "}
                                {r.scanned} 个文件
                            </span>
                        </div>
                    ))}
                </div>
            </section>
        </div>
    );
}