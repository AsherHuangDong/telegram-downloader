import {useCallback, useEffect, useState} from "react";
import {Events} from "@wailsio/runtime";
import {DlProgress} from "../bindings/events";
import {auth, batch, downloads, settings} from "./api";
import type {Chat, ItemSpec, Settings, Task} from "./api";
import {LoginPage} from "./pages/LoginPage";
import {ChatListPage} from "./pages/ChatListPage";
import {MessagePage} from "./pages/MessagePage";
import {TasksPage} from "./pages/TasksPage";
import {HistoryPage} from "./pages/HistoryPage";
import {SettingsPage} from "./pages/SettingsPage";
import {LinkPage} from "./pages/LinkPage";
import {SendPage} from "./pages/SendPage";
import {errorMessage, formatSize} from "./utils";

type Tab = "chats" | "tasks" | "history" | "tools" | "send" | "settings";

interface DownloadPayload {
    task: Task;
    file?: {
        taskId: string;
        messageId: number;
        name: string;
        path: string;
        downloaded: number;
        total: number;
        speed: number;
        eta: number;
        status: string;
        error: string;
    };
}

function App() {
    const [loggedIn, setLoggedIn] = useState(false);
    const [checking, setChecking] = useState(true);
    const [tab, setTab] = useState<Tab>("chats");
    // 左侧菜单默认收起，点 ☰ 才展开。
    const [menuOpen, setMenuOpen] = useState(false);
    const [chat, setChat] = useState<Chat | null>(null);
    // 从全局搜索结果跳进会话时要定位的消息 ID。
    const [jumpMessageId, setJumpMessageId] = useState(0);
    const [tasks, setTasks] = useState<Task[]>([]);
    const [toast, setToast] = useState("");
    const [clock, setClock] = useState("");
    // 设置里的默认下载目录，作为会话页的初始目录。
    const [defaultDir, setDefaultDir] = useState("");

    // 启动时检查登录状态。
    useEffect(() => {
        auth.status()
            .then((s) => {
                setLoggedIn(s.authorized);
            })
            .catch(() => {
                setLoggedIn(false);
            })
            .finally(() => setChecking(false));
    }, []);

    // 登录后读取一次设置，拿到默认下载目录。
    useEffect(() => {
        if (!loggedIn) {
            return;
        }
        settings
            .get()
            .then((s: Settings) => setDefaultDir(s.downloadDir))
            .catch(() => undefined);
    }, [loggedIn]);

    // 订阅下载进度事件。
    useEffect(() => {
        const cancel = Events.On(DlProgress, (event: any) => {
            const payload = event.data as DownloadPayload;
            if (!payload?.task) {
                return;
            }
            setTasks((prev) => {
                const idx = prev.findIndex((t) => t.id === payload.task.id);
                if (idx === -1) {
                    return [...prev, payload.task];
                }
                const next = [...prev];
                next[idx] = payload.task;
                return next;
            });

            if (payload.task.status === "completed") {
                setToast(
                    `下载完成：${payload.task.completed} 个文件 → ${payload.task.dir}`
                );
            } else if (payload.task.status === "failed") {
                setToast(`下载失败：${payload.task.error}`);
            } else if (payload.task.status === "canceled") {
                setToast("已取消下载，已下载的部分已保留，可在任务页继续");
            }
        });
        return () => {
            cancel();
        };
    }, []);

    // 订阅时钟事件。
    useEffect(() => {
        const cancel = Events.On("time", (event: any) => {
            setClock(event.data ?? "");
        });
        return () => {
            cancel();
        };
    }, []);

    // 切到任务页时拉一次全量，补齐漏掉的事件。
    useEffect(() => {
        if (tab === "tasks") {
            downloads.list()
                .then(setTasks)
                .catch(() => undefined);
        }
    }, [tab]);

    const refreshTasks = useCallback(() => {
        downloads.list()
            .then(setTasks)
            .catch((err) => setToast(errorMessage(err)));
    }, []);

    const handleLoggedIn = useCallback(() => {
        setLoggedIn(true);
        refreshTasks();
    }, [refreshTasks]);

    const handleStartDownload = useCallback(
        async (dir: string, items: ItemSpec[]) => {
            const taskId = await downloads.start(dir, items);
            setTab("tasks");
            setToast(`已创建下载任务 ${taskId}`);
            refreshTasks();
        },
        [refreshTasks]
    );

    const handleStartChat = useCallback(
        async (chatName: string, dir: string, kind: string, limit: number) => {
            const chatId = chat?.id ?? 0;
            const res = await batch.startChat(chatId, chatName, dir, kind, limit);
            setTab("tasks");
            setToast(
                `已创建整会话下载任务：${res.count} 个文件，共 ${formatSize(res.bytes)}`
            );
            refreshTasks();
        },
        [chat, refreshTasks]
    );

    const handleLogout = async () => {
        try {
            await auth.logout();
            setLoggedIn(false);
            setChat(null);
        } catch (err) {
            setToast(errorMessage(err));
        }
    };

    // 会话是底层常驻页面，不放进抽屉（抽屉里再给一个「会话」入口是多余的）。
    const navItems: {key: Tab; icon: string; label: string; badge?: number}[] = [
        {key: "tasks", icon: "📥", label: "下载任务", badge: tasks.length},
        {key: "history", icon: "🕘", label: "历史记录"},
        {key: "tools", icon: "🔗", label: "链接与导出"},
        {key: "send", icon: "📤", label: "发送与上传"},
        {key: "settings", icon: "⚙️", label: "设置"},
    ];

    const tabTitle: Record<Tab, string> = {
        chats: "会话",
        tasks: "下载任务",
        history: "历史记录",
        tools: "链接与导出",
        send: "发送与上传",
        settings: "设置",
    };

    // 选中抽屉里的条目只切换内容，不收起抽屉；会话页始终在底层。
    const openTab = (next: Tab) => {
        setTab(next);
    };

    if (checking) {
        return <div className="boot">正在启动…</div>;
    }

    if (!loggedIn) {
        return (
            <LoginPage onLoggedIn={handleLoggedIn} />
        );
    }

    return (
        <div className="app-shell">
            <div className="rail">
                <button className="rail-btn rail-brand" title="Telegram 下载器">
                    ⬇
                </button>
                <button
                    className={
                        menuOpen ? "rail-btn rail-menu active" : "rail-btn rail-menu"
                    }
                    title="菜单"
                    onClick={() => setMenuOpen((v) => !v)}
                >
                    ☰
                </button>
            </div>

            {menuOpen && (
                <div
                    className="drawer-mask"
                    onClick={() => setMenuOpen(false)}
                />
            )}
            {menuOpen && (
                <aside className="drawer">
                    <div className="drawer-title">Telegram 下载器</div>
                    <nav className="sidebar-nav">
                        {navItems.map((item) => (
                            <button
                                key={item.key}
                                className={
                                    tab === item.key
                                        ? "nav-item active"
                                        : "nav-item"
                                }
                                onClick={() => openTab(item.key)}
                            >
                                {item.icon} {item.label}
                                {item.badge ? (
                                    <span className="nav-badge">
                                        {item.badge}
                                    </span>
                                ) : null}
                            </button>
                        ))}
                    </nav>
                    <div className="sidebar-footer">
                        <span className="clock">{clock}</span>
                        <button
                            className="btn btn-ghost btn-sm"
                            onClick={() => {
                                setMenuOpen(false);
                                handleLogout();
                            }}
                        >
                            退出登录
                        </button>
                    </div>
                </aside>
            )}

            <main className="content">
                {/* 会话页永远是底层，抽屉里选别的只是上面盖一层 */}
                <div className="chat-layout">
                    <div className="chat-col list">
                        <ChatListPage
                            activeId={chat?.id ?? 0}
                            onSelect={(next, messageId) => {
                                setChat(next);
                                setJumpMessageId(messageId ?? 0);
                            }}
                        />
                    </div>
                    <div className="chat-col main">
                        {chat ? (
                            <MessagePage
                                chat={chat}
                                defaultDir={defaultDir}
                                initialMessageId={jumpMessageId}
                                onStartDownload={handleStartDownload}
                                onStartChat={handleStartChat}
                            />
                        ) : (
                            <div className="chat-empty">
                                从左侧选择一个会话
                            </div>
                        )}
                    </div>
                </div>

                {tab !== "chats" && (
                    <div className={menuOpen ? "overlay-scrim with-drawer" : "overlay-scrim"}>
                        <section className="overlay-card">
                            <div className="overlay-head">
                                <h3>{tabTitle[tab]}</h3>
                                <button
                                    className="btn btn-ghost btn-sm"
                                    onClick={() => setTab("chats")}
                                >
                                    关闭
                                </button>
                            </div>
                            <div className="overlay-body">
                                {tab === "tasks" && (
                                    <TasksPage
                                        tasks={tasks}
                                        onRefresh={refreshTasks}
                                    />
                                )}
                                {tab === "history" && <HistoryPage />}
                                {tab === "tools" && (
                                    <LinkPage defaultDir={defaultDir} />
                                )}
                                {tab === "send" && <SendPage />}
                                {tab === "settings" && (
                                    <SettingsPage
                                        onSaved={(s) =>
                                            setDefaultDir(s.downloadDir)
                                        }
                                    />
                                )}
                            </div>
                        </section>
                    </div>
                )}
            </main>

            {toast && (
                <div
                    className="toast"
                    onClick={() => setToast("")}
                    role="status"
                >
                    {toast}
                </div>
            )}
        </div>
    );
}

export default App;
