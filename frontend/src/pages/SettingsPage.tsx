// 设置页：下载目录、并发、限速与目录组织方式。
//
// 这里的改动会立即作用到之后发起的下载任务（不影响正在下载的任务），
// 因为 Manager 的并发/限速都是运行期可读的配置。
import {useEffect, useState} from "react";
import {dialogs, settings} from "../api";
import type {Settings} from "../api";
import {errorMessage} from "../utils";

export function SettingsPage({
    onSaved,
}: {
    onSaved: (next: Settings) => void;
}) {
    const [current, setCurrent] = useState<Settings | null>(null);
    const [draft, setDraft] = useState<Settings | null>(null);
    const [error, setError] = useState("");
    const [saving, setSaving] = useState(false);
    const [saved, setSaved] = useState(false);

    const load = async () => {
        setError("");
        try {
            const v = await settings.get();
            setCurrent(v);
            setDraft(v);
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    useEffect(() => {
        load();
    }, []);

    const patch = (part: Partial<Settings>) => {
        setSaved(false);
        setDraft((prev) => (prev ? {...prev, ...part} : prev));
    };

    const pickDir = async () => {
        if (!draft) {
            return;
        }
        try {
            const picked = await dialogs.chooseDirectory(
                "选择默认下载目录",
                draft.downloadDir
            );
            if (picked) {
                patch({downloadDir: picked});
            }
        } catch (err) {
            setError(errorMessage(err));
        }
    };

    const save = async () => {
        if (!draft) {
            return;
        }
        setSaving(true);
        setError("");
        try {
            const next = await settings.update(draft);
            setCurrent(next);
            setDraft(next);
            setSaved(true);
            onSaved(next);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setSaving(false);
        }
    };

    const reset = async () => {
        setSaving(true);
        setError("");
        try {
            const next = await settings.reset();
            setCurrent(next);
            setDraft(next);
            setSaved(true);
            onSaved(next);
        } catch (err) {
            setError(errorMessage(err));
        } finally {
            setSaving(false);
        }
    };

    if (!draft) {
        return (
            <div className="page settings-page">
                <div className="page-header">
                    <h2>设置</h2>
                </div>
                {error ? (
                    <div className="alert alert-error">{error}</div>
                ) : (
                    <div className="empty">正在读取设置…</div>
                )}
            </div>
        );
    }

    const dirty =
        current !== null && JSON.stringify(current) !== JSON.stringify(draft);

    return (
        <div className="page settings-page">
            <div className="page-header">
                <h2>设置</h2>
                <div className="header-actions">
                    <button
                        className="btn btn-ghost"
                        disabled={saving}
                        onClick={reset}
                    >
                        恢复默认
                    </button>
                    <button
                        className="btn btn-primary"
                        disabled={saving || !dirty}
                        onClick={save}
                    >
                        {saving ? "保存中…" : "保存"}
                    </button>
                </div>
            </div>

            {error && <div className="alert alert-error">{error}</div>}
            {saved && !dirty && (
                <div className="alert alert-ok">设置已保存，对之后发起的下载生效</div>
            )}

            <div className="settings-card">
                <div className="settings-row">
                    <div className="settings-label">
                        <div>默认下载目录</div>
                        <div className="settings-hint">
                            新建任务时预填这个目录，仍可在会话页临时更换
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <input
                            className="input"
                            value={draft.downloadDir}
                            onChange={(e) =>
                                patch({downloadDir: e.target.value})
                            }
                        />
                        <button className="btn btn-ghost" onClick={pickDir}>
                            浏览…
                        </button>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>单文件分片数</div>
                        <div className="settings-hint">
                            每个文件同时发起的取片请求数（1~16），越大越快也越容易被限流
                        </div>
                    </div>
                    <div className="settings-control">
                        <input
                            className="input input-num"
                            type="number"
                            min={1}
                            max={16}
                            value={draft.threads}
                            onChange={(e) =>
                                patch({threads: Number(e.target.value)})
                            }
                        />
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>同时下载文件数</div>
                        <div className="settings-hint">
                            队列里同时进行的文件数（1~8）
                        </div>
                    </div>
                    <div className="settings-control">
                        <input
                            className="input input-num"
                            type="number"
                            min={1}
                            max={8}
                            value={draft.fileLimit}
                            onChange={(e) =>
                                patch({fileLimit: Number(e.target.value)})
                            }
                        />
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>全局限速</div>
                        <div className="settings-hint">
                            所有任务共享的上限，0 表示不限速
                        </div>
                    </div>
                    <div className="settings-control">
                        <input
                            className="input input-num"
                            type="number"
                            min={0}
                            step={128}
                            value={draft.speedLimitKBps}
                            onChange={(e) =>
                                patch({
                                    speedLimitKBps: Number(e.target.value),
                                })
                            }
                        />
                        <span className="muted">KB/s</span>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>按会话建子目录</div>
                        <div className="settings-hint">
                            开启后文件落到「下载目录\会话名」下，避免不同会话的文件混在一起
                        </div>
                    </div>
                    <div className="settings-control">
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={draft.subfolderByChat}
                                onChange={(e) =>
                                    patch({
                                        subfolderByChat: e.target.checked,
                                    })
                                }
                            />
                            启用
                        </label>
                    </div>
                </div>
            </div>
        </div>
    );
}