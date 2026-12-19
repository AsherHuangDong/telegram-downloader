// 批量改名规则的断言脚本（Phase28）。
// 运行：npm run check:rename —— 先用 tsc 把 src/lib/rename.ts 编译到 .cache，再跑这里的断言。
import {batchRename, rangePresetOptions, splitName, validateRegex} from "../.cache/rename.js";

let failed = 0;
const check = (label, got, want) => {
    if (got === want) {
        console.log(`  ok   ${label} -> ${got}`);
        return;
    }
    failed += 1;
    console.log(`  FAIL ${label} -> ${got} (want ${want})`);
};

console.log("splitName");
check("普通扩展名", JSON.stringify(splitName("a.mp4")), '{"base":"a","ext":".mp4"}');
check("无扩展名", JSON.stringify(splitName("片段")), '{"base":"片段","ext":""}');
check("点开头", JSON.stringify(splitName(".env")), '{"base":".env","ext":""}');
check("复合扩展只认最后一段", JSON.stringify(splitName("a.tar.gz")), '{"base":"a.tar","ext":".gz"}');

const base = {find: "", replace: "", template: "", start: 1, pad: 2};

console.log("查找替换");
check(
    "替换主名不动扩展名",
    batchRename("VID_20240101_电影.mp4", 0, {...base, find: "VID_20240101_", replace: ""}),
    "电影.mp4"
);
check(
    "无扩展名也能替换",
    batchRename("片段一", 0, {...base, find: "一", replace: "1"}),
    "片段1"
);

console.log("名称模板");
check("模板 {name}", batchRename("电影.mp4", 0, {...base, template: "{name}"}), "电影.mp4");
check("模板带序号", batchRename("电影.mp4", 0, {...base, template: "{name}_{n}"}), "电影_01.mp4");
check("模板只写序号", batchRename("电影.mp4", 0, {...base, template: "第{n}集"}), "第01集.mp4");
check("模板写 {ext} 不重复补", batchRename("电影.mp4", 0, {...base, template: "{n}{ext}"}), "01.mp4");
check("起点与位数", batchRename("a.mp4", 2, {...base, template: "{n}", start: 10, pad: 3}), "012.mp4");
check("位数上限 6", batchRename("a.mp4", 0, {...base, template: "{n}", pad: 9}), "000001.mp4");
check(
    "模板+替换一起",
    batchRename("旧-电影.mp4", 1, {...base, find: "旧-", replace: "", template: "{name}_{n}"}),
    "电影_02.mp4"
);
check("无扩展名不补多余点", batchRename("片段", 0, {...base, template: "{name}_{n}"}), "片段_01");

console.log("正则（名字里夹着剧名+集数）");
check(
    "剧名1-2 改成 第1季第2集",
    batchRename("剧名1-2.mp4", 0, {
        ...base,
        useRegex: true,
        find: "^剧名(\\d+)-(\\d+)$",
        replace: "新剧名 第$1季第$2集",
    }),
    "新剧名 第1季第2集.mp4"
);
check(
    "正则只换数字，保留原名前后缀",
    batchRename("【剧名】01-02 高清.mp4", 0, {
        ...base,
        useRegex: true,
        find: "(\\d+)-(\\d+)",
        replace: "$1集$2话",
    }),
    "【剧名】01集02话 高清.mp4"
);
check(
    "正则+模板 {name}",
    batchRename("剧名12-3.mp4", 0, {
        ...base,
        useRegex: true,
        find: "(\\d+)-(\\d+)",
        replace: "$2-$1",
        template: "{name}_v2",
    }),
    "剧名3-12_v2.mp4"
);
check(
    "正则不匹配时原样",
    batchRename("别的名字.mp4", 0, {
        ...base,
        useRegex: true,
        find: "^剧名(\\d+)-(\\d+)$",
        replace: "新剧名",
    }),
    "别的名字.mp4"
);
check("合法正则不报错", validateRegex("^剧名(\\d+)-(\\d+)$"), "");
check(
    "非法正则给出提示",
    validateRegex("剧名(\\d+").startsWith("正则写法有误") ? "有提示" : "没提示",
    "有提示"
);
check("字面量里的括号不当正则", batchRename("a(1).mp4", 0, {...base, find: "(1)", replace: ""}), "a.mp4");

console.log("集数区间预设（一个视频装第1到第2集）");
const range = rangePresetOptions();
check("剧名1-2", batchRename("剧名1-2.mp4", 0, range), "剧名 第1-2集.mp4");
check("区间带空格", batchRename("剧名 3 - 4.mp4", 0, range), "剧名 第3-4集.mp4");
check("两位集数", batchRename("某剧10-12.mkv", 0, range), "某剧 第10-12集.mkv");
check("区间在中间不动", batchRename("剧名1-2 1080p.mp4", 0, range), "剧名1-2 1080p.mp4");
check("没有区间不动", batchRename("花絮.mp4", 0, range), "花絮.mp4");
check("纯数字不行", batchRename("2024.mp4", 0, range), "2024.mp4");

console.log(failed === 0 ? "ALL PASS" : `${failed} FAILED`);
process.exit(failed === 0 ? 0 : 1);
