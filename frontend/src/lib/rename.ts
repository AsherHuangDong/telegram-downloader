/**
 * 批量改名的纯函数：链接与导出页在客户端里一次改一批文件名，不用逐个弹另存为。
 *
 * 规则：先用「查找/替换」动主名，再套「名称模板」；模板支持
 * {name} 原名、{n} 序号、{ext} 扩展名，模板里没写 {ext} 时自动补上扩展名。
 *
 * 「查找」默认按字面量替换；勾上「正则」后按正则匹配，替换串里可以用 $1、$2
 * 引用捕获组——文件名里夹着「剧名1-2」这种剧名+集数的情况，光靠字面替换
 * 动不了数字，得靠正则把数字单独拎出来。
 */

export type BatchRenameOptions = {
    /** 原名里要替换掉的内容，空表示不替换。 */
    find: string;
    /** 替换成什么，空表示删掉。 */
    replace: string;
    /** 名称模板，空表示不改名、只做查找替换。 */
    template: string;
    /** 序号起点。 */
    start: number;
    /** 序号补零位数。 */
    pad: number;
    /** 「查找」按正则解释（替换串支持 $1 捕获组）。 */
    useRegex?: boolean;
};

/** splitName 拆出主名与扩展名（「.tar.gz」这类复合扩展只认最后一段）。 */
export const splitName = (full: string): {base: string; ext: string} => {
    const at = full.lastIndexOf(".");
    if (at <= 0) {
        return {base: full, ext: ""};
    }
    return {base: full.slice(0, at), ext: full.slice(at)};
};

/** validateRegex 校验正则写法，给面板提前报错用；空模式视为合法。 */
export const validateRegex = (pattern: string): string => {
    if (!pattern) {
        return "";
    }
    try {
        new RegExp(pattern);
        return "";
    } catch (err) {
        return `正则写法有误：${(err as Error).message}`;
    }
};

/** findReplace 对主名做查找替换（字面量或正则），返回新主名与错误。 */
export const findReplace = (
    stem: string,
    opts: BatchRenameOptions
): {value: string; error: string} => {
    if (!opts.find) {
        return {value: stem, error: ""};
    }
    if (!opts.useRegex) {
        return {value: stem.split(opts.find).join(opts.replace), error: ""};
    }
    try {
        // 只换第一处还是全部：文件名的场景基本都想全部换，用 g。
        const re = new RegExp(opts.find, "g");
        return {value: stem.replace(re, opts.replace), error: ""};
    } catch (err) {
        return {value: stem, error: `正则写法有误：${(err as Error).message}`};
    }
};

/** batchRename 计算第 index 个（从 0 开始）文件的新名字。 */
export const batchRename = (
    current: string,
    index: number,
    opts: BatchRenameOptions
): string => {
    const {base, ext} = splitName(current);
    const stem = findReplace(base, opts).value;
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

/**
 * RANGE_PRESET 是「剧名1-2」这种「一个视频装第1到第2集」的整理规则：
 * 名字末尾的「数字-数字」被当成集数区间，改写成「剧名 第1-2集」，
 * 区间本身不动、不拆，也不碰扩展名。
 *
 * 匹配不上的（比如「剧名10-12 1080p」这种区间后面还有字的）保持原样，
 * 免得把分辨率之类的数字误当成集数。
 */
export const RANGE_PRESET = {
    find: "^(.*?)\\s*(\\d+)\\s*-\\s*(\\d+)$",
    replace: "$1 第$2-$3集",
};

/** rangePresetOptions 把区间预设拼成一套完整的改名规则。 */
export const rangePresetOptions = (): BatchRenameOptions => ({
    find: RANGE_PRESET.find,
    replace: RANGE_PRESET.replace,
    template: "{name}",
    start: 1,
    pad: 2,
    useRegex: true,
});
