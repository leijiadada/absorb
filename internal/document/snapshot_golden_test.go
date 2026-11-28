package document_test

// snapshot_golden_test.go —— 行为基线快照（design/document-lib-design.md §13.1）：
// 固定语料走生产摄入链（BuildIndex）与生产检索链（search_document 工具全链），
// 产物全量落 golden；后续迁移每步 diff，抓 eval 断言未覆盖的行为漂移
// （并列 tie、浮点累加序、隐式 map 序等）。文档 ID/chunk ID 为 UUID，不入
// golden，以语料 key + chunk_index 定位。
//
// 门控：ABSORB_SNAPSHOT=write 重写 golden；默认逐字节比对。
//
// 重生成：$env:ABSORB_SNAPSHOT="write"; go test ./internal/document/ -run TestSnapshotGolden -count=1

import (
	pkgdoc "absorb-agent/pkg/document"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"absorb-agent/internal/document"
	"absorb-agent/internal/document/extract"
	"absorb-agent/internal/retrieval"
	_ "absorb-agent/internal/store/sqlite"
	"absorb-agent/internal/store/storage"
	searchdoc "absorb-agent/tool/search_document"
)

// 语料三份，覆盖三条切块路径：markdown 标题分区（chunker v4）、纯文本滑动
// 窗口（v3 路径 + 重叠吸附）、\f 分页正文（工具层页号标注）。
// §F§ 为围栏反引号占位（Go 原始字符串字面量不能包含反引号）。
const snapDoc1 = `# 部署指南

本手册覆盖从零开始的部署流程：环境准备、容器编排、网络接入、服务启动、故障排查与升级回滚。所有示例以容器化部署为主线，单机与集群形态均适用。

## 环境准备

部署前确认三项前置条件：操作系统版本满足内核要求、容器运行时已安装并启动、目标网络可以访问镜像仓库。镜像仓库地址写入配置文件 config.yaml，默认指向内部 registry，凭证经环境变量注入。

磁盘预留至少 20GB：镜像层、日志卷与数据库数据各占三分之一。内存按服务角色分配，网关 512MB 起步，应用容器 2GB 起步，数据库按数据量另行估算。

## 容器编排配置

编排文件声明服务依赖关系，数据库容器先于应用容器启动，健康检查通过后才接入流量。镜像标签固定小版本号，避免自动升级引入不兼容变更。

§F§yaml
services:
  gateway:
    image: registry.internal/gateway:2.4
    ports:
      - "8443:8443"
    depends_on:
      - database
  application:
    image: registry.internal/app:2.4.1
    environment:
      - DB_HOST=database
§F§

滚动升级时先扩容再缩容，保证任意时刻至少两个副本在线。副本间经服务发现互相寻址，配置中心下发同一份订阅列表。

## Docker 部署方式

单机部署使用 compose 一条命令拉起全部服务；数据卷挂载到宿主目录，容器重建不丢数据。容器日志统一写入本地卷，按天轮转，保留三十天。

环境变量注入密钥与连接串，禁止把密钥写进镜像层；构建参数只传非敏感配置。镜像构建走多阶段构建，最终镜像不含编译工具链，体积与攻击面同步收敛。

## 网络与代理

出网流量经统一代理出口，镜像拉取与外部 API 调用共用同一代理配置。内网服务之间直连，不绕行代理；代理地址变更只改配置文件一处。

入网端口收敛到网关 8443 与管理台 9000，其余端口仅在容器网络内部开放。证书到期前三十天告警，续期脚本自动替换网关证书并热加载。

## 故障排查

服务起不来时先看容器状态与健康检查日志，再看启动日志的报错段。端口冲突是最常见原因：8443 被占用时网关启动即失败，换端口或释放占用者即可恢复。

镜像拉取失败检查仓库凭证与代理配置；数据库连接池耗尽表现为请求批量超时，调大连接池上限或降低并发。磁盘写满导致日志写入失败时，清理旧日志卷并临时调低日志级别。

## 升级与回滚

升级前备份配置文件与数据库快照，记录当前镜像标签。回滚即把镜像标签切回上一版本，编排文件无需改动；数据结构不兼容的升级必须先跑迁移脚本再切流量。
`

const snapDoc2 = `认知负荷理论解释了学习材料为什么难懂：工作记忆一次只能加工大约四个信息组块，超出的部分没有进入加工通道就被丢弃。降低外在负荷的手段是把材料组织成自解释的结构，让读者不必在碎片之间来回跳转拼接。结构化的材料自带路标，读者把注意力花在关系上而不是定位上。

工作记忆的容量限制因人而异，但差异主要来自先验知识而不是天赋。专家把熟悉的材料压缩成大组块，同样的材料占用的加工槽位更少；新手面对同样的材料，每个术语都要单独占用一个槽位。这解释了同一本书为什么有人读起来顺畅、有人读起来吃力。组块化是可训练的：先掌握小单元，再把小单元打包成更大的模式，加工槽位的使用效率随之提高。

遗忘曲线描述记忆保持随时间衰减的规律：学习结束后二十分钟内遗忘四成，一天后遗忘七成，一周后趋于平缓。对抗遗忘的有效手段不是延长单次学习时间，而是按间隔重复检索——每次成功检索都会把遗忘曲线的整体斜率压平一截。间隔的安排服从扩展原则：记得越牢，下一次复习的间隔拉得越长，总次数反而更少。

检索练习的效果优于重复阅读，因为提取过程本身在重构记忆痕迹。重复阅读制造熟悉感，熟悉感被误判为掌握；检索练习制造困难感，困难感恰恰说明记忆通道在被激活。学习者感觉吃力的方法往往更有效，这个反直觉结论在多项实验中反复出现。测试不只是测量工具，测试本身就是最强的学习事件之一。

注意力分散的原因可以分为两类：环境噪音抢占注意力通道，以及任务切换留下的注意力残留。多任务并行并不真的并行，每次切换都要付出重建上下文的代价，切换越频繁，单位时间的有效加工越少。批处理同类任务、关闭通知、把交接点安排在自然段落边界，是三条可直接执行的对策。注意力残留的长短取决于上一任务的未完成度，未完成度越高残留越重，这也是打断式协作效率低下的机制解释。

睡眠承担记忆巩固职能：清醒时形成的痕迹在睡眠中重放并转存到长期存储，剥夺睡眠的代价集中在第二个晚上才显现。睡前复习的材料保持率更高，熬夜突击的收益集中在短期，代价落在巩固环节。安排学习节奏时把难点放在精力高位、把复习放在睡前，是对巩固机制的直接利用。

理解与记忆是两条通道：理解依赖组块之间的关系网络，记忆依赖提取线索的丰富程度。只有理解没有提取练习，知识在两周后大幅流失；只有机械重复没有理解，提取线索贫弱，换一个提问角度就检索失败。有效的学习安排是先建立关系网络，再按间隔安排提取练习，两条通道互相供给线索。
`

const snapDoc3 = `年度财务报告（摘要）\f第一节 经营概览：本年度营业收入同比增长百分之十八，主营业务占比进一步提升。收入结构中订阅服务贡献过半，续费率维持高位，新客获取成本较上年下降。分区域看，境内市场贡献主要增量，海外市场恢复性增长，渠道库存回到健康水位。客户结构继续优化，头部客户留存稳定，腰部客户扩容明显，长尾客户经自助化渠道承接，服务成本可控。全年新增签约客户数量创历史新高，大客户直销与伙伴分销两条腿走路，覆盖行业从泛互联网扩展到制造与金融。\f第二节 盈利能力：综合毛利率较上年提升一点二个百分点，规模效应摊薄了交付成本。费用率保持稳定，研发投入占营业收入比重维持两位数。单位经济模型改善来自交付自动化与采购集中度提升，两项合计贡献大部分毛利增量。营业利润率同步改善，净利率受汇兑损益扰动小幅波动，剔除一次性项目后趋势向上。人效指标持续爬坡，人均产出与人均毛利均创新高，组织扩张节奏与收入增长匹配。\f第三节 营运效率：应收账款周转天数缩短，经营现金流净额为正且与净利润匹配。存货周转保持健康，预收款项增加指向订单能见度提升。资本开支集中在产能与工具链，在建工程转固节奏与订单节奏匹配。应付账款周期与上游议价能力同步改善，营运资金占用持续下降，现金转换周期处于近年最优区间。合同负债结构与交付计划对齐，收入确认节奏可预期性增强，季度间波动收窄。\f第四节 研发与创新：报告期内完成三代产品平台迭代，核心组件自研比例提升。专利与软著数量稳步增长，关键技术节点全部自主可控。研发流程引入持续交付与自动化测试，缺陷密度下降，发布周期从双周缩短到按日。开源社区贡献形成正向循环，外部组件选型建立安全审查与许可合规基线。\f第五节 组织与治理：本年度完成股权激励计划第二期授予，核心团队稳定性增强。董事会运作规范，审计与薪酬委员会履职充分，内控缺陷整改闭环。数据安全与个人信息保护体系通过第三方认证，安全事件零重大发生。员工培训人均时长提升，关键岗位继任者计划覆盖率达到目标水位。\f第六节 风险提示：汇率波动影响海外收入折算，原材料价格上行压制下半年毛利率。上述因素已在预算中量化，并对冲部分敞口。管理层判断关键假设的敏感区间，超出区间时启动价格与成本联动机制。供应链单一来源项完成第二供应商导入，集中度风险显著降低；合规与数据安全投入按计划推进，为海外业务扩张提供前提。行业政策变化纳入常态化跟踪，重大政策发布后十个工作日内完成影响评估。
`

// snapshotDoc 语料描述：key 作 golden 定位键（docId 是运行期 UUID，不入快照）。
type snapshotDoc struct {
	key, url, title, text string
}

func snapshotCorpus() []snapshotDoc {
	r := strings.NewReplacer("§F§", "`")
	return []snapshotDoc{
		{"doc1", "mem://deploy-manual", "工程部署手册", r.Replace(snapDoc1)},
		{"doc2", "mem://cognition-essay", "认知科学长文", snapDoc2},
		{"doc3", "mem://finance-report", "年度财务报告", strings.ReplaceAll(snapDoc3, `\f`, "\f")},
	}
}

// snapshotQuery 查询集：scope 为 all（多样性轮转路径）或 single:<key>
//（去重路径；doc3 分页时附加页号标注）。
type snapshotQuery struct {
	query string
	scope string
}

func snapshotQueries() []snapshotQuery {
	return []snapshotQuery{
		{"Docker 部署方式", "single:doc1"},
		{"容器编排 配置文件", "single:doc1"},
		{"服务起不来怎么排查", "single:doc1"},
		{"端口冲突", "single:doc1"},
		{"镜像拉取失败", "all"},
		{"工作记忆容量限制", "single:doc2"},
		{"遗忘曲线的规律", "single:doc2"},
		{"认知负荷为什么会超载", "single:doc2"},
		{"注意力分散的原因", "single:doc2"},
		{"记忆保持的时间规律", "all"},
		{"毛利率变化趋势", "single:doc3"},
		{"应收账款周转", "single:doc3"},
		{"营业收入同比增长", "single:doc3"},
		{"经营现金流净额", "all"},
		{"GraphRAG 架构", "all"},
		{"不存在的量子暗物质词条", "all"},
	}
}

// snapshotEmbedder 确定性词袋向量：单字+双字特征哈希落桶，词面重叠越多夹角
// 越小——余弦路产生非平凡且完全可复现的排序。
type snapshotEmbedder struct{}

func (snapshotEmbedder) Model() string { return "snapshot-fake-1" }

func (snapshotEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range out {
		out[i] = snapshotVector(texts[i])
	}
	return out, nil
}

func (snapshotEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	return snapshotVector(text), nil
}

func snapshotVector(text string) []float32 {
	const dim = 64
	v := make([]float32, dim)
	runes := []rune(strings.ToLower(text))
	for i := 0; i < len(runes); i++ {
		snapAddFeature(v, string(runes[i]))
		if i+1 < len(runes) {
			snapAddFeature(v, string(runes[i:i+2]))
		}
	}
	return v
}

func snapAddFeature(v []float32, feat string) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(feat))
	sum := h.Sum32()
	idx := int(sum) % len(v)
	if (sum>>16)&1 == 0 {
		v[idx]++
	} else {
		v[idx]--
	}
}

// snapshotCosine 与 retrieval.TopKByCosine 同公式同累加序（标注用参考实现）。
func snapshotCosine(q, v []float32) float64 {
	var dot, nq, nv float64
	for j := range v {
		dot += float64(q[j]) * float64(v[j])
		nq += float64(q[j]) * float64(q[j])
		nv += float64(v[j]) * float64(v[j])
	}
	if nq == 0 || nv == 0 {
		return 0
	}
	return dot / (math.Sqrt(nq) * math.Sqrt(nv))
}

// snapshotReranker 确定性伪精排：query+text 哈希映射到 [-1,0) 分数，
// 足以触发精排池重排且完全可复现。
type snapshotReranker struct{}

func (snapshotReranker) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	out := make([]float64, len(docs))
	for i, d := range docs {
		h := fnv.New32a()
		fmt.Fprintf(h, "%s\x00%s", query, d)
		out[i] = -float64(h.Sum32()%1000) / 1000.0
	}
	return out, nil
}

type snapChunkDump struct {
	Doc         string `json:"doc"`
	ChunkIndex  int    `json:"chunkIndex"`
	SectionPath string `json:"sectionPath"`
	Content     string `json:"content"`
	SearchText  string `json:"searchText"`
	StartOffset int    `json:"startOffset"`
	EndOffset   int    `json:"endOffset"`
	TokenCount  int    `json:"tokenCount"`
	ContentHash string `json:"contentHash"`
}

type snapCandDump struct {
	Doc        string  `json:"doc"`
	ChunkIndex int     `json:"chunkIndex"`
	Score      float64 `json:"score"`
}

type snapFusedDump struct {
	Doc        string `json:"doc"`
	ChunkIndex int    `json:"chunkIndex"`
	Matched    string `json:"matched"`
}

type snapCaseDump struct {
	Query   string          `json:"query"`
	Scope   string          `json:"scope"`
	Tool    json.RawMessage `json:"tool"`
	Lexical []snapCandDump  `json:"lexical"`
	Vector  []snapCandDump  `json:"vector"`
	Fused   []snapFusedDump `json:"fused"`
}

func TestSnapshotGolden(t *testing.T) {
	writeMode := os.Getenv("ABSORB_SNAPSHOT") == "write"
	dir := filepath.Join("testdata", "snapshot")
	chunksPath := filepath.Join(dir, "chunks.json")
	hitsPath := filepath.Join(dir, "hits.json")

	// 共享单例注入确定性替身；结束恢复未配置态，不污染同包其他测试。
	emb := snapshotEmbedder{}
	retrieval.SetSharedEmbedder(emb)
	retrieval.SetSharedReranker(snapshotReranker{}, 16)
	retrieval.SetSharedRerankLexSeed(25)
	t.Cleanup(func() {
		retrieval.SetSharedEmbedder(nil)
		retrieval.SetSharedReranker(nil, 0)
	})

	ctx := context.Background()
	st, err := storage.New("sqlite", filepath.Join(t.TempDir(), "snap.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()
	const app, user = "snapshot-app", "snapshot-user"

	corpus := snapshotCorpus()
	docIDOf := make(map[string]string, len(corpus)) // key → documents.id
	for _, d := range corpus {
		doc, err := st.UpsertDocument(ctx, app, user, d.url, d.title)
		if err != nil {
			t.Fatalf("upsert %s: %v", d.key, err)
		}
		dc := &storage.DocumentContent{
			URL:              d.url,
			ContentText:      d.text,
			CharCount:        len([]rune(d.text)),
			ContentType:      "text/markdown",
			ByteSize:         int64(len(d.text)),
			ExtractionStatus: extract.StatusReady,
			FetchedAt:        time.Now(),
		}
		if err := st.SaveDocumentContent(ctx, app, user, dc); err != nil {
			t.Fatalf("save content %s: %v", d.key, err)
		}
		document.NewService(st, nil, app, user).WithEmbedder(emb).BuildIndex(ctx, doc.ID, dc)
		state, err := st.LoadDocumentIndexState(ctx, app, user, doc.ID)
		if err != nil || state == nil || state.IndexStatus != storage.IndexStatusReady {
			t.Fatalf("index not ready (%s): %+v err=%v", d.key, state, err)
		}
		if state.VectorStatus != storage.VectorStatusReady {
			t.Fatalf("vectors not ready (%s): %+v", d.key, state)
		}
		docIDOf[d.key] = doc.ID
	}

	// 摄入产物快照：chunks 全量序列化（块边界/面包屑/分词文本/哈希）。
	var chunkRows []snapChunkDump
	for _, d := range corpus {
		chunks, err := st.LoadDocumentChunks(ctx, app, user, docIDOf[d.key])
		if err != nil {
			t.Fatalf("load chunks %s: %v", d.key, err)
		}
		for _, c := range chunks {
			chunkRows = append(chunkRows, snapChunkDump{
				Doc: d.key, ChunkIndex: c.ChunkIndex, SectionPath: c.SectionPath,
				Content: c.Content, SearchText: c.SearchText,
				StartOffset: c.StartOffset, EndOffset: c.EndOffset,
				TokenCount: c.TokenCount, ContentHash: c.ContentHash,
			})
		}
	}
	chunksJSON, err := json.MarshalIndent(struct {
		Chunks []snapChunkDump `json:"chunks"`
	}{chunkRows}, "", "  ")
	if err != nil {
		t.Fatalf("marshal chunks: %v", err)
	}

	// 检索链快照：生产工具全链（融合+精排池+裁剪+页号+渲染）+ 候选级标注
	// （词法 bm25 / 向量余弦 / 融合 matched，经迁移不变的参考实现计算）。
	keyOf := make(map[string]string, len(corpus)) // documentID → key
	for k, id := range docIDOf {
		keyOf[id] = k
	}
	anonKey := func(docID string) string {
		if k, ok := keyOf[docID]; ok {
			return k
		}
		return docID
	}
	scopeIDs := func(scope string) []string {
		if k, ok := strings.CutPrefix(scope, "single:"); ok {
			return []string{docIDOf[k]}
		}
		return nil
	}
	a := pkgdoc.SharedAnalyzer()
	var cases []snapCaseDump
	for _, qc := range snapshotQueries() {
		c := snapCaseDump{Query: qc.query, Scope: qc.scope}
		args, err := json.Marshal(map[string]any{"query": qc.query, "top_k": 6})
		if err != nil {
			t.Fatalf("marshal args: %v", err)
		}
		ids := scopeIDs(qc.scope)
		// 生产工具全链：注入真实依赖（storage 三接口 + 共享 fake embedder/reranker）
		toolCtx := searchdoc.WithDocumentQueryState(ctx, st, emb, st, st, app, user, ids)
		res, err := searchdoc.NewSearchDocumentTool().Call(toolCtx, args)
		if err != nil {
			t.Fatalf("tool call (%s): %v", qc.query, err)
		}
		if tb, err := json.Marshal(res); err != nil {
			t.Fatalf("marshal tool output: %v", err)
		} else {
			c.Tool = tb
		}

		lex50, err := st.SearchDocumentChunks(ctx, app, user, a.QueryExpression(qc.query), ids, 50)
		if err != nil {
			t.Fatalf("lexical search (%s): %v", qc.query, err)
		}
		qv, err := emb.EmbedQuery(ctx, qc.query)
		if err != nil {
			t.Fatalf("embed query (%s): %v", qc.query, err)
		}
		vhits, vrows, err := st.LoadVectorHits(ctx, app, user, emb.Model(), ids)
		if err != nil {
			t.Fatalf("load vectors (%s): %v", qc.query, err)
		}
		vec50 := retrieval.TopKByCosine(vhits, vrows, qv, 50)
		fused := retrieval.FuseRRF(lex50, vec50, 50)

		vecRow := make(map[string][]float32, len(vrows)) // docID#chunkIndex → 向量
		for i := range vhits {
			vecRow[vhits[i].DocumentID+"#"+fmt.Sprint(vhits[i].ChunkIndex)] = vrows[i].Vector
		}
		inLex := make(map[string]struct{}, len(lex50))
		for _, h := range lex50 {
			inLex[h.DocumentID+"#"+fmt.Sprint(h.ChunkIndex)] = struct{}{}
		}
		for _, h := range lex50 {
			c.Lexical = append(c.Lexical, snapCandDump{Doc: anonKey(h.DocumentID), ChunkIndex: h.ChunkIndex, Score: h.Score})
		}
		for _, h := range vec50 {
			k := h.DocumentID + "#" + fmt.Sprint(h.ChunkIndex)
			c.Vector = append(c.Vector, snapCandDump{Doc: anonKey(h.DocumentID), ChunkIndex: h.ChunkIndex, Score: snapshotCosine(qv, vecRow[k])})
		}
		for _, h := range fused {
			k := h.DocumentID + "#" + fmt.Sprint(h.ChunkIndex)
			_, lx := inLex[k]
			_, vt := vecRow[k]
			matched := pkgdoc.MatchedVector
			if lx && vt {
				matched = pkgdoc.MatchedBoth
			} else if lx {
				matched = pkgdoc.MatchedLexical
			}
			c.Fused = append(c.Fused, snapFusedDump{Doc: anonKey(h.DocumentID), ChunkIndex: h.ChunkIndex, Matched: matched})
		}
		cases = append(cases, c)
	}
	hitsJSON, err := json.MarshalIndent(struct {
		EmbedModel string         `json:"embedModel"`
		Cases      []snapCaseDump `json:"cases"`
	}{"snapshot-fake-1", cases}, "", "  ")
	if err != nil {
		t.Fatalf("marshal hits: %v", err)
	}

	snapVerifyGolden(t, writeMode, dir, chunksPath, chunksJSON)
	snapVerifyGolden(t, writeMode, dir, hitsPath, hitsJSON)
}

// snapVerifyGolden 写模式下重写 golden，比对模式下逐字节校验。
func snapVerifyGolden(t *testing.T, writeMode bool, dir, path string, data []byte) {
	t.Helper()
	data = append(data, '\n')
	if writeMode {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir testdata: %v", err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatalf("write golden %s: %v", path, err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("golden 不存在（%s）: %v —— 先生成：$env:ABSORB_SNAPSHOT=\"write\"; go test ./internal/document/ -run TestSnapshotGolden -count=1", path, err)
	}
	if !bytes.Equal(bytes.TrimSpace(want), bytes.TrimSpace(data)) {
		t.Fatalf("golden 漂移（%s）：行为基线变化，先逐条归因确属预期再重生成", path)
	}
}
