// 设置页：下载目录、并发、限速与目录组织方式。
//
// 这里的改动会立即作用到之后发起的下载任务（不影响正在下载的任务），
// 因为 Manager 的并发/限速都是运行期可读的配置。
import {useEffect, useState} from "react";
import {dialogs, localapi, settings} from "../api";
import type {Settings} from "../api";
import type * as localapiModels from "../../bindings/github.com/pczx/telegram-downloader/internal/localapi/models";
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
    // 只读接口的运行状态（端口 / 已响应次数）：不放进 Settings，属于运行期信息。
    const [apiStatus, setApiStatus] = useState<localapiModels.Status | null>(null);

    const loadStatus = async () => {
        try {
            setApiStatus(await localapi.status());
        } catch {
            // 状态查不到不影响设置页本身，保持上一次的值。
        }
    };

    const load = async () => {
        setError("");
        try {
            const v = await settings.get();
            setCurrent(v);
            setDraft(v);
            void loadStatus();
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
            // 开关保存后接口可能刚起/刚停，刷新一次状态行。
            void loadStatus();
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

    // 只读接口状态行：跑着就说端口和已响应次数，起不来就直说原因。
    const apiLine = apiStatus?.running
        ? `正在运行 127.0.0.1:${apiStatus.port}，本次已响应 ${apiStatus.calls} 次查询`
        : apiStatus?.lastError
          ? `没能启动：${apiStatus.lastError}`
          : "未运行";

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

                <div className="settings-row">
                    <div className="settings-label">
                        <div>文件名模板</div>
                        <div className="settings-hint">
                            留空沿用原始文件名；变量有 DialogID / MessageID /
                            MessageDate / FileName / FileCaption / FileSize /
                            DownloadDate，函数有 filenamify、formatDate、upper 等（对齐
                            tdl --template）
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <input
                            className="input"
                            value={draft.template ?? ""}
                            onChange={(e) => patch({template: e.target.value})}
                            placeholder={"{ .FileName }}"}
                        />
                        <button
                            className="btn btn-ghost btn-sm"
                            onClick={() =>
                                patch({
                                    template:
                                        "{{ .DialogID }}_{{ .MessageID }}_{{ filenamify .FileName }}",
                                })
                            }
                        >
                            填入 tdl 默认模板
                        </button>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>扩展名过滤</div>
                        <div className="settings-hint">
                            白名单与黑名单只能填一个，逗号分隔；只按文件名判断（对齐 tdl -i /
                            -e）
                        </div>
                    </div>
                    <div className="settings-control settings-control-wide">
                        <input
                            className="input input-num"
                            value={draft.includeExts ?? ""}
                            onChange={(e) =>
                                patch({includeExts: e.target.value})
                            }
                            placeholder="包含：mp4,mkv"
                        />
                        <input
                            className="input input-num"
                            value={draft.excludeExts ?? ""}
                            onChange={(e) =>
                                patch({excludeExts: e.target.value})
                            }
                            placeholder="排除：jpg,png"
                        />
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>跳过同名同大小</div>
                        <div className="settings-hint">
                            目标目录已有同名（去扩展）且同大小的文件时直接跳过，不再重复下载（对齐
                            tdl --skip-same）
                        </div>
                    </div>
                    <div className="settings-control">
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={draft.skipSame ?? false}
                                onChange={(e) =>
                                    patch({skipSame: e.target.checked})
                                }
                            />
                            启用
                        </label>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>同内容只存一份（秒传）</div>
                        <div className="settings-hint">
                            同一个文件在别的会话或转发里已经下过时，不再走网络：同一磁盘上做硬链接
                            （不额外占空间），跨盘时复制；「另存为」指定的路径仍然会复制一份独立文件。
                        </div>
                    </div>
                    <div className="settings-control">
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={draft.dedupe ?? true}
                                onChange={(e) =>
                                    patch({dedupe: e.target.checked})
                                }
                            />
                            启用
                        </label>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>按内容纠正扩展名</div>
                        <div className="settings-hint">
                            下载完成后按文件头识别真实类型并改名（对齐 tdl --rewrite-ext）。
                            注意 .apk 会被识别成 .zip，这是该策略的已知副作用
                        </div>
                    </div>
                    <div className="settings-control">
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={draft.rewriteExt ?? false}
                                onChange={(e) =>
                                    patch({rewriteExt: e.target.checked})
                                }
                            />
                            启用
                        </label>
                    </div>
                </div>

                <div className="settings-row">
                    <div className="settings-label">
                        <div>本机只读查询接口（给 tgsearch 用）</div>
                        <div className="settings-hint">
                            开着时「视频追更管家」的 tgsearch 直接问下载器要搜索结果，
                            不用再复制会话库快照，也就不存在「下载器开着就查不了」。
                            只监听 127.0.0.1，每个请求都要带本次启动随机生成的 token，
                            只提供搜索这一种只读能力。默认关闭，改完立即生效，不用重启。
                        </div>
                        <div className="settings-hint">{apiLine}</div>
                    </div>
                    <div className="settings-control">
                        <label className="checkbox">
                            <input
                                type="checkbox"
                                checked={draft.localApi ?? false}
                                onChange={(e) =>
                                    patch({localApi: e.target.checked})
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