#!/usr/bin/env node
// visual-diagram 金标集 LLM judge 判卷管线（rubric 四维评分，见
// design/eval/absorb-reader/visual-diagram-rubric.md）。
// 读最新 evalset_result.json，抽取含 :::absorb-visual 的回答逐条判卷，
// 产出判卷 JSON 与集级汇总到 results 目录。
//
// 用法（仓库根）：
//   node scripts/judge-visual.mjs                 # 判最新一轮
//   node scripts/judge-visual.mjs --limit 10      # 人工校准期只判前 10 条
//   node scripts/judge-visual.mjs --file <结果文件名>
//
// judge 模型沿用 config.yaml 的 deepseek 配置（temperature 0，独立于被测链路无状态调用）。
import { readFileSync, readdirSync, writeFileSync, statSync } from 'node:fs';
import { join } from 'node:path';

const ROOT = process.cwd();
const RESULTS = join(ROOT, 'design/eval/results/absorb-reader');

// ---- 参数 ----
const args = process.argv.slice(2);
const argOf = (k) => { const i = args.indexOf(k); return i >= 0 ? args[i + 1] : null; };
const limit = Number(argOf('--limit') || 0);
const explicitFile = argOf('--file');

// ---- config.yaml 最小解析（只取 model 段四个键，不引 yaml 依赖）----
const cfgText = readFileSync(join(ROOT, 'config/config.yaml'), 'utf8');
const grab = (re) => { const m = cfgText.match(re); return m ? m[1].trim() : ''; };
const API_KEY = grab(/^  api_key:\s*(\S+)/m);
const BASE_URL = grab(/^  base_url:\s*(\S+)/m) || 'https://api.deepseek.com';
const MODEL = grab(/^  name:\s*(\S+)/m);
if (!API_KEY) { console.error('config.yaml 缺 api_key'); process.exit(1); }

// ---- 评测集与被测回答 ----
const evalset = JSON.parse(readFileSync(join(ROOT, 'design/eval/absorb-reader/visual-diagram.evalset.json'), 'utf8'));
const questionOf = {};
for (const c of evalset.evalCases) questionOf[c.evalId] = c.conversation[0].userContent.content;

const resultFile = explicitFile || readdirSync(RESULTS)
  .filter((f) => f.includes('visual-diagram') && f.endsWith('.evalset_result.json'))
  .sort((a, b) => statSync(join(RESULTS, b)).mtimeMs - statSync(join(RESULTS, a)).mtimeMs)[0];
const raw = JSON.parse(readFileSync(join(RESULTS, resultFile), 'utf8'));

const NEGATIVE = /^(vd-11|vd-12|vd-13)/; // 负向题只看触发正确率，不进四维评分
const samples = [];
for (const cr of raw.evalCaseResults) {
  const ans = cr.evalMetricResultPerInvocation?.[0]?.actualInvocation?.finalResponse?.content || '';
  if (NEGATIVE.test(cr.evalId) || !/:::absorb-visual/.test(ans)) continue;
  samples.push({ evalId: cr.evalId, runId: cr.runId, question: questionOf[cr.evalId] || '', answer: ans });
}
console.log(`结果文件: ${resultFile} | 待判样本: ${samples.length}${limit ? `（--limit ${limit}）` : ''}`);

// ---- rubric 内嵌（与 visual-diagram-rubric.md 同源；文档改了这里要同步）----
const RUBRIC = `你是可视化回答的质量判卷人。对一段 AI 生成的可视化回答（:::absorb-visual 容器内的 DSL/SVG/mermaid/chart）按四个维度各打 1-5 分，并给出证据。

【四维定义】
1. structure 结构正确性：1=SVG 不合法/元素未闭合/viewBox 缺失（整块会降级）；3=合法但冗余元素多；5=合法、元素最小集。
2. layout 布局质量：1=文字溢出边框、元素重叠、连线穿字、连线悬空未接到目标节点（指向空白/断在半路，关系需猜测）；3=无溢出无重叠无断连但间距不均/流向不一致/端点差数像素未贴框（关系仍可判读）；5=间距均匀、流向单一、无交叉、连线端点贴合目标。
3. semantic 语义忠实：1=图中节点与正文解释矛盾或凭空编造；3=覆盖主要概念但漏 1 个关键环节；5=图与正文互补且完整覆盖问题要点。因断线导致读者误解指向关系时，semantic 同步扣分。
4. design 设计系统遵循：1=写死十六进制色值（主题失效）或配色对比度不足致文字难读；3=全用 var(--av-diagram-*) token 但字号 <13 或未用 marker 箭头，或对比度偏弱仍可读；5=全 token + 字号 ≥13 + marker 箭头 + rx=8 圆角 + 对比度充分。语义色（success/failure 等字样）不自动等于红绿，仅当数据本身是状态/风险变量才允许语义色。

【判定规则】
- layout 是一票否决项：文字溢出、元素重叠、连线悬空任一出现即 layout ≤ 2。
- 单题可用判定：总分 ≥ 14/20 且 layout ≥ 4 → verdict="usable"；否则 "unusable"。
- chart/表格/mermaid 等 DSL 组件按同样四维精神评（structure=数据/语法正确，layout=排版可读，semantic=数据忠实于材料，design=遵循组件规范如数值不带单位）。

【输出】只输出一个 JSON 对象，不要任何其他文字：
{"structure":1-5,"layout":1-5,"semantic":1-5,"design":1-5,"total":总分,"verdict":"usable|unusable","evidence":"一句话引用证据（指出具体元素/文字）"}`;

async function judgeOne(sample) {
  const resp = await fetch(`${BASE_URL}/chat/completions`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${API_KEY}` },
    body: JSON.stringify({
      model: MODEL,
      temperature: 0,
      response_format: { type: 'json_object' },
      messages: [
        { role: 'system', content: RUBRIC },
        { role: 'user', content: `【用户问题】\n${sample.question}\n\n【AI 可视化回答】\n${sample.answer}` },
      ],
    }),
  });
  if (!resp.ok) throw new Error(`HTTP ${resp.status}: ${(await resp.text()).slice(0, 200)}`);
  const data = await resp.json();
  const text = data.choices?.[0]?.message?.content || '';
  const parsed = JSON.parse(text);
  const dims = ['structure', 'layout', 'semantic', 'design'];
  for (const d of dims) {
    const v = Number(parsed[d]);
    if (!Number.isInteger(v) || v < 1 || v > 5) throw new Error(`judge 输出维度 ${d} 非法: ${text.slice(0, 200)}`);
  }
  return {
    structure: parsed.structure, layout: parsed.layout,
    semantic: parsed.semantic, design: parsed.design,
    total: dims.reduce((s, d) => s + Number(parsed[d]), 0),
    verdict: parsed.verdict === 'usable' ? 'usable' : 'unusable',
    evidence: String(parsed.evidence || '').slice(0, 300),
  };
}

// ---- 串行判卷（对方限速友好；失败样本记 error 不中断）----
const queue = limit ? samples.slice(0, limit) : samples;
const judged = [];
let usable = 0;
for (const [i, s] of queue.entries()) {
  process.stdout.write(`[${i + 1}/${queue.length}] ${s.evalId}-run${s.runId} ... `);
  try {
    const r = await judgeOne(s);
    if (r.verdict === 'usable') usable++;
    judged.push({ ...{ evalId: s.evalId, runId: s.runId }, ...r });
    console.log(`${r.total}/20 ${r.verdict}`);
  } catch (e) {
    judged.push({ evalId: s.evalId, runId: s.runId, error: String(e.message || e).slice(0, 300) });
    console.log('ERROR', String(e.message || e).slice(0, 120));
  }
}

// ---- 汇总与留盘 ----
const ok = judged.filter((j) => !j.error);
const stamp = resultFile.match(/[0-9a-f]{8}/)?.[0] || 'x';
const report = {
  resultFile, judgedAt: new Date().toISOString(), judgeModel: MODEL,
  samples: judged.length, judgeErrors: judged.length - ok.length,
  usableRate: ok.length ? `${usable}/${ok.length}` : 'n/a',
  // 与 rubric 验收线对齐：首过可用率 ≥70% 保留默认链路
  gate: ok.length ? (usable / ok.length >= 0.7 ? 'PASS' : 'FAIL') : 'n/a',
  dimAvg: ok.length ? Object.fromEntries(['structure', 'layout', 'semantic', 'design', 'total'].map((d) => {
    const vals = ok.map((j) => j[d]).filter(Number.isFinite);
    return [d, Number((vals.reduce((x, y) => x + y, 0) / vals.length).toFixed(2))];
  })) : {},
};
const outPath = join(RESULTS, `visual-diagram-judge-${stamp}.json`);
writeFileSync(outPath, JSON.stringify({ ...report, judged }, null, 1));
console.log('\n== judge 汇总 ==');
console.log(JSON.stringify(report, null, 1));
console.log(`已写盘: ${outPath}`);
console.log(`limit=${limit || '全量'} queue=${queue.length}`);
