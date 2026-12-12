// 通用工具函数。

/** formatSize 把字节数格式化为可读文本。 */
export function formatSize(bytes: number): string {
    if (!bytes || bytes < 0) {
        return "0 B";
    }
    const units = ["B", "KB", "MB", "GB", "TB"];
    let value = bytes;
    let unit = 0;
    while (value >= 1024 && unit < units.length - 1) {
        value /= 1024;
        unit += 1;
    }
    return `${value.toFixed(unit === 0 ? 0 : 1)} ${units[unit]}`;
}

/** formatSpeed 把速度格式化为可读文本。 */
export function formatSpeed(bytesPerSecond: number): string {
    if (!bytesPerSecond || bytesPerSecond <= 0) {
        return "—";
    }
    return `${formatSize(bytesPerSecond)}/s`;
}

/** formatEta 把剩余秒数格式化为可读文本。 */
export function formatEta(seconds: number): string {
    if (seconds < 0 || !isFinite(seconds)) {
        return "—";
    }
    const s = Math.round(seconds);
    if (s < 60) {
        return `${s} 秒`;
    }
    const minutes = Math.floor(s / 60);
    const rest = s % 60;
    if (minutes < 60) {
        return `${minutes} 分 ${rest} 秒`;
    }
    const hours = Math.floor(minutes / 60);
    return `${hours} 小时 ${minutes % 60} 分`;
}

/** formatTime 把 Unix 时间戳格式化为本地时间。 */
export function formatTime(timestamp: number): string {
    if (!timestamp) {
        return "";
    }
    return new Date(timestamp * 1000).toLocaleString("zh-CN", {
        year: "numeric",
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        minute: "2-digit",
    });
}

/** formatDateTime 格式化 ISO 时间字符串。 */
export function formatDateTime(iso: string): string {
    if (!iso) {
        return "";
    }
    const d = new Date(iso);
    if (isNaN(d.getTime())) {
        return iso;
    }
    return d.toLocaleString("zh-CN", {
        year: "numeric",
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        minute: "2-digit",
    });
}

/** errorMessage 从任意异常中提取可展示的文案。 */
export function errorMessage(err: unknown): string {
    if (err instanceof Error) {
        return err.message;
    }
    if (typeof err === "string") {
        return err;
    }
    return "发生未知错误";
}

/** isNearBottom 判断滚动容器是否已接近底部（用于滚动到底自动加载）。 */
export function isNearBottom(el: HTMLElement | null, threshold = 160): boolean {
    if (!el) {
        return false;
    }
    return el.scrollHeight - el.scrollTop - el.clientHeight <= threshold;
}

/** extIcon 根据扩展名返回一个小图标标识。 */
export function extIcon(ext: string): string {
    switch (ext.toLowerCase()) {
        case "jpg":
        case "jpeg":
        case "png":
        case "gif":
        case "webp":
        case "bmp":
            return "🖼";
        case "mp4":
        case "mkv":
        case "avi":
        case "mov":
        case "webm":
            return "🎬";
        case "mp3":
        case "flac":
        case "wav":
        case "m4a":
        case "ogg":
            return "🎵";
        case "zip":
        case "rar":
        case "7z":
        case "tar":
        case "gz":
            return "🗜";
        case "pdf":
            return "📕";
        case "doc":
        case "docx":
        case "txt":
        case "md":
            return "📄";
        default:
            return "📎";
    }
}
