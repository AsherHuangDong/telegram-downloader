// API 封装层：把生成的 bindings 调用包一层，统一处理错误。
//
// bindings 返回的是 [result, errorPayload] 元组，
// 这里把它拆开：成功返回数据，失败抛出带 code 的 Error，
// 页面只需 try/catch，不必每次都判断两个值。
import {ErrorPayload} from "../bindings/github.com/pczx/telegram-downloader/internal/service/models";
import * as DownloadService from "../bindings/github.com/pczx/telegram-downloader/internal/service/downloadservice";
import * as ChatService from "../bindings/github.com/pczx/telegram-downloader/internal/service/chatservice";
import * as HistoryService from "../bindings/github.com/pczx/telegram-downloader/internal/service/historyservice";
import * as LoginService from "../bindings/github.com/pczx/telegram-downloader/internal/service/loginservice";
import * as DialogService from "../bindings/github.com/pczx/telegram-downloader/internal/service/dialogservice";
import * as BatchService from "../bindings/github.com/pczx/telegram-downloader/internal/service/batchservice";
import * as SettingsService from "../bindings/github.com/pczx/telegram-downloader/internal/service/settingsservice";
import * as telegramModels from "../bindings/github.com/pczx/telegram-downloader/internal/telegram/models";
import * as downloadModels from "../bindings/github.com/pczx/telegram-downloader/internal/download/models";
import * as storeModels from "../bindings/github.com/pczx/telegram-downloader/internal/store/models";

export type {
    Chat,
    ChatType,
    Message,
    MessageMedia,
    MessagePage,
    LoginState,
    LoginStage,
    DesktopAccount,
    Status,
} from "../bindings/github.com/pczx/telegram-downloader/internal/telegram/models";

export type {
    Task,
    TaskStatus,
    FileProgress,
    ItemSpec,
    PartialRecord,
} from "../bindings/github.com/pczx/telegram-downloader/internal/download/models";

export type {
    HistoryRecord,
    Settings,
} from "../bindings/github.com/pczx/telegram-downloader/internal/store/models";

export type {
    BatchPreview,
    BatchResult,
} from "../bindings/github.com/pczx/telegram-downloader/internal/service/models";

/** ApiError 是前端统一的错误类型，带后端错误码。 */
export class ApiError extends Error {
    /** code 错误码，用于分支处理。 */
    readonly code: string;

    constructor(payload: ErrorPayload | null, fallback: string) {
        super(payload?.message || fallback);
        this.code = payload?.code || "unknown";
        this.name = "ApiError";
    }
}

/** unwrap 拆开 bindings 返回的元组。 */
function unwrap<T>(tuple: [T | null, ErrorPayload | null], fallback: string): T {
    const [result, err] = tuple;
    if (err) {
        throw new ApiError(err, fallback);
    }
    if (result === null || result === undefined) {
        throw new ApiError(null, fallback);
    }
    return result;
}

/** unwrapVoid 处理只返回错误码的调用。 */
function unwrapVoid(tuple: [ErrorPayload | null] | ErrorPayload | null): void {
    if (!tuple) {
        return;
    }
    if (Array.isArray(tuple)) {
        const err = tuple[0];
        if (err) {
            throw new ApiError(err, "操作失败");
        }
        return;
    }
    throw new ApiError(tuple, "操作失败");
}

// ---- 登录 ----

export const auth = {
    status: () => LoginService.Status(),
    loginState: () => LoginService.LoginState(),
    detectDesktop: async (): Promise<string[]> =>
        (await LoginService.DetectDesktop()) ?? [],
    desktopAccounts: async (dir: string, passcode: string) =>
        unwrap(
            await LoginService.DesktopAccounts(dir, passcode),
            "读取 Telegram Desktop 账号失败"
        ),
    importDesktop: async (dir: string, userId: number, passcode: string) =>
        unwrap(
            await LoginService.ImportDesktop(dir, userId, passcode),
            "导入会话失败"
        ),
    startPhoneLogin: async () => unwrapVoid(await LoginService.StartPhoneLogin()),
    submitPhone: async (phone: string) =>
        unwrapVoid(await LoginService.SubmitPhone(phone)),
    submitCode: async (code: string) =>
        unwrapVoid(await LoginService.SubmitCode(code)),
    submitPassword: async (password: string) =>
        unwrapVoid(await LoginService.SubmitPassword(password)),
    cancelLogin: () => LoginService.CancelLogin(),
    logout: async () => unwrapVoid(await LoginService.Logout()),
};

// ---- 会话与消息 ----

export const chats = {
    list: async (offset: number, limit: number, search: string) =>
        unwrap(
            await ChatService.ListChats(offset, limit, search),
            "获取会话列表失败"
        ),
    messages: async (
        chatId: number,
        offsetId: number,
        limit: number,
        onlyMedia: boolean
    ) =>
        unwrap(
            await ChatService.ListMessages(chatId, offsetId, limit, onlyMedia),
            "获取消息失败"
        ),
};

// ---- 下载 ----

export const downloads = {
    start: async (dir: string, items: downloadModels.ItemSpec[]) =>
        unwrap(await DownloadService.Start(dir, items), "启动下载失败"),
    list: async (): Promise<downloadModels.Task[]> =>
        (await DownloadService.List()) ?? [],
    get: async (taskId: string) =>
        unwrap(await DownloadService.Get(taskId), "获取任务失败"),
    cancel: async (taskId: string) =>
        unwrapVoid(await DownloadService.Cancel(taskId)),
    remove: async (taskId: string) =>
        unwrapVoid(await DownloadService.Remove(taskId)),
    partials: async (): Promise<downloadModels.PartialRecord[]> =>
        (await DownloadService.ListPartials()) ?? [],
    resumePartial: async (id: number) =>
        unwrap(await DownloadService.ResumePartial(id), "续传失败"),
    discardPartial: async (id: number) =>
        unwrapVoid(await DownloadService.DiscardPartial(id)),
    retryFailed: async (taskId: string) =>
        unwrap(await DownloadService.RetryFailed(taskId), "重试失败项失败"),
    retryFile: async (taskId: string, chatId: number, messageId: number) =>
        unwrap(
            await DownloadService.RetryFile(taskId, chatId, messageId),
            "重试文件失败"
        ),
    clearFinished: async (): Promise<number> =>
        (await DownloadService.ClearFinished()) ?? 0,
};

// ---- 整会话批量下载 ----

export const batch = {
    /**
     * preview 只统计会话内的媒体数量与总大小，用于入队前确认。
     *
     * limit 为 0 表示全部。
     */
    preview: async (chatId: number, kind: string, limit: number) =>
        unwrap(
            await BatchService.PreviewChat(chatId, kind, limit),
            "统计会话媒体失败"
        ),
    /**
     * startChat 把整个会话的媒体加入下载队列。
     *
     * kind 取 "all" / "photo" / "document"，limit 为 0 表示全部。
     */
    startChat: async (
        chatId: number,
        chatName: string,
        dir: string,
        kind: string,
        limit: number
    ) =>
        unwrap(
            await BatchService.StartChat(chatId, chatName, dir, kind, limit),
            "批量下载失败"
        ),
};

// ---- 历史 ----

export const history = {
    list: async (
        offset: number,
        limit: number,
        status: string,
        keyword: string
    ) =>
        unwrap(
            await HistoryService.List(offset, limit, status, keyword),
            "获取历史失败"
        ),
    count: async (status: string, keyword: string): Promise<number> =>
        unwrap(
            await HistoryService.Count(status, keyword),
            "获取历史数量失败"
        ),
    delete: async (id: number) =>
        unwrapVoid(await HistoryService.Delete(id)),
    clear: async () => unwrapVoid(await HistoryService.Clear()),
    /** exportCsv 把当前筛选结果写成 CSV，返回路径与实际条数。 */
    exportCsv: async (status: string, keyword: string) =>
        unwrap(
            await HistoryService.Export(status, keyword),
            "导出失败"
        ),
};

// ---- 设置 ----

export const settings = {
    // Get 不返回错误（读失败会回退默认值），所以直接返回设置对象。
    get: async (): Promise<storeModels.Settings> => SettingsService.Get(),
    update: async (next: storeModels.Settings) =>
        unwrap(await SettingsService.Update(next), "保存设置失败"),
    reset: async () => unwrap(await SettingsService.Reset(), "恢复默认失败"),
};

// ---- 系统对话框 ----

export const dialogs = {
    chooseDirectory: async (title: string, defaultDir: string) => {
        // 用户取消时后端返回空串 + 无错误，这里直接取第一个元素。
        const [path, err] = await DialogService.ChooseDirectory(title, defaultDir);
        if (err) {
            throw new ApiError(err, "选择目录失败");
        }
        return path ?? "";
    },
    openDirectory: async (dir: string) =>
        unwrapVoid(await DialogService.OpenDirectory(dir)),
    openFile: async (path: string) =>
        unwrapVoid(await DialogService.OpenFile(path)),
    revealFile: async (path: string) =>
        unwrapVoid(await DialogService.RevealFile(path)),
};

// 类型再导出，方便页面直接引用。
export type {
    telegramModels,
    downloadModels,
    storeModels,
};
