// Package document 提供文档抓取、摄入与检索的编排库。
// 本包只声明端口、不持有存储，核心编排（切块/融合/精排/降级）运行时零网络调用。
// extract 为根包硬依赖（Bundle.Marks 引用 extract.HeadingMark）；
// fetchhttp、storelite、inferhttp 为可选子包。
//
// 三条管线：
//   - 摄入：Pipeline.Process / ProcessStream（extract → marks → chunk → embed → Bundle/Sink）
//   - 检索：Pipeline.Search / SearchWithStats（查询预处理 → 词法/向量召回 → RRF 融合 → 精排 → 邻块补全）
//   - 抓取：Pipeline.Fetch（委派 Fetcher 端口，未注入返回 ErrNoFetcher）
//
// 并发安全：Pipeline 无会话态，可变配置仅在 New 时注入，可并发调用；
// 各端口实现的并发安全与限流由实现方负责。
package document
