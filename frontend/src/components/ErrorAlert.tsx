import {useState} from "react";
import {dialogs, localapi} from "../api";
import {errorParts} from "../utils";

/** 错误码 → 一句话处置建议。没收录的给通用建议，不空着。 */
const ADVICE: Record<string, string> = {
    network: "检查网络 / 代理是否可用，Telegram 是否连得上；重试前可以先暂停再继续。",
    not_logged_in: "会话已失效，请到「设置 → 退出登录」后重新登录。",
    auth_failed: "验证码或两步验证密码不对，重新走一次登录。",
    auth_cancelled: "上一次登录被取消，重新发起登录即可。",
    not_found: "目标会话 / 消息 / 文件已不存在，可能被删除或撤回；换一条消息重试。",
    invalid_argument: "参数不合法（目录、消息 ID、文件选择），改一下再试。",
    io: "本地文件读写失败：检查下载目录是否存在、是否有写权限、磁盘是否还有空间。",
    storage: "本地会话库 / 历史库异常：确认没有别的进程独占 kv.db，再重启客户端。",
    busy: "同一操作正在进行中，等它结束或先取消，再来一次。",
    canceled: "操作已被取消；需要的话重新发起。",
    unknown: "没有归到已知分类，先看下面的原始文案与日志。",
};

function advice(code: string): string {
    return ADVICE[code] ?? ADVICE.unknown;
}

function dirOf(path: string): string {
    const i = Math.max(path.lastIndexOf("\\"), path.lastIndexOf("/"));
    return i > 0 ? path.slice(0, i) : path;
}

interface Props {
    /** 已经拼好错误码的文案（`文案（code）`，见 utils.errorMessage）。 */
    text?: string;
    /** 面向用户的中文文案（与 text 二选一）。 */
    message?: string;
    /** 错误分类码（服务端 ErrorPayload.code / 任务 errorCode）。 */
    code?: string;
    /** 行内紧凑样式（任务卡里用）。 */
    compact?: boolean;
    onClose?: () => void;
}

/**
 * ErrorAlert 是统一的错误展示条：文案 + 错误码 + 「详情 / 日志」入口。
 *
 * 约定（见 docs/SKILL.md「异常展示」）：
 * - 永远不出现空白：文案为空时回退成「未知错误」，并贴出错误码；
 * - 错误码单独渲染成可复制的标签，排查时不用从中文里猜分类；
 * - 详情里有处置建议、时间、日志目录，日志目录通过只读接口的 logPath 现取。
 */
export function ErrorAlert({text, message, code, compact, onClose}: Props) {
    const [open, setOpen] = useState(false);
    const [logPath, setLogPath] = useState("");
    const [logErr, setLogErr] = useState("");
    const [copied, setCopied] = useState(false);
    const parts = errorParts(text ?? message ?? "");
    const raw = text ? parts.message : message ?? "";
    const label = raw?.trim() || "未知错误（没有拿到具体原因）";
    const tag = (code || parts.code || "").trim();

    const openDetails = async () => {
        const next = !open;
        setOpen(next);
        if (!next || logPath || logErr) {
            return;
        }
        try {
            const s = await localapi.status();
            setLogPath(s?.logPath ?? "");
            if (!s?.logPath) {
                setLogErr("没有拿到日志路径（只读接口未初始化）");
            }
        } catch (err) {
            setLogErr(err instanceof Error ? err.message : "读取日志路径失败");
        }
    };

    const openLogDir = async () => {
        try {
            if (logPath) {
                await dialogs.openDirectory(dirOf(logPath));
            }
        } catch (err) {
            setLogErr(err instanceof Error ? err.message : "打开日志目录失败");
        }
    };

    const copyAll = async () => {
        const body = [tag ? `[${tag}]` : "", label, logPath ? `日志：${logPath}` : ""]
            .filter(Boolean)
            .join("\n");
        try {
            await navigator.clipboard.writeText(body);
            setCopied(true);
            window.setTimeout(() => setCopied(false), 1500);
        } catch {
            setCopied(false);
        }
    };

    return (
        <div className={compact ? "err-bar err-bar-compact" : "err-bar"} role="alert">
            <div className="err-line">
                <span className="err-ico" aria-hidden="true">⚠</span>
                <span className="err-msg">{label}</span>
                {tag && <code className="err-code" title="错误码">{tag}</code>}
                <span className="err-actions">
                    <button type="button" className="err-link" onClick={openDetails}>
                        {open ? "收起" : "详情 / 日志"}
                    </button>
                    {onClose && (
                        <button type="button" className="err-link" onClick={onClose}>
                            关闭
                        </button>
                    )}
                </span>
            </div>
            {open && (
                <div className="err-detail">
                    <div className="err-row">
                        <span className="err-key">错误码</span>
                        <code className="err-code">{tag || "unknown"}</code>
                    </div>
                    <div className="err-row">
                        <span className="err-key">原始文案</span>
                        <span className="err-val">{label}</span>
                    </div>
                    <div className="err-row">
                        <span className="err-key">怎么处理</span>
                        <span className="err-val">{advice(tag)}</span>
                    </div>
                    <div className="err-row">
                        <span className="err-key">日志</span>
                        <span className="err-val">
                            {logPath || logErr || "读取中…"}
                        </span>
                    </div>
                    <div className="err-detail-actions">
                        <button type="button" className="btn btn-ghost btn-sm" onClick={openLogDir} disabled={!logPath}>
                            打开日志目录
                        </button>
                        <button type="button" className="btn btn-ghost btn-sm" onClick={copyAll}>
                            {copied ? "已复制" : "复制全文"}
                        </button>
                    </div>
                </div>
            )}
        </div>
    );
}
