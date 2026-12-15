/**
 * verify-l1.js —— L1 结构保真转换器验证
 *
 * 用真实 EPUB 章节节点树（extract-xhtml-tree.py 产出）跑 structured-to-md.js，
 * 对 h1-h6 / 表格 / 列表 / 代码块 / 图片做机器断言，并输出规模与预览。
 * 用法：node scripts/verify-l1.js <tree.json> [report.json]
 */
const fs = require("fs");
const path = require("path");
const converter = require("../js/document/structured-to-md.js");

const treePath = process.argv[2];
if (!treePath) {
  console.error("usage: node scripts/verify-l1.js <tree.json> [report.json]");
  process.exit(2);
}
const data = JSON.parse(fs.readFileSync(treePath, "utf8"));
const expected = data.node_stats || {};
// 全量转换（不截断）用于结构断言；100K 截断另测
const result = converter.convert(data.tree, { assumeStructured: true, maxChars: 0 });
const md = result.markdown;
const stats = result.stats;
const capped = converter.convert(data.tree, { assumeStructured: true });

const rows = [];
function check(name, actual, want) {
  const ok = actual === want;
  rows.push({ name, actual, want, ok });
  console.log("  [" + (ok ? "PASS" : "FAIL") + "] " + name + ": actual=" + actual + " want=" + want);
}

console.log("=== L1 结构保真断言（真实 EPUB 章节）===");
console.log("source: " + (data.source ? path.basename(data.source) : "n/a"));
console.log("chapter: " + data.chapter);
console.log("");
check("h1 count", stats.headingLevels[1] || 0, expected.h1 || 0);
check("h2 count", stats.headingLevels[2] || 0, expected.h2 || 0);
check("h3 count", stats.headingLevels[3] || 0, expected.h3 || 0);
check("table count", stats.tables.length, expected.table || 0);
check("image count", stats.images.length, expected.img || 0);
check("code block count", stats.codeBlocks, expected.pre || 0);

console.log("\n=== 形态断言 ===");
const shape = [
  ["标题行还原", /^#{1,6} /m.test(md)],
  ["管道表头分隔行", /^\|[\s|-]+\|$/m.test(md)],
  ["代码块围栏", /```/.test(md)],
  ["列表标记", /^[-*] |^\d+\. /m.test(md)],
  ["100K 截断生效并带标记", capped.stats.truncated === true && /已截断/.test(capped.markdown)],
];
shape.forEach(function (c) {
  rows.push({ name: c[0], ok: c[1] });
  console.log("  " + (c[1] ? "PASS" : "FAIL") + " - " + c[0]);
});

console.log("\n=== 规模 ===");
console.log("  full markdown chars: " + md.length + "  capped(100K) chars: " + capped.markdown.length + "  capped truncated: " + capped.stats.truncated);
console.log("  headings: " + Object.values(stats.headingLevels || {}).reduce((a, b) => a + b, 0) +
            "  tables: " + stats.tables.length + "  codeBlocks: " + stats.codeBlocks +
            "  images: " + stats.images.length);

console.log("\n=== markdown 预览（前 24 行）===");
md.split("\n").slice(0, 24).forEach(function (line) { console.log("  " + line); });

const allPass = rows.every(function (r) { return r.ok; });
const report = {
  verified_at: new Date().toISOString(),
  source: data.source || "",
  chapter: data.chapter || "",
  expected_nodes: expected,
  actual_stats: stats,
  capped_stats: { chars: capped.markdown.length, truncated: capped.stats.truncated },
  assertions: rows,
  all_passed: allPass,
  sample_markdown_head: md.split("\n").slice(0, 40).join("\n"),
};
const reportPath = process.argv[3] ||
  path.resolve(__dirname, "../../docs/research/wps-integration/artifacts/l1-conversion-report.json");
fs.mkdirSync(path.dirname(reportPath), { recursive: true });
fs.writeFileSync(reportPath, JSON.stringify(report, null, 2), "utf8");
console.log("\nwrote " + reportPath + "  all_passed=" + allPass);
process.exit(allPass ? 0 : 1);
