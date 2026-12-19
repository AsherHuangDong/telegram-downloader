/**
 * 批量改名的纯函数：链接与导出页在客户端里一次改一批文件名，不用逐个弹另存为。
 *
 * 规则：先用「查找/替换」动主名，再套「名称模板」；模板支持
 * {name} 原名、{n} 序号、{ext} 扩展名，模板里没写 {ext} 时自动补上扩展名。
 */

export type BatchRenameOptions = {
    /** 原名里要替换掉的文字，空表示不替换。 */
    find: string;
    /** 替换成什么，空表示删掉。 */
    replace: string;
    /** 名称模板，空表示不改名、只做查找替换。 */
    template: string;
    /** 序号起点。 */
    start: number;
    /** 序号补零位数。 */
    pad: number;
};

/** splitName 拆出主名与扩展名（「.tar.gz」这类复合扩展只认最后一段）。 */
export const splitName = (full: string): {base: string; ext: string} => {
    const at = full.lastIndexOf(".");
    if (at <= 0) {
        return {base: full, ext: ""};
    }
    return {base: full.slice(0, at), ext: full.slice(at)};
};

/** batchRename 计算第 index 个（从 0 开始）文件的新名字。 */
export const batchRename = (
    current: string,
    index: number,
    opts: BatchRenameOptions
): string => {
    const {base, ext} = splitName(current);
    let stem = base;
    if (opts.find) {
        stem = stem.split(opts.find).join(opts.replace);
    }
    const tpl = opts.template.trim();
    if (!tpl) {
        return stem + ext;
    }
    const start = Math.max(0, opts.start || 0);
    const width = Math.min(6, Math.max(1, opts.pad || 1));
    const seq = String(start + index).padStart(width, "0");
    let full = tpl
        .replace(/\{name\}/gi, stem)
        .replace(/\{n\}/gi, seq)
        .replace(/\{ext\}/gi, ext);
    // 模板里没写 {ext} 就自动补扩展名，避免产出没有后缀的文件。
    if (!/\{ext\}/i.test(tpl) && ext) {
        full += ext;
    }
    return full;
};
