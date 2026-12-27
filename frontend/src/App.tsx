import {useCallback, useEffect, useState} from "react";
import {Events} from "@wailsio/runtime";
import {DlProgress} from "../bindings/events";
import type {GovernanceAlert} from "./api";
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
import {LibraryPage} from "./pages/LibraryPage";
import {GovernancePage} from "./pages/GovernancePage";
import {RulesPage} from "./pages/RulesPage";
import {errorMessage, formatSize} from "./utils";

type Tab = "chats" | "library" | "rules" | "governance" | "tasks" | "history" | "tools" | "send" | "settings";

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
    // n 每次点击都 +1：连点同一条命中也要能重新定位（否则 state 没变化不触发）。
    const [jump, setJump] = useState({id: 0, n: 0});
    // 从全局搜索里点会话时带过去的关键词，右栏直接按它在频道内搜。
    const [seedKeyword, setSeedKeyword] = useState("");
    const [tasks, setTasks] = useState<Task[]>([]);
    const [toast, setToast] = useState("");
    // 定时巡检发现新东西时的横幅（比 toast 久，等用户自己关）。
    const [govAlert, setGovAlert] = useState<GovernanceAlert | null>(null);

    // 提示条自己消失：之前要手点，不点就一直挂在右下角，正好压住「开始下载」这种主按钮。
    useEffect(() => {
        if (!toast) {
            return;
        }
        const timer = window.setTimeout(() => setToast(""), 4000);
        return () => window.clearTimeout(timer);
    }, [toast]);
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
                setToast("已取消下载，已下载的部分已保留，可在任务页续传");
            } else if (payload.task.status === "paused") {
                setToast("已暂停，可点「继续」接着下");
            }
        });
        return () => {
            cancel();
        };
    }, []);

    // 订阅治理巡检提醒：定时巡检发现新的重复 / 孤儿 / 丢失时弹横幅。
    useEffect(() => {
        const cancel = Events.On("governance:alert", (event: any) => {
            const alert = event.data as GovernanceAlert;
            if (alert?.message) {
                setGovAlert(alert);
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

    // 点消息正文里的 Telegram 链接：切到目标会话，并定位到那条消息（没有消息 ID 就只看最新）。
    const handleOpenChat = useCallback((next: Chat, messageId: number) => {
        setChat(next);
        setSeedKeyword("");
        setJump((prev) => ({id: messageId ?? 0, n: prev.n + 1}));
    }, []);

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
        {key: "library", icon: "📚", label: "片库"},
        {key: "rules", icon: "⚡", label: "规则"},
        {key: "governance", icon: "🧹", label: "治理"},
        {key: "history", icon: "🕘", label: "历史记录"},
        {key: "tools", icon: "🔗", label: "链接与导出"},
        {key: "send", icon: "📤", label: "发送与上传"},
        {key: "settings", icon: "⚙️", label: "设置"},
    ];

    // 抽屉就是左栏：展开即默认选中第一项，右栏直接出内容，不用再点一次。
    const openTab = (next: Tab) => {
        setTab(next);
    };

    const closeMenu = () => {
        setMenuOpen(false);
        setTab("chats");
    };

    const toggleMenu = () => {
        if (menuOpen) {
            closeMenu();
            return;
        }
        setMenuOpen(true);
        setTab(navItems[0].key);
    };

    const renderTab = (active: Tab) => {
        if (active === "tasks") {
            return <TasksPage tasks={tasks} onRefresh={refreshTasks} />;
        }
        if (active === "history") {
            return <HistoryPage />;
        }
        if (active === "library") {
            return (
                <LibraryPage
                    defaultDir={defaultDir}
                    onStartDownload={handleStartDownload}
                />
            );
        }
        if (active === "rules") {
            return <RulesPage defaultDir={defaultDir} />;
        }
        if (active === "governance") {
            return <GovernancePage />;
        }
        if (active === "tools") {
            return <LinkPage defaultDir={defaultDir} />;
        }
        if (active === "send") {
            return <SendPage />;
        }
        if (active === "settings") {
            return (
                <SettingsPage onSaved={(s) => setDefaultDir(s.downloadDir)} />
            );
        }
        return null;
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
                    onClick={() => toggleMenu()}
                >
                    ☰
                </button>
            </div>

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
                                closeMenu();
                                handleLogout();
                            }}
                        >
                            退出登录
                        </button>
                    </div>
                </aside>
            )}

            <main className="content">
                {/* 会话区常挂载，抽屉展开时只是隐藏：卸载再挂载会重新拉列表，出现「没有会话」闪一下 */}
                <div className={menuOpen ? "chat-layout is-hidden" : "chat-layout"}>
                    <div className="chat-col list">
                        <ChatListPage
                            activeId={chat?.id ?? 0}
                            onSelect={(next, messageId, keyword) => {
                                setChat(next);
                                setJump((prev) => ({
                                    id: messageId ?? 0,
                                    n: prev.n + 1,
                                }));
                                setSeedKeyword(keyword ?? "");
                            }}
                        />
                    </div>
                    <div className="chat-col main">
                        {chat ? (
                            <MessagePage
                                chat={chat}
                                defaultDir={defaultDir}
                                initialMessageId={jump.id}
                                jumpNonce={jump.n}
                                seedKeyword={seedKeyword}
                                onStartDownload={handleStartDownload}
                                onStartChat={handleStartChat}
                                onOpenChat={handleOpenChat}
                            />
                        ) : (
                            <div className="chat-empty">
                                从左侧选择一个会话
                            </div>
                        )}
                    </div>
                </div>

                {menuOpen && (
                    /* 抽屉作为左栏，选中的页面就地占满右栏，左右各自滚动 */
                    <div className="page-pane">{renderTab(tab)}</div>
                )}
            </main>

            {govAlert && (
                <div className="gov-alert" role="status">
                    <span className="gov-alert-text">
                        库巡检：{govAlert.message}
                    </span>
                    <button
                        className="btn btn-primary btn-sm"
                        onClick={() => {
                            setMenuOpen(true);
                            setTab("governance");
                            setGovAlert(null);
                        }}
                    >
                        去治理
                    </button>
                    <button
                        className="btn btn-ghost btn-sm"
                        onClick={() => setGovAlert(null)}
                    >
                        知道了
                    </button>
                </div>
            )}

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
