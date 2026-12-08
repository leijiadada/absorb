// RRF（Reciprocal Rank Fusion）双路融合：不比较词法与向量的原始分
// （语义不可通约），只按名次计分：
//
//	score(chunk) = Σ 1/(k + rank_i)，k=60
//
// 同一块双路命中 → 分数叠加，天然奖励「词法+语义都认为相关」的片段。
package document

// RRFK 名次平滑常数（业界默认 60）：头部名次差距被压平，避免单路 top1 独裁。
const RRFK = 60

// fusedChunk 融合中间态：保留首见候选与累计 RRF 分，matched 标记命中路。
type fusedChunk struct {
	cand    Scored
	score   float64
	lexical bool
	vector  bool
}

// fuseRRF 融合两路候选（各按自身相关度降序传入），返回按 RRF 分降序的前
// limit 条。同块（Chunk.ID 定位）双路命中分数叠加，内容保留首见的一份。
// 插入排序只在严格大于时交换 → 并列分保持插入序（词法先于向量），
// 与宿主参考实现（internal/retrieval.FuseRRF）逐位一致。
func fuseRRF(lexical, vector []Scored, limit int) []fusedChunk {
	index := make(map[string]int, len(lexical)+len(vector))
	fused := make([]fusedChunk, 0, len(lexical)+len(vector))
	add := func(list []Scored, fromVector bool) {
		for rank, c := range list {
			if pos, ok := index[c.ID]; ok {
				fused[pos].score += 1.0 / float64(RRFK+rank+1)
				if fromVector {
					fused[pos].vector = true
				} else {
					fused[pos].lexical = true
				}
				continue
			}
			index[c.ID] = len(fused)
			fused = append(fused, fusedChunk{
				cand:    c,
				score:   1.0 / float64(RRFK+rank+1),
				lexical: !fromVector,
				vector:  fromVector,
			})
		}
	}
	add(lexical, false)
	add(vector, true)

	// 插入排序：候选 ≤ 2×limit 量级，无需引入 sort 依赖开销
	for i := 1; i < len(fused); i++ {
		for j := i; j > 0 && fused[j].score > fused[j-1].score; j-- {
			fused[j], fused[j-1] = fused[j-1], fused[j]
		}
	}
	if limit > 0 && len(fused) > limit {
		fused = fused[:limit]
	}
	return fused
}
