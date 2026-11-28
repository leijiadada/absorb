// Package document 提供文档抓取、加工与检索的编排库。
// 依赖方向：接入端 → 本包（单向）；本包只声明端口，不持有存储。核心编排
// （切块/融合/精排/降级）运行时零网络调用——抓取与提取分别由 Fetcher 端口
// 与 extract 子包承担。
//
// 依赖面事实：根包类型（Bundle.Marks 等）直接引用 extract.HeadingMark，
// extract 是硬依赖而非可选子包——import 本包即传递引入 extract（含 docling
// 及其依赖树）。fetchhttp/storelite/inferhttp 才是可选子包（不 import 即
// 不参与构建）：fetchhttp 为 Fetcher 端口的默认实现，可整体替换。
//
// 三条管线的现状（design/document-lib-design.md §11 迁移阶段）：
//
//	摄入  Pipeline.Process / ProcessStream（ingest.go）：提取（融合模式
//	      Extractor 端口 / 代抓模式 Fetcher+库内提取）→ 结构 marks →
//	      切块（AssignSectionPaths 中点赋值）→ embed → Bundle/Sink。
//	      落库与状态标记归接入端；提取实现（PDF/本地文件）在 extract 子包。
//	检索  Pipeline.Search / SearchWithStats（search.go）：查询预处理 →
//	      词法/向量双路召回 → RRF 融合 → 精排池重排（可选）→ 邻块补全
//	      （可选）。候选经 LexicalSource/VectorSource 端口由接入端供给，
//	      库不持有存储；降级矩阵见 search.go 注释。
//	抓取  Pipeline.Fetch（pipeline.go）：Fetcher 端口调度，未注入返回
//	      ErrNoFetcher。默认 SSRF 策略与传输实现在 fetchhttp 子包，冻结点
//	      仅在 FetchPolicy 注入，内部可整体重构。
//
// 稳定面索引（冻结承诺：只加字段不改签名；新字段零值安全，nil/0 不改变
// 旧行为；新能力走新增 Option 或新方法）：
//
//	types.go   稳定面①②③数据契约：Input/Sink（输入输出）、
//	           Bundle/DocMeta/Section/Chunk（持久化输出）、Query/Hit/
//	           Filter/Scored（检索）、FetchRequest/FetchResult（抓取）
//	ports.go   稳定面④端口：Fetcher/FetchPolicy/Embedder/LexicalSource/
//	           VectorSource/Reranker/ChunkStore/Rewriter
//	options.go 全部 With* Option（只增不改）
//	errors.go  哨兵错误 ErrNoFetcher/ErrNoRetrievalSource/ErrInvalidInput
//	           （errors.Is 判定；端口实现错误以 %w 包装并附来源标签）
//	search.go  检索编排入口与降级矩阵
//	ingest.go  摄入编排入口（Process/ProcessStream）
//
// 模块形态（Phase 3 拆库）：本包为嵌套 module（go.mod 模块名与 import 路径
// 一致），宿主经根 go.mod 的本地 replace 引用；单独构建/测试用
// go -C pkg/document test ./...，可运行示例见 examples/basic。
//
// 并发承诺：Pipeline 无会话态，可变配置只在 New 注入，可多 goroutine 同时
// Process/Search/Fetch；各端口实现的并发安全与限流由实现方负责并在注释
// 声明。
package document
