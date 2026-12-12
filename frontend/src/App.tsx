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
            <aside className="sidebar">
                <div className="sidebar-brand">
                    <span className="brand-mark">⬇</span>
                    <span className="brand-text">Telegram 下载器</span>
                </div>

                <nav className="sidebar-nav">
                    <button
                        className={
                            tab === "chats" ? "nav-item active" : "nav-item"
                        }
                        onClick={() => {
                            setTab("chats");
                            setChat(null);
                        }}
                    >
                        💬 会话
                    </button>
                    <button
                        className={
                            tab === "tasks" ? "nav-item active" : "nav-item"
                        }
                        onClick={() => setTab("tasks")}
                    >
                        📥 下载任务
                        {tasks.length > 0 && (
                            <span className="nav-badge">{tasks.length}</span>
                        )}
                    </button>
                    <button
                        className={
                            tab === "history"
                                ? "nav-item active"
                                : "nav-item"
                        }
                        onClick={() => setTab("history")}
                    >
                        🕘 历史记录
                    </button>
                    <button
                        className={
                            tab === "tools" ? "nav-item active" : "nav-item"
                        }
                        onClick={() => setTab("tools")}
                    >
                        🔗 链接与导出
                    </button>
                    <button
                        className={
                            tab === "send" ? "nav-item active" : "nav-item"
                        }
                        onClick={() => setTab("send")}
                    >
                        📤 发送与上传
                    </button>
                    <button
                        className={
                            tab === "settings" ? "nav-item active" : "nav-item"
                        }
                        onClick={() => setTab("settings")}
                    >
                        ⚙️ 设置
                    </button>
                </nav>

                <div className="sidebar-footer">
                    <span className="clock">{clock}</span>
                    <button className="btn btn-ghost btn-sm" onClick={handleLogout}>
                        退出登录
                    </button>
                </div>
            </aside>

            <main className="content">
                {tab === "chats" &&
                    (chat ? (
                        <MessagePage
                            chat={chat}
                            defaultDir={defaultDir}
                            initialMessageId={jumpMessageId}
                            onBack={() => {
                                setChat(null);
                                setJumpMessageId(0);
                            }}
                            onStartDownload={handleStartDownload}
                            onStartChat={handleStartChat}
                        />
                    ) : (
                        <ChatListPage
                            onSelect={(next, messageId) => {
                                setChat(next);
                                setJumpMessageId(messageId ?? 0);
                            }}
                        />
                    ))}

                {tab === "tasks" && (
                    <TasksPage tasks={tasks} onRefresh={refreshTasks} />
                )}

                {tab === "history" && <HistoryPage />}

                {tab === "tools" && <LinkPage defaultDir={defaultDir} />}

                {tab === "send" && <SendPage />}

                {tab === "settings" && (
                    <SettingsPage onSaved={(s) => setDefaultDir(s.downloadDir)} />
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
