// 检索编排（design §7.1）：①查询预处理 → ②查询重写（可选）→ ③查询向量化 →
// ④词法/向量双路召回 → ⑤RRF 融合 → ⑥精排池重排（可选）→ ⑦邻块补全（可选）→
// ⑧输出。M2 多样性裁剪（去重/轮转）属展示层策略，留在接入端工具层执行。
package document

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
)

// 检索默认值（design §7.2）：TopK 缺省 8，recall 缺省 max(4*TopK, 24)。
const (
	DefaultTopK        = 8
	defaultRecallFloor = 24
	maxRewriteQueries  = 8 // 改写查询集上限
)

// SearchResult 检索输出：Hits 按最终序排列，附融合前双路候选计数与精排
// 生效标记供接入端观测（span/日志）。
type SearchResult struct {
	Hits         []Hit
	LexicalCount int  // 融合前词法候选数
	VectorCount  int  // 融合前向量候选数
	Reranked     bool // 精排池是否生效（applied）；false = 未配置或降级融合序
}

// poolEntry 精排池条目：候选 + 融合分（种子未进融合榜时为路内原始分）+ 命中路。
type poolEntry struct {
	cand    Scored
	score   float64
	matched string
}

// Search 检索管线入口（稳定面③）。
// 降级矩阵：词法路错误上抛（该路必须完整可用）；语义路失败静默降级纯词法
// （warn 日志）；词法与向量源均未注入返回 ErrNoRetrievalSource；预处理后
// 无有效词项返回 ErrInvalidInput。
// 口径说明：TopK 不在库内截断输出——接入端的多样性裁剪需要完整融合榜；
// TopK 仅参与默认 recall 推导。
func (p *Pipeline) Search(ctx context.Context, q Query) ([]Hit, error) {
	res, err := p.SearchWithStats(ctx, q)
	return res.Hits, err
}

// SearchWithStats 同 Search，附双路候选计数。
func (p *Pipeline) SearchWithStats(ctx context.Context, q Query) (SearchResult, error) {
	if q.TopK <= 0 {
		q.TopK = DefaultTopK
	}
	recall := q.Recall
	if recall <= 0 {
		recall = 4 * q.TopK
		if recall < defaultRecallFloor {
			recall = defaultRecallFloor
		}
	}
	if p.lexical == nil && p.vector == nil {
		return SearchResult{}, ErrNoRetrievalSource
	}
	filter := Filter{Scope: q.Scope, DocIDs: q.DocIDs}

	// ① 查询预处理：无改写时与接入端参考实现同构——预处理后无有效词项
	// 即无效查询，短路返回
	if p.rewriter == nil && prepQuery(q.Text) == "" {
		return SearchResult{}, fmt.Errorf("%w: 查询无有效词项", ErrInvalidInput)
	}
	// ② 查询重写（多查询扩展；未注入=原查询直查）。draft 语义：改写查询集
	// 逐条跑双路、按路拼接候选后统一融合；重写失败降级原查询。
	queries := []string{q.Text}
	if p.rewriter != nil {
		rewritten, err := p.rewriter.Rewrite(ctx, q.Text)
		if err != nil {
			slog.Warn("[Absorb] query rewrite failed, fallback to original query", "err", err)
		} else if len(rewritten) > 0 {
			// 改写集上限：词法调用数与融合候选量随改写条数线性放大，防御
			// 劣质改写器（超限截断，保序取前 N）
			if len(rewritten) > maxRewriteQueries {
				rewritten = rewritten[:maxRewriteQueries]
			}
			queries = rewritten
		}
	}

	// ④ 双路召回：逐查询预处理后取词法候选（错误上抛）
	var lexAll []Scored
	for _, tq := range queries {
		m := prepQuery(tq)
		if m == "" {
			continue
		}
		if p.lexical != nil {
			lex, err := p.lexical.Search(ctx, m, filter, recall)
			if err != nil {
				return SearchResult{}, fmt.Errorf("lexical source: %w", err)
			}
			lexAll = append(lexAll, lex...)
		}
	}
	// ③ 向量化 + ④ 语义召回：批量一次向量化全部查询；任一路失败整条语义路
	// 静默跳过——词法路永远完整可用
	var vecAll []Scored
	if p.embedder != nil && p.vector != nil {
		vecs, err := p.embedder.Embed(ctx, queries)
		if err != nil {
			slog.Warn("[Absorb] query embedding failed, lexical-only", "err", err)
		} else {
			for _, vec := range vecs {
				hits, err := p.vector.Search(ctx, vec, filter, recall)
				if err != nil {
					slog.Warn("[Absorb] vector load failed, lexical-only", "err", err)
					vecAll = nil
					break
				}
				vecAll = append(vecAll, hits...)
			}
		}
	}

	// ⑤ RRF 融合
	fused := fuseRRF(lexAll, vecAll, recall)
	// ⑥ 精排池重排（未配置精排 = 融合序直出）
	hits, applied := p.rerankPool(ctx, q.Text, fused, lexAll, vecAll)
	// ⑦ 邻块补全（未注入 ChunkStore = 跳过）
	hits = p.expandNeighbors(ctx, hits)
	return SearchResult{Hits: hits, LexicalCount: len(lexAll), VectorCount: len(vecAll), Reranked: applied}, nil
}

// rerankPool 精排池重排（F4b 三路种子 + F11 词法种子）：池 = 融合榜 topN ∪
// 向量种子 ∪ 词法种子，按块去重（融合序→向量序→词法序），整池重排；池外
// 融合尾保持原融合序缀后，融合榜本身不触碰。精排失败/未配置降级原融合榜，
// 返回 applied=false 供接入端观测（off=未配置 / applied / fallback）。
func (p *Pipeline) rerankPool(ctx context.Context, query string, fused []fusedChunk, lexSeeds, vecSeeds []Scored) ([]Hit, bool) {
	if p.reranker == nil || len(fused) == 0 {
		return hitsFromFused(fused, false), false
	}
	topN := p.pool.poolTopN()
	if topN > len(fused) {
		topN = len(fused)
	}
	scoreOf := make(map[string]float64, len(fused))
	matchedOf := make(map[string]string, len(fused))
	for i := range fused {
		e := fused[i]
		scoreOf[e.cand.ID] = e.score
		switch {
		case e.lexical && e.vector:
			matchedOf[e.cand.ID] = MatchedBoth
		case e.lexical:
			matchedOf[e.cand.ID] = MatchedLexical
		default:
			matchedOf[e.cand.ID] = MatchedVector
		}
	}
	pool := make([]poolEntry, 0, topN+p.pool.poolVecSeed()+p.pool.poolLexSeed())
	keys := make(map[string]struct{}, cap(pool))
	add := func(c Scored, pathMatched string) {
		if _, ok := keys[c.ID]; ok {
			return
		}
		keys[c.ID] = struct{}{}
		m, ok := matchedOf[c.ID]
		if !ok {
			m = pathMatched
		}
		pool = append(pool, poolEntry{cand: c, score: scoreOf[c.ID], matched: m})
	}
	for i := 0; i < topN; i++ {
		add(fused[i].cand, "")
	}
	if vs := p.pool.poolVecSeed(); vs > 0 {
		if vs > len(vecSeeds) {
			vs = len(vecSeeds)
		}
		for _, c := range vecSeeds[:vs] {
			add(c, MatchedVector)
		}
	}
	if ls := p.pool.poolLexSeed(); ls > 0 {
		if ls > len(lexSeeds) {
			ls = len(lexSeeds)
		}
		for _, c := range lexSeeds[:ls] {
			add(c, MatchedLexical)
		}
	}

	poolHits, applied := p.rerankList(ctx, query, pool)
	if !applied {
		return hitsFromFused(fused, false), false
	}
	for i := topN; i < len(fused); i++ {
		if _, ok := keys[fused[i].cand.ID]; !ok {
			poolHits = append(poolHits, hitFromPool(poolEntry{
				cand:    fused[i].cand,
				score:   fused[i].score,
				matched: matchedOf[fused[i].cand.ID],
			}, true))
		}
	}
	return poolHits, true
}

// rerankList 池内整排：按精排分降序稳定重排（并列保持池内序）。长度不匹配 /
// 全哨兵 / 调用失败均降级原池序（applied=false），语义与宿主参考实现一致。
func (p *Pipeline) rerankList(ctx context.Context, query string, pool []poolEntry) ([]Hit, bool) {
	docs := make([]string, len(pool))
	for i := range pool {
		docs[i] = pool[i].cand.Text
	}
	scores, err := p.reranker.Rerank(ctx, query, docs)
	if err != nil {
		slog.Warn("[Absorb] rerank failed, fallback to fusion order", "query", query, "err", err)
		return nil, false
	}
	if len(scores) != len(pool) {
		slog.Warn("[Absorb] rerank score count mismatch, fallback to fusion order",
			"got", len(scores), "want", len(pool), "query", query)
		return nil, false
	}
	// 全哨兵 = 没有任何文档拿到有效分：稳定排序会保持原序却标记 applied，
	// 污染观测与评测口径，按失败降级
	allMissing := true
	for _, s := range scores {
		if s != RerankMissingScore {
			allMissing = false
			break
		}
	}
	if allMissing {
		slog.Warn("[Absorb] rerank returned all-missing scores, fallback to fusion order", "query", query)
		return nil, false
	}
	ord := make([]int, len(pool))
	for i := range ord {
		ord[i] = i
	}
	sort.SliceStable(ord, func(a, b int) bool { return scores[ord[a]] > scores[ord[b]] })
	out := make([]Hit, 0, len(pool))
	for _, id := range ord {
		out = append(out, hitFromPool(pool[id], true))
	}
	return out, true
}

// expandNeighbors 邻块补全（draft 语义，待邻块评测定稿；生产未注入 ChunkStore
// 时为直通）：对每个命中取下一相邻块，正文范围与命中不重叠时作为扩展命中
// 紧随其后（Expanded 标记），不挤占主命中名额。
func (p *Pipeline) expandNeighbors(ctx context.Context, hits []Hit) []Hit {
	if p.chunkStore == nil || len(hits) == 0 {
		return hits
	}
	out := make([]Hit, 0, len(hits)*2)
	for _, h := range hits {
		out = append(out, h)
		neighbors, err := p.chunkStore.Neighbors(ctx, h.DocID, h.ChunkIndex, 1)
		if err != nil || len(neighbors) == 0 {
			continue
		}
		n := neighbors[0]
		if n.CharFrom < h.CharTo && n.CharTo > h.CharFrom {
			continue // 范围重叠视为同段，不重复展开
		}
		eh := hitFromPool(poolEntry{cand: Scored{Chunk: n}}, false)
		eh.Expanded = true
		out = append(out, eh)
	}
	return out
}

func hitFromPool(e poolEntry, reranked bool) Hit {
	c := e.cand
	return Hit{
		DocID:       c.DocID,
		ChunkID:     c.ID,
		ChunkIndex:  c.Index,
		Text:        c.Text,
		SectionPath: c.SectionPath,
		Page:        c.Page,
		Title:       c.Title,
		Score:       e.score,
		Matched:     e.matched,
		Reranked:    reranked,
		CharFrom:    c.CharFrom,
		CharTo:      c.CharTo,
	}
}

func hitsFromFused(fused []fusedChunk, reranked bool) []Hit {
	out := make([]Hit, 0, len(fused))
	for i := range fused {
		e := fused[i]
		matched := MatchedVector
		switch {
		case e.lexical && e.vector:
			matched = MatchedBoth
		case e.lexical:
			matched = MatchedLexical
		}
		out = append(out, hitFromPool(poolEntry{cand: e.cand, score: e.score, matched: matched}, reranked))
	}
	return out
}
