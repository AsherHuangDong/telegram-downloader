// 登录页：提供 Desktop Session 导入与手机号验证码两种登录方式。
import {useEffect, useState} from "react";
import {auth, ApiError} from "../api";
import type {DesktopAccount, LoginState} from "../api";

type Mode = "choose" | "desktop" | "phone" | "code" | "password";

export function LoginPage({onLoggedIn}: {onLoggedIn: () => void}) {
    const [mode, setMode] = useState<Mode>("choose");
    const [state, setState] = useState<LoginState | null>(null);
    const [error, setError] = useState("");
    const [busy, setBusy] = useState(false);

    // Desktop 导入
    const [desktopDirs, setDesktopDirs] = useState<string[]>([]);
    const [desktopDir, setDesktopDir] = useState("");
    const [passcode, setPasscode] = useState("");
    const [accounts, setAccounts] = useState<DesktopAccount[]>([]);

    // 手机号登录
    const [phone, setPhone] = useState("");
    const [code, setCode] = useState("");
    const [password, setPassword] = useState("");

    // 轮询登录状态（登录流程在后台推进，前端靠状态快照驱动界面）。
    useEffect(() => {
        let cancelled = false;

        const poll = async () => {
            try {
                const s = await auth.loginState();
                if (cancelled) {
                    return;
                }
                setState((prev) =>
                    prev?.stage === s.stage &&
                    prev?.message === s.message &&
                    prev?.hint === s.hint &&
                    prev?.userId === s.userId &&
                    prev?.username === s.username
                        ? prev
                        : s
                );

                if (s.stage === "success") {
                    onLoggedIn();
                    return;
                }
                if (s.stage === "code") {
                    setMode("code");
                } else if (s.stage === "password") {
                    setMode("password");
                } else if (s.stage === "failed") {
                    setError(s.message);
                    setMode("choose");
                }
            } catch {
                // 状态查询失败不致命，下次轮询会重试。
            }
        };

        poll();
        const timer = setInterval(poll, 800);
        return () => {
            cancelled = true;
            clearInterval(timer);
        };
    }, [onLoggedIn]);

    // 首次进入时探测本机 Telegram Desktop 目录。
    useEffect(() => {
        auth.detectDesktop()
            .then((dirs) => {
                setDesktopDirs(dirs);
                if (dirs.length > 0) {
                    setDesktopDir(dirs[0]);
                }
            })
            .catch(() => {
                /* 未安装 Telegram Desktop 时忽略 */
            });
    }, []);

    const handleError = (err: unknown) => {
        setError(err instanceof ApiError ? err.message : String(err));
        setBusy(false);
    };

    const loadAccounts = async () => {
        setBusy(true);
        setError("");
        try {
            const list = (await auth.desktopAccounts(desktopDir, passcode)) ?? [];
            setAccounts(list);
        } catch (err) {
            handleError(err);
        } finally {
            setBusy(false);
        }
    };

    const importAccount = async (userId: number) => {
        setBusy(true);
        setError("");
        try {
            await auth.importDesktop(desktopDir, userId, passcode);
            onLoggedIn();
        } catch (err) {
            handleError(err);
        } finally {
            setBusy(false);
        }
    };

    const startPhone = async () => {
        setBusy(true);
        setError("");
        try {
            await auth.startPhoneLogin();
            setMode("phone");
        } catch (err) {
            handleError(err);
        } finally {
            setBusy(false);
        }
    };

    const submitPhone = async () => {
        setBusy(true);
        setError("");
        try {
            await auth.submitPhone(phone);
        } catch (err) {
            handleError(err);
        } finally {
            setBusy(false);
        }
    };

    const submitCode = async () => {
        setBusy(true);
        setError("");
        try {
            await auth.submitCode(code);
        } catch (err) {
            handleError(err);
        } finally {
            setBusy(false);
        }
    };

    const submitPassword = async () => {
        setBusy(true);
        setError("");
        try {
            await auth.submitPassword(password);
        } catch (err) {
            handleError(err);
        } finally {
            setBusy(false);
        }
    };

    const cancel = async () => {
        await auth.cancelLogin();
        setMode("choose");
        setError("");
        setState(null);
    };

    return (
        <div className="login-page">
            <div className="login-card">
                <div className="login-header">
                    <div className="login-logo">⬇</div>
                    <h1>Telegram 下载管理器</h1>
                    <p className="login-sub">选择一种方式登录你的 Telegram 账号</p>
                </div>

                {error && <div className="alert alert-error">{error}</div>}

                {mode === "choose" && (
                    <div className="login-methods">
                        <button
                            className="method-card"
                            disabled={busy}
                            onClick={() => {
                                setMode("desktop");
                                if (desktopDirs.length === 0) {
                                    setError(
                                        "未探测到 Telegram Desktop 数据目录，请手动填写路径"
                                    );
                                }
                            }}
                        >
                            <span className="method-icon">🖥</span>
                            <span className="method-title">导入桌面端会话</span>
                            <span className="method-desc">
                                读取本机 Telegram Desktop 的 tdata，无需验证码，最省事
                            </span>
                        </button>

                        <button
                            className="method-card"
                            disabled={busy}
                            onClick={startPhone}
                        >
                            <span className="method-icon">📱</span>
                            <span className="method-title">手机号验证码登录</span>
                            <span className="method-desc">
                                输入手机号，接收 Telegram 下发的验证码
                            </span>
                        </button>
                    </div>
                )}

                {mode === "desktop" && (
                    <div className="login-form">
                        <label className="field">
                            <span className="field-label">
                                Telegram Desktop 数据目录
                            </span>
                            {desktopDirs.length > 0 && (
                                <div className="dir-picker">
                                    {desktopDirs.map((dir) => (
                                        <button
                                            key={dir}
                                            className={
                                                dir === desktopDir
                                                    ? "dir-chip active"
                                                    : "dir-chip"
                                            }
                                            onClick={() => setDesktopDir(dir)}
                                        >
                                            {dir}
                                        </button>
                                    ))}
                                </div>
                            )}
                            <input
                                className="input"
                                value={desktopDir}
                                placeholder="C:\Users\xxx\AppData\Roaming\Telegram Desktop"
                                onChange={(e) => setDesktopDir(e.target.value)}
                            />
                        </label>

                        <label className="field">
                            <span className="field-label">
                                本地口令（未设置则留空）
                            </span>
                            <input
                                className="input"
                                type="password"
                                value={passcode}
                                onChange={(e) => setPasscode(e.target.value)}
                            />
                        </label>

                        {accounts.length === 0 ? (
                            <button
                                className="btn btn-primary"
                                disabled={busy || !desktopDir}
                                onClick={loadAccounts}
                            >
                                {busy ? "读取中…" : "读取账号列表"}
                            </button>
                        ) : (
                            <div className="account-list">
                                <div className="account-list-title">
                                    选择要导入的账号
                                </div>
                                {accounts.map((acc) => (
                                    <button
                                        key={acc.userId}
                                        className="account-item"
                                        disabled={busy}
                                        onClick={() => importAccount(acc.userId)}
                                    >
                                        <span>用户 {acc.userId}</span>
                                        <span className="account-dc">
                                            DC {acc.mainDc}
                                        </span>
                                    </button>
                                ))}
                            </div>
                        )}

                        <button
                            className="btn btn-ghost"
                            onClick={() => setMode("choose")}
                        >
                            返回
                        </button>
                    </div>
                )}

                {mode === "phone" && (
                    <div className="login-form">
                        <label className="field">
                            <span className="field-label">
                                手机号（含国家区号）
                            </span>
                            <input
                                className="input"
                                value={phone}
                                placeholder="+8613800000000"
                                autoFocus
                                onChange={(e) => setPhone(e.target.value)}
                                onKeyDown={(e) => {
                                    if (e.key === "Enter") {
                                        submitPhone();
                                    }
                                }}
                            />
                        </label>
                        {state?.hint && (
                            <div className="hint">{state.hint}</div>
                        )}
                        <button
                            className="btn btn-primary"
                            disabled={busy || !phone}
                            onClick={submitPhone}
                        >
                            {busy ? "提交中…" : "发送验证码"}
                        </button>
                        <button className="btn btn-ghost" onClick={cancel}>
                            取消
                        </button>
                    </div>
                )}

                {mode === "code" && (
                    <div className="login-form">
                        <label className="field">
                            <span className="field-label">验证码</span>
                            <input
                                className="input"
                                value={code}
                                placeholder="请输入 Telegram 验证码"
                                autoFocus
                                onChange={(e) => setCode(e.target.value)}
                                onKeyDown={(e) => {
                                    if (e.key === "Enter") {
                                        submitCode();
                                    }
                                }}
                            />
                        </label>
                        {state?.hint && (
                            <div className="hint">{state.hint}</div>
                        )}
                        <button
                            className="btn btn-primary"
                            disabled={busy || !code}
                            onClick={submitCode}
                        >
                            {busy ? "验证中…" : "验证"}
                        </button>
                        <button className="btn btn-ghost" onClick={cancel}>
                            取消
                        </button>
                    </div>
                )}

                {mode === "password" && (
                    <div className="login-form">
                        <label className="field">
                            <span className="field-label">两步验证密码</span>
                            <input
                                className="input"
                                type="password"
                                value={password}
                                autoFocus
                                onChange={(e) => setPassword(e.target.value)}
                                onKeyDown={(e) => {
                                    if (e.key === "Enter") {
                                        submitPassword();
                                    }
                                }}
                            />
                        </label>
                        <button
                            className="btn btn-primary"
                            disabled={busy || !password}
                            onClick={submitPassword}
                        >
                            {busy ? "验证中…" : "完成登录"}
                        </button>
                        <button className="btn btn-ghost" onClick={cancel}>
                            取消
                        </button>
                    </div>
                )}
            </div>
        </div>
    );
}
