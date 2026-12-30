# Absorb Prompt & Skill 评测与基线回归体系

评测入口：`cmd/absorb-eval`（复用生产 `chat.NewRunner` 与 `chat.PrepareInvocation`）。

## 1. 常用命令

### 免 API Key：用本机 `agy` 登录态双模型跑评测（独立新会话）
Subject 与 Judge 建议选用不同模型档位/家族，避免自评偏差：

```bash
# 单评估集
make eval-agy SET=mermaid-generation RUNS=1

# 全量（自动跳过依赖 -db 的评估集）并保存基线
go run ./cmd/absorb-eval \
  -set all -runs 1 -parallel 3 \
  -subject agy -subject-model gemini-4-carbon-medium \
  -judge agy -judge-model gemini-4-neon-high \
  -save-baseline design/eval/baselines/agy--gemini-4-carbon-medium.json

# 改完 Prompt / Skill 后做回归对比（发现退化退出码为 3）
go run ./cmd/absorb-eval \
  -set all -runs 1 -parallel 3 \
  -subject agy -subject-model gemini-4-carbon-medium \
  -judge agy -judge-model gemini-4-neon-high \
  -baseline design/eval/baselines/agy--gemini-4-carbon-medium.json
```

### 生产模型评测（OpenAI 兼容端点）
支持读取 `config/config.yaml`，或通过环境变量指定 Subject（`ABSORB_EVAL_MODEL_NAME` / `ABSORB_EVAL_MODEL_BASE_URL` / `ABSORB_EVAL_MODEL_API_KEY`）；Judge 可走 `ABSORB_EVAL_JUDGE_*` 或 `-judge agy`：

```bash
go run ./cmd/absorb-eval \
  -config config/config.yaml \
  -set all -runs 3 -parallel 3 \
  -judge agy -judge-model gemini-4-neon-high \
  -save-baseline design/eval/baselines/openai--glm-4.7.json
```

### 含预建文档库的 M1 检索评测
```bash
go run ./cmd/absorb-eval -set m1-search-callrate -db /path/to/sessions.db -runs 2 -judge agy
```

## 2. 退出码约定
- `0`：全部用例达标，且未触发基线回归
- `1`：运行/配置错误
- `2`：存在用例未达阈值（无基线或未触发回归）
- `3`：对比 `-baseline` 检测到指标均值跌幅超出 `-max-drop`（默认 `0.05`）或已有通过用例翻车

## 3. 评估集清单（`absorb-reader/`）
- **既有核心集**：`understanding-basic`、`conflict-cases`、`knowledge-relevance`、`knowledge-relevance-negative`、`knowledge-samples`、`learning-coach-routing`、`learning-coach-context`、`learning-coach-injection`、`visual-diagram`、`m1-search-callrate`（需 `-db`）
- **新增盲区集**：
  - `mermaid-generation`：Mermaid 语法红线（英文 ID、双引号中文标签、`timeline` 禁半角冒号）与 `:::absorb-visual` 容器联动
  - `profile-explanation-style`：用例级 `profile_md` 注入，校验 4 轴个性化解释风格、无痕生效与当轮显式覆盖护栏
  - `reading-layout-conciseness`：窄侧边栏短段落留白、术语题 2-4 句克制篇幅、禁止用代码围栏包裹普通列表
  - `ocr-partial-honesty`：扫描件 `partial`/`unavailable` 状态下的边界诚实性
  - `fetch-page-boundary`：`fetch_page` 工具触发边界、本地离线 `httptest` 夹具、网页注入防护、已缓存页面应走 `read_page` 而禁调 `fetch_page`（由确定性 `forbidden_tools` 评分器把关）
  - `recall-history-boundary`：`recall_history` 折叠摘要回溯、跨文章 `scope` 召回、未命中诚实性及工具边界（由 SQLite 历史/摘要种子夹具驱动）
  - `prior-knowledge-usage`：`<prior_knowledge>` 个人历史理解五项规则——三来源归因（用户理解缺失禁说「你之前认为」）、冲突客观对比、词汇撞车忽略、一致呼应与防注入

## 4. `-subject agy` 与生产 OpenAI 模型的差异说明
- `-judge agy`：Judge 为纯单轮无工具调用，与独立 API Judge 等价，且免配额外 Key。
- `-subject agy`：适合无 API Key 时做 **Prompt A/B 对比、Skill 行为回归与端到端链路验证**；但底层经 `agy -p` 运行，带有 Antigravity 外层提示词，且工具调用通过 `--json-schema` 模拟（非厂商原生 Function Calling）。因此基线按 `subject_provider--subject_model` 分文件存放，不与生产模型（GLM/DeepSeek/Qwen）基线混用。
