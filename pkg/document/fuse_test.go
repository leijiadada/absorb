package document

import "testing"

// mkScored 构造候选：ID 定位融合去重，Score 仅路内粗排分（融合不消费）。
func mkScored(id string) Scored {
	return Scored{Chunk: Chunk{ID: id, Text: "文本 " + id}, Score: 1}
}

// TestFuseRRFBothPaths 同块双路命中：分数叠加 + matched 双路标记。
func TestFuseRRFBothPaths(t *testing.T) {
	fused := fuseRRF([]Scored{mkScored("a")}, []Scored{mkScored("a")}, 10)
	if len(fused) != 1 {
		t.Fatalf("len = %d, want 1", len(fused))
	}
	want := 1.0/float64(RRFK+1) + 1.0/float64(RRFK+1)
	if fused[0].score != want {
		t.Fatalf("score = %v, want %v (叠加)", fused[0].score, want)
	}
	if !fused[0].lexical || !fused[0].vector {
		t.Fatalf("matched flags = lex:%v vec:%v, want both", fused[0].lexical, fused[0].vector)
	}
}

// TestFuseRRFSinglePath 单路候选：按名次 RRF 分严格递减，序保持。
func TestFuseRRFSinglePath(t *testing.T) {
	fused := fuseRRF([]Scored{mkScored("a"), mkScored("b"), mkScored("c")}, nil, 10)
	if len(fused) != 3 {
		t.Fatalf("len = %d, want 3", len(fused))
	}
	for i := 0; i < 2; i++ {
		if fused[i].score <= fused[i+1].score {
			t.Fatalf("score not decreasing at %d", i)
		}
	}
	if fused[0].cand.ID != "a" || !fused[0].lexical || fused[0].vector {
		t.Fatalf("first = %s lex:%v vec:%v", fused[0].cand.ID, fused[0].lexical, fused[0].vector)
	}
}

// TestFuseRRFInsertionOrder 并列分保持插入序：两块各单路命中同分（同名次）
// 时词法先于向量——与宿主参考实现逐位一致的基础。
func TestFuseRRFInsertionOrder(t *testing.T) {
	fused := fuseRRF([]Scored{mkScored("lex")}, []Scored{mkScored("vec")}, 10)
	if len(fused) != 2 {
		t.Fatalf("len = %d, want 2", len(fused))
	}
	// 同名次 → 同 RRF 分；插入排序只在严格大于时交换 → 词法块在前
	if fused[0].cand.ID != "lex" || fused[1].cand.ID != "vec" {
		t.Fatalf("order = [%s %s], want [lex vec]", fused[0].cand.ID, fused[1].cand.ID)
	}
	if fused[0].score != fused[1].score {
		t.Fatalf("tied ranks should tie scores: %v vs %v", fused[0].score, fused[1].score)
	}
}

// TestFuseRRFCrossRanking 双路不同块跨名次：词法 rank2 与向量 rank1 的融合分
// 比较（1/62 vs 1/61 → 向量在前）——验证跨路按名次计分不按原始分。
func TestFuseRRFCrossRanking(t *testing.T) {
	fused := fuseRRF(
		[]Scored{mkScored("pad"), mkScored("loser")}, // loser 在词法 rank2 → 1/62
		[]Scored{mkScored("winner")},                 // winner 在向量 rank1 → 1/61
		10,
	)
	// winner(1/61) > loser(1/62)：跨路名次计分正确；winner 与 pad 同分，
	// 插入序 pad 在前
	if fused[1].cand.ID != "winner" || fused[2].cand.ID != "loser" {
		t.Fatalf("order = [%s %s %s], want winner before loser (rank1 beats rank2 across paths)",
			fused[0].cand.ID, fused[1].cand.ID, fused[2].cand.ID)
	}
	if fused[1].score <= fused[2].score {
		t.Fatalf("score = %v vs %v, winner must outrank loser", fused[1].score, fused[2].score)
	}
}

// TestFuseRRFLimit limit 截断只保留融合榜头部。
func TestFuseRRFLimit(t *testing.T) {
	lex := []Scored{mkScored("a"), mkScored("b"), mkScored("c")}
	fused := fuseRRF(lex, nil, 2)
	if len(fused) != 2 || fused[0].cand.ID != "a" {
		t.Fatalf("limit cut = %+v", fused)
	}
	if full := fuseRRF(lex, nil, 0); len(full) != 3 {
		t.Fatalf("limit 0 should keep all, got %d", len(full))
	}
}

// TestFuseRRFEmpty 空输入安全。
func TestFuseRRFEmpty(t *testing.T) {
	if fused := fuseRRF(nil, nil, 10); len(fused) != 0 {
		t.Fatalf("empty = %d", len(fused))
	}
}
