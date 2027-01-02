import {useCallback, useEffect, useRef, useState} from "react";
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
import {ResourcesPage} from "./pages/ResourcesPage";
import {GovernancePage} from "./pages/GovernancePage";
import {RulesPage} from "./pages/RulesPage";
import {errorMessage, formatSize} from "./utils";

type Tab = "chats" | "library" | "resources" | "rules" | "governance" | "tasks" | "history" | "tools" | "send" | "settings";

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

interface ChatTab {
    chat: Chat;
    /** init 这一次打开/跳转要定位的消息 ID（0 表示只看最新）。 */
    init: number;
    /** nonce 每次显式定位都变，保证同一个目标连点也能再触发一次。 */
    nonce: number;
    /** seed 从全局搜索带进来的关键词，进到会话里直接按它搜。 */
    seed: string;
}

function App() {
    const [loggedIn, setLoggedIn] = useState(false);
    const [checking, setChecking] = useState(true);
    const [tab, setTab] = useState<Tab>("chats");
    // 左侧菜单默认收起，点 ☰ 才展开。
    const [menuOpen, setMenuOpen] = useState(false);
    const [chat, setChat] = useState<Chat | null>(null);
    // 会话标签区：打开过的会话都常驻，只切显隐。这样「返回」不重建页面、
    // 不重新拉消息，滚动条也停在原处。
    const [tabs, setTabs] = useState<ChatTab[]>([]);
    const [tasks, setTasks] = useState<Task[]>([]);
    const [toast, setToast] = useState("");
    // 返回栈：从链接 / 搜索结果跳走时把「原来的会话 + 正在看的那条」压进来，
    // 点左上角「返回」按原样回去。普通点左侧会话列表会清空它。
    const [frames, setFrames] = useState<{chat: Chat; messageId: number}[]>([]);
    // 当前会话和「正在看的那条」用 ref 同步住，事件回调里要读最新值。
    const chatRef = useRef<Chat | null>(null);
    const anchorRef = useRef(0);
    // framesRef / tabsRef 与 state 同步保存，回调里要读到最新栈（state 是异步的）。
    const framesRef = useRef<{chat: Chat; messageId: number}[]>([]);
    const tabsRef = useRef<ChatTab[]>([]);
    // 每次「显式定位 / 重新搜索」都 +1：同一个目标连点两次也要能再触发一次。
    const nonceRef = useRef(0);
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

    // chatRef 跟着 chat 同步，事件回调里读最新会话。
    useEffect(() => {
        chatRef.current = chat;
    }, [chat]);

    const syncTabs = useCallback((next: ChatTab[]) => {
        tabsRef.current = next;
        setTabs(next);
    }, []);

    /** pushFrame 把「当前会话 + 正在看的那条」压进返回栈。 */
    const pushFrame = useCallback(() => {
        const cur = chatRef.current;
        if (!cur) {
            return;
        }
        const next = [
            ...framesRef.current,
            {chat: cur, messageId: anchorRef.current},
        ];
        framesRef.current = next;
        setFrames(next);
    }, []);

    /** activate 切到某个会话。
     *
     * 关键点：每个会话是一个常驻的标签页（只是显隐切换），所以「返回」不会重建
     * 页面、不会重新拉消息，滚动条还停在原来的位置。
     * messageId > 0 表示这次要定位到某条消息；seed 非空表示要在会话里搜关键词。
     */
    const activate = useCallback(
        (next: Chat, messageId: number, seed: string) => {
            const prev = tabsRef.current;
            const idx = prev.findIndex((t) => t.chat.id === next.id);
            if (idx === -1) {
                nonceRef.current += 1;
                // 最多常驻 6 个会话，超出就丢最老的（丢掉的只是缓存，重新打开会再拉一次）。
                const base = prev.length >= 6 ? prev.slice(prev.length - 5) : prev;
                syncTabs([
                    ...base,
                    {chat: next, init: messageId, nonce: nonceRef.current, seed},
                ]);
            } else {
                const cur = prev[idx];
                let tab: ChatTab = {...cur, chat: next};
                if (messageId > 0) {
                    nonceRef.current += 1;
                    tab = {...tab, init: messageId, nonce: nonceRef.current};
                } else if (seed && seed !== cur.seed) {
                    nonceRef.current += 1;
                    tab = {...tab, seed, nonce: nonceRef.current};
                }
                if (tab.init !== cur.init || tab.nonce !== cur.nonce || tab.seed !== cur.seed) {
                    const copy = prev.slice();
                    copy[idx] = tab;
                    syncTabs(copy);
                }
            }
            anchorRef.current = messageId;
            chatRef.current = next;
            setChat(next);
        },
        [syncTabs]
    );

    /** openChat 切会话并定位：会话不同就压返回栈（链接跳转、搜索命中都用这个）。 */
    const goChat = useCallback(
        (next: Chat, messageId: number, push: boolean, seed = "") => {
            const cur = chatRef.current;
            if (push && cur && cur.id !== next.id) {
                pushFrame();
            }
            activate(next, messageId, seed);
        },
        [activate, pushFrame]
    );

    // 点消息正文里的 Telegram 链接：切到目标会话，并定位到那条消息（没有消息 ID 就只看最新）。
    const handleOpenChat = useCallback(
        (next: Chat, messageId: number) => goChat(next, messageId, true),
        [goChat]
    );

    // 从别的页（资源发现页线索卡）点链接进来：先把左栏切回会话，再切会话并定位。
    // 不切 tab 的话会话会「打开在背后」，用户看着资源页毫无反应。
    const handleOpenChatFromPage = useCallback(
        (next: Chat, messageId: number) => {
            setTab("chats");
            goChat(next, messageId, true);
        },
        [goChat]
    );

    /** goBack 回到上一个会话：页面本来就常驻，这里只切显隐，滚动位置原样保留。 */
    const goBack = useCallback(() => {
        const prev = framesRef.current;
        if (prev.length === 0) {
            return;
        }
        const from = prev[prev.length - 1];
        const rest = prev.slice(0, -1);
        framesRef.current = rest;
        setFrames(rest);
        anchorRef.current = from.messageId;
        chatRef.current = from.chat;
        setChat(from.chat);
        // 会话要是已经被挤出标签区，才需要重新打开一次并按离开时的位置定位。
        if (!tabsRef.current.some((t) => t.chat.id === from.chat.id)) {
            activate(from.chat, from.messageId, "");
        }
    }, [activate]);

    // Alt+← 返回上一个会话，和浏览器 / 主流客户端的习惯一致。
    useEffect(() => {
        const onKey = (e: KeyboardEvent) => {
            if (e.altKey && e.key === "ArrowLeft") {
                e.preventDefault();
                goBack();
            }
        };
        window.addEventListener("keydown", onKey);
        return () => window.removeEventListener("keydown", onKey);
    }, [goBack]);

    const handleLogout = async () => {
        try {
            await auth.logout();
            setLoggedIn(false);
            setChat(null);
            setFrames([]);
        } catch (err) {
            setToast(errorMessage(err));
        }
    };

    // 会话是底层常驻页面，不放进抽屉（抽屉里再给一个「会话」入口是多余的）。
    const navItems: {key: Tab; icon: string; label: string; badge?: number}[] = [
        {key: "tasks", icon: "📥", label: "下载任务", badge: tasks.length},
        {key: "library", icon: "📚", label: "片库"},
        // 资源发现是「采集到的东西」的浏览面（本地 search_index.db），与片库（下载落盘）并列：
        // 一个看「外面有什么」，一个看「手里有什么」，不合进同一页。
        {key: "resources", icon: "🧭", label: "资源发现"},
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
        if (active === "resources") {
            return (
                <ResourcesPage
                    defaultDir={defaultDir}
                    onStartDownload={handleStartDownload}
                    onOpenChat={handleOpenChatFromPage}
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
                            defaultDir={defaultDir}
                            onStartDownload={handleStartDownload}
                            onSelect={(next, messageId, keyword) => {
                                // 带 messageId 的是「从搜索结果跳进来」，算一次可返回的跳转；
                                // 普通点会话则是一次全新选择，返回栈清空。
                                const fromSearch = (messageId ?? 0) > 0;
                                goChat(next, messageId ?? 0, fromSearch, keyword ?? "");
                                if (!fromSearch) {
                                    framesRef.current = [];
                                    setFrames([]);
                                }
                            }}
                        />
                    </div>
                    <div className="chat-col main">
                        {tabs.length === 0 ? (
                            <div className="chat-empty">
                                从左侧选择一个会话
                            </div>
                        ) : (
                            /* 每个会话一个常驻标签页，只有当前那个可见：
                               返回时只切 display，DOM、滚动位置、已加载的消息都原样留着。 */
                            <div className="chat-tabs">
                                {tabs.map((t) => (
                                    <div
                                        key={t.chat.id}
                                        className={
                                            chat?.id === t.chat.id
                                                ? "chat-tab is-active"
                                                : "chat-tab"
                                        }
                                    >
                                        <MessagePage
                                            chat={t.chat}
                                            defaultDir={defaultDir}
                                            active={chat?.id === t.chat.id}
                                            initialMessageId={t.init}
                                            jumpNonce={t.nonce}
                                            seedKeyword={t.seed}
                                            onStartDownload={handleStartDownload}
                                            onStartChat={handleStartChat}
                                            onOpenChat={handleOpenChat}
                                            onAnchor={(id) => {
                                                if (chatRef.current?.id === t.chat.id) {
                                                    anchorRef.current = id;
                                                }
                                            }}
                                            canGoBack={frames.length > 0}
                                            onBack={goBack}
                                        />
                                    </div>
                                ))}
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
