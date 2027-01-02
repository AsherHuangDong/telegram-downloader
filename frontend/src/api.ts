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
import * as SourceService from "../bindings/github.com/pczx/telegram-downloader/internal/service/sourceservice";
import * as ExportService from "../bindings/github.com/pczx/telegram-downloader/internal/service/exportservice";
import * as SendService from "../bindings/github.com/pczx/telegram-downloader/internal/service/sendservice";
import * as ServeService from "../bindings/github.com/pczx/telegram-downloader/internal/service/serveservice";
import * as PlayerService from "../bindings/github.com/pczx/telegram-downloader/internal/service/playerservice";
import * as IndexService from "../bindings/github.com/pczx/telegram-downloader/internal/service/indexservice";
import * as RulesService from "../bindings/github.com/pczx/telegram-downloader/internal/service/rulesservice";
import * as GovernanceService from "../bindings/github.com/pczx/telegram-downloader/internal/service/governanceservice";
import * as LocalApiService from "../bindings/github.com/pczx/telegram-downloader/internal/service/localapiservice";
import * as ResourcesService from "../bindings/github.com/pczx/telegram-downloader/internal/service/resourcesservice";
import * as telegramModels from "../bindings/github.com/pczx/telegram-downloader/internal/telegram/models";
import * as downloadModels from "../bindings/github.com/pczx/telegram-downloader/internal/download/models";
import * as storeModels from "../bindings/github.com/pczx/telegram-downloader/internal/store/models";
import * as serviceModels from "../bindings/github.com/pczx/telegram-downloader/internal/service/models";
import * as serveModels from "../bindings/github.com/pczx/telegram-downloader/internal/serve/models";

export type {
    Chat,
    Message,
    MessageMedia,
    MessagePage,
    TextLink,
    ChatTarget,
    LoginState,
    LoginStage,
    DesktopAccount,
    Status,
} from "../bindings/github.com/pczx/telegram-downloader/internal/telegram/models";

// ChatType 是枚举，既要能当类型用（Chat["type"]），也要能取值（ChatType.ChatChannel）。
export {ChatType} from "../bindings/github.com/pczx/telegram-downloader/internal/telegram/models";

export type {
    Task,
    TaskStatus,
    FileProgress,
    ItemSpec,
    PartialRecord,
} from "../bindings/github.com/pczx/telegram-downloader/internal/download/models";

/** GovernanceAlert 是「定时巡检发现新情况」的提醒（只在事件里出现，不走 bindings）。 */
export interface GovernanceAlert {
    at: string;
    newDupGroups: number;
    newOrphans: number;
    newMissing: number;
    reclaimableBytes: number;
    orphanBytes: number;
    message: string;
}

export type {
    DupCopy,
    DupGroup,
    GovernanceRunRecord,
    HistoryRecord,
    Settings,
    IndexChat,
    MsgEntry,
    MsgQuery,
    Rule,
    RuleHit,
    VerifyResult,
} from "../bindings/github.com/pczx/telegram-downloader/internal/store/models";

export type {
    Analysis,
    BatchPreview,
    BatchResult,
    CleanResult,
    JSONInspect,
    LinkPreview,
    MessageExportRequest,
    ServeRequest,
    TargetPreview,
    IndexPage,
    IndexSyncResult,
    RuleRun,
    // 资源发现（D2 服务 / D3 页面）
    IndexStatus,
    CrawlStateItem,
    MigrationInfo,
    SeriesFilter,
    SeriesItem,
    SeriesPage,
    SeriesEpisode,
    SeriesDetail,
    PhotoFilter,
    PhotoItem,
    PhotoPage,
    HintFilter,
    HintItem,
    HintPage,
} from "../bindings/github.com/pczx/telegram-downloader/internal/service/models";

export type {
    LinkItem,
    ImportedChat,
    MsgRef,
    ForwardRequest,
    ForwardResult,
    UploadRequest,
    UploadResult,
    UploadProgress,
    SearchHit,
    SearchPage,
} from "../bindings/github.com/pczx/telegram-downloader/internal/telegram/models";

/** 消息导出结果（与历史 CSV 导出的 ExportResult 区分开）。 */
export type MessageExportResult =
    telegramModels.ExportResult;

/** 本地 HTTP 服务状态。 */
export type ServeStatus = serveModels.Status;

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
    /** openLink 解析消息正文里的会话链接（t.me/name/123、@name 等），返回会话与目标消息。 */
    openLink: async (ref: string) =>
        unwrap(await ChatService.OpenLink(ref), "打不开这个链接"),
    list: async (offset: number, limit: number, search: string) =>
        unwrap(
            await ChatService.ListChats(offset, limit, search),
            "获取会话列表失败"
        ),
    /** markAllRead 把所有有未读的会话标为已读（逐个会话读，服务端没有一键 API）。 */
    markAllRead: async () =>
        unwrap(await ChatService.MarkAllRead(), "全部标为已读失败"),
    /** markRead 进入某个会话时把它的未读清零（服务端 readHistory，和官方客户端一致）。 */
    markRead: async (chatId: number) =>
        unwrapVoid(await ChatService.MarkRead(chatId)),
    messages: async (
        chatId: number,
        offsetId: number,
        limit: number,
        kind: string,
        anchorId = 0
    ) =>
        unwrap(
            await ChatService.ListMessages(
                chatId,
                offsetId,
                limit,
                kind,
                anchorId
            ),
            "获取消息失败"
        ),
    /** search 搜索本会话的消息；kind 为 all / media / photo / document。
     *
     * noAlbum 默认 true：不补相册，单次 RPC 就返回，和官方客户端一样快。
     */
    search: async (
        chatId: number,
        query: string,
        kind: string,
        limit: number,
        offsetId: number,
        noAlbum = true,
        rounds = 0
    ) =>
        unwrap(
            await ChatService.SearchMessages(
                chatId,
                query,
                kind,
                limit,
                offsetId,
                0,
                0,
                "",
                noAlbum,
                rounds
            ),
            "搜索消息失败"
        ),
    /** searchGlobal 在全部会话里搜索；首页游标全传空值。
     *
     * noAlbum 默认 true：不补相册，一次 RPC 就出结果，和官方客户端一样快。
     * 需要整组相册时才传 false。
     */
    searchGlobal: async (
        query: string,
        kind: string,
        limit: number,
        cursor: {
            offsetRate: number;
            offsetPeerId: number;
            offsetPeerKind: string;
            offsetId: number;
        },
        noAlbum = true,
        rounds = 0
    ) =>
        unwrap(
            await ChatService.SearchMessages(
                0,
                query,
                kind,
                limit,
                cursor.offsetId,
                cursor.offsetRate,
                cursor.offsetPeerId,
                cursor.offsetPeerKind,
                noAlbum,
                rounds
            ),
            "全局搜索消息失败"
        ),
    /** thumb 取一条媒体的缩略图（data URI），列表里显示预览用。 */
    thumb: async (chatId: number, messageId: number) =>
        unwrap(
            await ChatService.Thumb(chatId, messageId),
            "获取预览图失败"
        ),
    /** avatar 取会话头像（data URI），频道 / 群组 / 用户通用。 */
    avatar: async (chatId: number) =>
        unwrap(await ChatService.Avatar(chatId), "获取会话头像失败"),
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
    pause: async (taskId: string) =>
        unwrapVoid(await DownloadService.Pause(taskId)),
    resumeTask: async (taskId: string) =>
        unwrapVoid(await DownloadService.ResumeTask(taskId)),
    pauseAll: async (): Promise<number> =>
        (await DownloadService.PauseAll()) ?? 0,
    resumeAll: async (): Promise<number> =>
        (await DownloadService.ResumeAll()) ?? 0,
    remove: async (taskId: string) =>
        unwrapVoid(await DownloadService.Remove(taskId)),
    partials: async (): Promise<downloadModels.PartialRecord[]> =>
        (await DownloadService.ListPartials()) ?? [],
    resumePartial: async (id: number) =>
        unwrap(await DownloadService.ResumePartial(id), "续传失败"),
    discardPartial: async (id: number) =>
        unwrapVoid(await DownloadService.DiscardPartial(id)),
    retryFailed: async (taskId: string) =>
        unwrapVoid(await DownloadService.RetryFailed(taskId)),
    resumeUnfinished: async (taskId: string) =>
        unwrapVoid(await DownloadService.ResumeUnfinished(taskId)),
    retryFile: async (taskId: string, chatId: number, messageId: number) =>
        unwrapVoid(await DownloadService.RetryFile(taskId, chatId, messageId)),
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

// ---- 片库（本地消息索引） ----

export const library = {
    /** sync 把一个会话的消息元数据同步进本地索引；mode 为 head（增量）或 deep（往前挖）。 */
    sync: async (chatId: number, mode: string, pages: number) =>
        unwrap(await IndexService.Sync(chatId, mode, pages), "同步片库失败"),
    /** search 在本地索引里查询；chatId 为 0 表示跨全部已索引会话。 */
    search: async (q: storeModels.MsgQuery) =>
        unwrap(await IndexService.Search(q), "查询片库失败"),
    /** chats 返回已索引的会话（纯本地，不需要联网）。 */
    chats: async (): Promise<storeModels.IndexChat[]> =>
        (await IndexService.Chats()) ?? [],
    /** clearChat 清空一个会话的本地索引。 */
    clearChat: async (chatId: number) =>
        unwrapVoid(await IndexService.ClearChat(chatId)),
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
    /** verifyFiles 核对已完成记录里的本地文件是否还在，返回 核对/丢失/恢复 三个数。 */
    verifyFiles: async () =>
        unwrap(await HistoryService.VerifyFiles(), "核对本地文件失败"),
    /** exportCsv 把当前筛选结果写成 CSV，返回路径与实际条数。 */
    exportCsv: async (status: string, keyword: string) =>
        unwrap(
            await HistoryService.Export(status, keyword),
            "导出失败"
        ),
};

// ---- 规则（自动追新） ----

export const rules = {
    /** list 返回全部规则（纯本地库）。 */
    list: async (): Promise<storeModels.Rule[]> =>
        unwrap(await RulesService.List(), "读取规则失败"),
    save: async (r: storeModels.Rule): Promise<number> =>
        unwrap(await RulesService.Save(r), "保存规则失败"),
    remove: async (id: number) => unwrapVoid(await RulesService.Delete(id)),
    /** hits 拿命中记录；ruleId 为 0 表示全部规则。 */
    hits: async (ruleId: number, limit: number): Promise<storeModels.RuleHit[]> =>
        unwrap(await RulesService.Hits(ruleId, limit), "读取规则命中失败"),
    /** run 跑一次；includeOld=true 忽略水位，扫最近一页试跑。 */
    run: async (ruleId: number, includeOld: boolean) =>
        unwrap(await RulesService.Run(ruleId, includeOld), "运行规则失败"),
    runAll: async () => unwrap(await RulesService.RunAll(), "运行全部规则失败"),
};

// ---- 库治理（体检 / 重复副本 / 孤儿文件） ----

export const governance = {
    /** analyze 做一次体检：统计 + 重复副本 + 下载目录里的孤儿文件。 */
    analyze: async (): Promise<serviceModels.Analysis> =>
        unwrap(await GovernanceService.Analyze(), "库体检失败"),
    /** last 取最近一次体检的缓存结果（定时巡检跑过就不用重扫）。 */
    last: async () => {
        const [res, ok] = await GovernanceService.Last();
        return ok ? res : null;
    },
    /** runs 取最近的巡检记录。 */
    runs: async (limit: number) =>
        unwrap(await GovernanceService.Runs(limit), "读取巡检记录失败"),
    /** deleteDuplicates 清掉某个文件除 keep 之外的所有副本（永久删除）。 */
    deleteDuplicates: async (
        docId: number,
        keep: string
    ): Promise<serviceModels.CleanResult> =>
        unwrap(
            await GovernanceService.DeleteDuplicateCopies(docId, keep),
            "清理重复副本失败"
        ),
    /** deleteOrphans 删掉选中的孤儿文件（只接受下载目录里、没有记录的）。 */
    deleteOrphans: async (paths: string[]): Promise<serviceModels.CleanResult> =>
        unwrap(await GovernanceService.DeleteOrphans(paths), "清理孤儿文件失败"),
};
// ---- 设置 ----

// ---- 本机只读查询接口（默认关闭，设置里开启后 tgsearch 可直连） ----
export const localapi = {
    status: async () => LocalApiService.Status(),
};

export const settings = {
    // Get 不返回错误（读失败会回退默认值），所以直接返回设置对象。
    get: async (): Promise<storeModels.Settings> => SettingsService.Get(),
    update: async (next: storeModels.Settings) =>
        unwrap(await SettingsService.Update(next), "保存设置失败"),
    reset: async () => unwrap(await SettingsService.Reset(), "恢复默认失败"),
};

// ---- 系统对话框 ----

export const dialogs = {
    /** 系统「另存为」对话框：目录和文件名都在系统窗口里选，取消返回空串。 */
    saveFile: async (title: string, defaultDir: string, defaultName: string) => {
        const [path, err] = await DialogService.SaveFile(title, defaultDir, defaultName);
        if (err) {
            throw new ApiError(err, "选择保存路径失败");
        }
        return path ?? "";
    },
    chooseDirectory: async (title: string, defaultDir: string) => {
        // 用户取消时后端返回空串 + 无错误，这里直接取第一个元素。
        const [path, err] = await DialogService.ChooseDirectory(title, defaultDir);
        if (err) {
            throw new ApiError(err, "选择目录失败");
        }
        return path ?? "";
    },
    chooseFiles: async (title: string) => {
        const [paths, err] = await DialogService.ChooseFiles(title);
        if (err) {
            throw new ApiError(err, "选择文件失败");
        }
        return paths ?? [];
    },
    chooseJSONFiles: async (title: string) => {
        const [paths, err] = await DialogService.ChooseJSONFiles(title);
        if (err) {
            throw new ApiError(err, "选择文件失败");
        }
        return paths ?? [];
    },
    openDirectory: async (dir: string) =>
        unwrapVoid(await DialogService.OpenDirectory(dir)),
    openFile: async (path: string) =>
        unwrapVoid(await DialogService.OpenFile(path)),
    /** openUrl 用系统默认浏览器打开 http/https 链接。 */
    openUrl: async (url: string) =>
        unwrapVoid(await DialogService.OpenURL(url)),
    /**
     * openTelegram 在 Telegram 客户端里打开一条 t.me 链接（跳到对应频道/消息）。
     *
     * 为什么不用 openUrl：线索卡里的链接点开要的是「跳过去接着看、接着下」，
     * 浏览器打开的只是网页预览。没装客户端时后端会退回浏览器并带回错误说明，
     * 调用方要把这条说明显示出来，不能当成跳转成功。
     */
    openTelegram: async (url: string) =>
        unwrapVoid(await DialogService.OpenTelegram(url)),
    revealFile: async (path: string) =>
        unwrapVoid(await DialogService.RevealFile(path)),
};

// ---- 链接下载 / JSON 导入 ----

export const links = {
    /** preview 解析粘贴的消息链接，返回可下载条目（不入队）。 */
    preview: async (raw: string, expandGroup: boolean) =>
        unwrap(
            await SourceService.PreviewLinks(raw, expandGroup),
            "解析链接失败"
        ),
    /** start 直接把链接里的媒体加入下载队列。 */
    start: async (
        raw: string,
        dir: string,
        expandGroup: boolean,
        newestFirst: boolean
    ) =>
        unwrap(
            await SourceService.StartLinks(raw, dir, expandGroup, newestFirst),
            "从链接下载失败"
        ),
    /** startItems 把用户勾选好的条目加入下载队列（dir 为默认目录）。 */
    startItems: async (dir: string, items: downloadModels.ItemSpec[]) =>
        unwrap(
            await SourceService.StartItems(dir, items),
            "从选中文件开始下载失败"
        ),
    /** inspectJSON 解析官方客户端 / 本应用导出的 JSON。 */
    inspectJSON: async (paths: string[]) =>
        unwrap(await SourceService.InspectJSON(paths), "解析 JSON 失败"),
    /** startJSON 把 JSON 里记录的消息加入下载队列。 */
    startJSON: async (
        paths: string[],
        dir: string,
        expandGroup: boolean,
        newestFirst: boolean
    ) =>
        unwrap(
            await SourceService.StartFromJSON(
                paths,
                dir,
                expandGroup,
                newestFirst
            ),
            "从 JSON 下载失败"
        ),
};

// ---- 消息导出（tdl chat export） ----

export const exporter = {
    /** fields 返回过滤表达式支持的字段。 */
    fields: async (): Promise<string[]> =>
        (await ExportService.FilterFields()) ?? [],
    export: async (req: serviceModels.MessageExportRequest) =>
        unwrap(await ExportService.Export(req), "导出消息失败"),
};

// ---- 转发 / 上传 ----

export const send = {
    parseTargets: async (raw: string) =>
        unwrap(await SendService.ParseTargets(raw), "解析转发来源失败"),
    forward: async (req: telegramModels.ForwardRequest) =>
        unwrap(await SendService.Forward(req), "转发失败"),
    upload: async (req: telegramModels.UploadRequest) =>
        unwrap(await SendService.Upload(req), "上传失败"),
    collectFiles: async (
        paths: string[],
        includes: string[],
        excludes: string[]
    ): Promise<string[]> =>
        unwrap(
            await SendService.CollectFiles(paths, includes, excludes),
            "展开文件列表失败"
        ),
    resolveTarget: async (ref: string) =>
        unwrap(await SendService.ResolveTarget(ref), "无法解析目标会话"),
    /** text 在会话里发一条文本消息。 */
    text: async (req: telegramModels.SendTextRequest) =>
        unwrap(await SendService.SendText(req), "发送消息失败"),
    /** remove 删除会话里的消息，返回提交条数。 */
    remove: async (req: telegramModels.DeleteRequest) =>
        unwrap(await SendService.DeleteMessages(req), "删除消息失败"),
};

// ---- 资源发现（本地 search_index.db，只读；唯一写动作是显式「升级索引」） ----

export const resources = {
    /** status 状态条：版本、采集阶段、各类计数。进页面与手动刷新时各调一次。 */
    status: async (): Promise<serviceModels.IndexStatus> => {
        const [st, err] = await ResourcesService.IndexStatus();
        if (err) {
            // 后端在「库版本旧 / 被占用 / 库不存在」时仍会带回一份状态快照（path、版本、计数），
            // 页面要用它说清「是哪份库出了问题」，所以把快照挂在错误对象上一起抛。
            const e = new ApiError(err, "读取索引状态失败");
            Object.assign(e, {status: st});
            throw e;
        }
        return unwrap([st, null], "读取索引状态失败");
    },
    /** series 剧集列表；q / sort / cursor 全部下推给 SQL，不在前端过滤。 */
    series: async (filter: serviceModels.SeriesFilter): Promise<serviceModels.SeriesPage> =>
        unwrap(await ResourcesService.ListSeries(filter), "读取剧集列表失败"),
    /** seriesDetail 一部剧的集列表（已按 releaseBatchId + 集号排序）。 */
    seriesDetail: async (id: number): Promise<serviceModels.SeriesDetail> =>
        unwrap(await ResourcesService.GetSeries(id), "读取剧集详情失败"),
    photos: async (filter: serviceModels.PhotoFilter): Promise<serviceModels.PhotoPage> =>
        unwrap(await ResourcesService.ListPhotos(filter), "读取图片列表失败"),
    hints: async (filter: serviceModels.HintFilter): Promise<serviceModels.HintPage> =>
        unwrap(await ResourcesService.ListHints(filter), "读取线索失败"),
    /** migrate 显式升级索引库结构（会先备份；前端必须二次确认）。 */
    migrate: async (): Promise<serviceModels.IndexStatus> =>
        unwrap(await ResourcesService.Migrate(), "升级索引失败"),
    /**
     * preparePeers 给「采集来的频道」预热 peer 缓存，返回哪些能播、哪些不能。
     *
     * 为什么播放/下载前必须先调它：这些频道从来没在会话列表里打开过，
     * 客户端的 peer 缓存里没有 access_hash，直接播就是「无法定位会话」，
     * 直接下载就是任务一建就失败（会话 ID 不能为空）。后端会用索引库里的
     * access_hash 把 peer 写进缓存，写一次之后重启也有效。
     */
    preparePeers: async (chatIds: number[]): Promise<serviceModels.PeerPrep> =>
        unwrap(await ResourcesService.PreparePeers(chatIds), "预热频道失败"),
    /**
     * search 在线搜索：把关键词真发到 Telegram（频道搜索 + 已加入频道搜索两条腿，
     * 频道搜索按官方游标翻页），结果写进同一份索引库。
     *
     * 与上面 series/photos/hints 的 q 参数不同：那些只在**已有索引**里过滤，
     * 这个会发网络请求、拿新数据。搜完要重新拉 status 与列表才看得到新结果。
     */
    search: async (req: serviceModels.ResourceSearchRequest): Promise<serviceModels.ResourceSearchReport> =>
        unwrap(await ResourcesService.Search(req), "在线搜索失败"),
    /**
     * expandHint 把一条线索里的 t.me 链接逐条取回并落库。
     *
     * 线索是被判定为「文本清单/片单」的消息，正文里全是链接；这些链接此前只能看
     * 不能取，所以「线索一大堆、剧集只有一个」。取回后剧集 tab 才真的变多。
     * 取不回来的链接会出现在 failed 里（逐条给原因），不会被当成成功。
     */
    expandHint: async (
        sourceId: string,
        messageId: number
    ): Promise<serviceModels.HintExpandReport> =>
        unwrap(await ResourcesService.ExpandHint(sourceId, messageId), "取回线索链接失败"),
};

// ---- 本地 HTTP 服务（tdl --serve） ----

export const serveHttp = {
    start: async (req: serviceModels.ServeRequest) =>
        unwrap(await ServeService.Start(req), "启动本地服务失败"),
    stop: async (): Promise<serveModels.Status> => ServeService.Stop(),
    status: async (): Promise<serveModels.Status> => ServeService.Status(),
};

// ---- 应用内预览 / 播放 ----

export const player = {
    /** thumb 拿到一条媒体的缩略图地址（列表滚动用，几十 KB 秒出）。 */
    thumb: async (chatId: number, messageId: number, maxW = 640) =>
        unwrap(await PlayerService.Thumb(chatId, messageId, maxW), "取缩略图地址失败"),
    /** url 拿到一条媒体的原图 / 原视频地址（本地 HTTP，点开大图用）。 */
    url: async (chatId: number, messageId: number, name: string) =>
        unwrap(await PlayerService.URL(chatId, messageId, name), "取媒体地址失败"),
    /** open 拿到当前这条媒体的信息与地址（预览窗口用，带准确的文件名与大小）。 */
    open: async (chatId: number, messageId: number) =>
        unwrap(await PlayerService.Open(chatId, messageId), "打开媒体失败"),
    /** stop 关掉后台预览服务，释放端口。 */
    stop: async () => {
        try {
            await PlayerService.Stop();
        } catch {
            // 关闭失败不影响用户，只是端口晚一点释放。
        }
    },
};

// 类型再导出，方便页面直接引用。
export type {
    telegramModels,
    downloadModels,
    storeModels,
    serviceModels,
};
