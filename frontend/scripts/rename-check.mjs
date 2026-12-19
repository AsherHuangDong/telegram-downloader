// 批量改名规则的断言脚本（Phase28）。
// 运行：npm run check:rename —— 先用 tsc 把 src/lib/rename.ts 编译到 .cache，再跑这里的断言。
import {batchRename, splitName} from "../.cache/rename.js";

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

console.log(failed === 0 ? "ALL PASS" : `${failed} FAILED`);
process.exit(failed === 0 ? 0 : 1);
