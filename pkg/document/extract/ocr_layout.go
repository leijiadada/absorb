// ocr_layout.go 基于 GapTree（间隙树，参考 hiroi-sora/GapTree_Sort_Algorithm 与 Umi-OCR tbpu）
// 实现通用 OCR 版面阅读顺序恢复与段落重组：
//  1. 递归切分（GapTree）：优先检测零跨线的垂直主空白带（自然处理双栏、三栏、不对称侧边栏、
//     图文并排与双页摊开扫描，同时排除目录页码列等纯数字窄列），再检测水平主空白带
//     （自然剥离页眉/页脚、通栏标题与跨栏小节）；
//  2. 轻微跨线锚点回退：处理扫描微倾或个别跨栏元素，按锚点上下分段后递归；
//  3. 叶区块段落解析：严格按 cy 聚行、行内按 x 排序、水平大间距防粘连，并结合行距与
//     首行缩进还原自然段落；单栏正文内温和过滤版心外孤立 1-4 位原书页码边注。
package extract

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// OCRBlock RapidOCR 单条识别结果。
type OCRBlock struct {
	Box   [][2]float64 `json:"box"`
	Text  string       `json:"text"`
	Score float64      `json:"score"`
}

// OCRLayoutResult 单页 OCR 几何后处理产物。
type OCRLayoutResult struct {
	Text         string
	LayoutMode   string // single / multi_column / left_sidebar / right_sidebar
	KeptBlocks   int
	DroppedNoise int
	AvgScore     float64
}

type ocrBox struct {
	x1, y1, x2, y2 float64
	cx, cy, w, h   float64
	text           string
	score          float64
}

const gapTreeMaxDepth = 12

type gapTreeCtx struct {
	medH          float64
	pageW         float64
	hadVCut       bool
	detectedMode  string
	droppedMargin int
}

// AssembleOCRLayout 将单页 OCR 文本框通过 GapTree 整理为阅读顺序文本。
func AssembleOCRLayout(blocks []OCRBlock) OCRLayoutResult {
	var items []ocrBox
	var dropped int
	var scoreSum float64
	for _, b := range blocks {
		txt := strings.TrimSpace(b.Text)
		if txt == "" {
			dropped++
			continue
		}
		if b.Score < 0.5 && len([]rune(txt)) <= 1 {
			dropped++
			continue
		}
		x1, y1, x2, y2 := ocrBoundingRect(b.Box)
		if x2 <= x1 || y2 <= y1 {
			dropped++
			continue
		}
		items = append(items, ocrBox{
			x1: x1, y1: y1, x2: x2, y2: y2,
			cx: (x1 + x2) / 2, cy: (y1 + y2) / 2,
			w: x2 - x1, h: y2 - y1,
			text: txt, score: b.Score,
		})
		scoreSum += b.Score
	}
	if len(items) == 0 {
		return OCRLayoutResult{LayoutMode: "single", DroppedNoise: dropped}
	}

	minX, maxX := ocrExtentX(items)
	gctx := &gapTreeCtx{
		medH:         ocrMedianHeight(items),
		pageW:        maxX - minX,
		detectedMode: "single",
	}
	avgScore := scoreSum / float64(len(items))

	// 先做一次整页单栏版心外孤立页码边注过滤（仅对符合严格单栏宽正文条件的页面生效；
	// 多栏/目录/侧栏页不满足宽正文条件会自动跳过，避免误伤）。
	cleaned, marginDropped := ocrStripMarginNumbers(items, gctx.medH)
	gctx.droppedMargin = marginDropped

	sections := gctx.partition(cleaned, 0)
	text := strings.TrimSpace(strings.Join(sections, "\n\n"))

	return OCRLayoutResult{
		Text:         text,
		LayoutMode:   gctx.detectedMode,
		KeptBlocks:   len(cleaned),
		DroppedNoise: dropped + gctx.droppedMargin,
		AvgScore:     avgScore,
	}
}

// partition GapTree 递归分区：
//  1. 优先尝试零跨线垂直切分（保证多栏/侧边栏不被栏内偶然对齐的段落空行横向截断）；
//  2. 其次尝试零跨线水平切分（剥离顶/底页眉、通栏标题、中部跨栏小节，使子区露出干净垂直间隙）；
//  3. 若无零跨线切分，尝试极少跨线锚点垂直切分（按跨线锚点上下切段后递归）；
//  4. 无法继续切分时作为叶区块做单栏行聚类与自然段合并。
func (g *gapTreeCtx) partition(items []ocrBox, depth int) []string {
	if len(items) == 0 {
		return nil
	}
	if len(items) == 1 || depth >= gapTreeMaxDepth {
		if s := ocrLayoutLeaf(items, g.medH); s != "" {
			return []string{s}
		}
		return nil
	}

	// 1. 尝试零跨线垂直切分（双栏/三栏/左右不对称侧栏/图文并排）
	if cut, ok := g.findCleanVerticalCut(items); ok {
		g.recordColumnMode(cut.left, cut.right)
		// 窄左侧边栏（注释/图题）+ 宽右侧主正文：主正文优先，侧栏整块附后以保持跨页正文连贯
		if g.isNarrowLeftSidebar(cut.left, cut.right) {
			var out []string
			out = append(out, g.partition(cut.right, depth+1)...)
			out = append(out, g.partition(cut.left, depth+1)...)
			return out
		}
		var out []string
		out = append(out, g.partition(cut.left, depth+1)...)
		out = append(out, g.partition(cut.right, depth+1)...)
		return out
	}

	// 2. 尝试零跨线水平切分（页眉/通栏标题/上下独立版区）
	if bands := g.findCleanHorizontalBands(items); len(bands) >= 2 {
		// 只有当至少一个子带能进一步垂直切栏，或各带垂直间距明显大于正常行距时才拆分；
		// 普通单栏连续正文行（每行之间都有微小水平间隙）应直接进叶节点保留自然段合并。
		if g.shouldSplitHorizontalBands(bands) {
			var out []string
			for _, band := range bands {
				out = append(out, g.partition(band, depth+1)...)
			}
			return out
		}
	}

	// 3. 回退：存在明显垂直分栏但被少量跨栏锚点（<=12%）阻断时，按锚点纵向切段再递归
	if cut, ok := g.findAnchoredVerticalCut(items); ok {
		g.recordColumnMode(cut.left, cut.right)
		return g.partitionAroundAnchors(cut.left, cut.right, cut.anchors, depth+1)
	}

	// 4. 叶节点：单栏行聚类 + 自然段合并
	if s := ocrLayoutLeaf(items, g.medH); s != "" {
		return []string{s}
	}
	return nil
}

type vCutResult struct {
	left    []ocrBox
	right   []ocrBox
	anchors []ocrBox
	gap     float64
	splitX  float64
}

// findCleanVerticalCut 在当前区域寻找最佳的零跨线垂直空白带。
// 使用投影区间合并（O(n log n)），精确枚举所有真实垂直空隙，不依赖固定百分比采样。
func (g *gapTreeCtx) findCleanVerticalCut(items []ocrBox) (vCutResult, bool) {
	if len(items) < 4 {
		return vCutResult{}, false
	}
	minX, maxX := ocrExtentX(items)
	regW := maxX - minX
	if regW <= 150 {
		return vCutResult{}, false
	}
	// 将每个框的 [x1, x2] 投影合并成不重叠占用区间，相邻占用区间之间即为精确的零跨线垂直空隙
	type span struct{ l, r float64 }
	spans := make([]span, len(items))
	for i, it := range items {
		spans[i] = span{it.x1, it.x2}
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].l != spans[j].l {
			return spans[i].l < spans[j].l
		}
		return spans[i].r < spans[j].r
	})
	merged := []span{spans[0]}
	for _, sp := range spans[1:] {
		last := &merged[len(merged)-1]
		if sp.l <= last.r {
			if sp.r > last.r {
				last.r = sp.r
			}
		} else {
			merged = append(merged, sp)
		}
	}
	if len(merged) < 2 {
		return vCutResult{}, false
	}

	minGap := math.Max(g.medH*0.75, regW*0.015)
	var best vCutResult
	found := false

	for i := 0; i+1 < len(merged); i++ {
		gap := merged[i+1].l - merged[i].r
		if gap < minGap {
			continue
		}
		sx := (merged[i].r + merged[i+1].l) / 2
		var left, right []ocrBox
		for _, it := range items {
			if it.x2 <= sx {
				left = append(left, it)
			} else {
				right = append(right, it)
			}
		}
		if !g.validColumnSplit(left, right, regW) {
			continue
		}
		if !found || gap > best.gap {
			best = vCutResult{left: left, right: right, gap: gap, splitX: sx}
			found = true
		}
	}
	return best, found
}

// findAnchoredVerticalCut 当存在少量跨栏锚点（如通栏页眉/中部跨栏标题）阻断零跨线垂直切分时，
// 从边界候选点中寻找跨线占比 < 15% 的稳定主垂直切分。
func (g *gapTreeCtx) findAnchoredVerticalCut(items []ocrBox) (vCutResult, bool) {
	if len(items) < 10 {
		return vCutResult{}, false
	}
	minX, maxX := ocrExtentX(items)
	regW := maxX - minX
	if regW <= 200 {
		return vCutResult{}, false
	}
	minGap := math.Max(g.medH*0.75, regW*0.015)

	var best vCutResult
	found := false
	for pct := 0.16; pct <= 0.84; pct += 0.02 {
		sx := minX + regW*pct
		var left, right, cross []ocrBox
		leftMaxX, rightMinX := minX, maxX
		for _, it := range items {
			switch {
			case it.x2 <= sx:
				left = append(left, it)
				if it.x2 > leftMaxX {
					leftMaxX = it.x2
				}
			case it.x1 >= sx:
				right = append(right, it)
				if it.x1 < rightMinX {
					rightMinX = it.x1
				}
			default:
				cross = append(cross, it)
			}
		}
		if len(cross) == 0 || float64(len(cross))/float64(len(items)) >= 0.15 {
			continue
		}
		gap := rightMinX - leftMaxX
		if gap < minGap {
			continue
		}
		if !g.validColumnSplit(left, right, regW) {
			continue
		}
		if !found || len(cross) < len(best.anchors) || (len(cross) == len(best.anchors) && gap > best.gap) {
			best = vCutResult{left: left, right: right, anchors: cross, gap: gap, splitX: (leftMaxX + rightMinX) / 2}
			found = true
		}
	}
	return best, found
}

// validColumnSplit 判断左右两侧是否构成真正的并列栏（而非目录页码列、表格单行碎片或上下错开的段落）：
//  1. 两侧至少有足够实质内容（防止单行 2 词被错拆成两栏）；
//  2. 任一侧不能是纯页码/短编号列（保护目录页与右对齐公式号）；
//  3. 两侧必须有垂直重叠（或各自为多行区块），防止上下段落因缩进错位被误判为左右栏。
func (g *gapTreeCtx) validColumnSplit(left, right []ocrBox, regW float64) bool {
	if len(left) < 2 || len(right) < 2 {
		return false
	}
	// 排除目录页码列/公式编号列（任意一侧主要是纯数字短块即拒绝垂直切分）
	if ocrIsPureNumericColumn(left) || ocrIsPureNumericColumn(right) {
		return false
	}
	// 防止仅由单行同行词组成的碎片被垂直切开：至少一侧必须有多行（垂直高度 > 2.2*medH）
	ly1, ly2 := ocrExtentY(left)
	ry1, ry2 := ocrExtentY(right)
	lLines := ocrDistinctLineCount(left, g.medH)
	rLines := ocrDistinctLineCount(right, g.medH)
	if lLines < 2 || rLines < 2 {
		return false
	}
	// 两侧垂直范围必须有明显重叠（真并列栏）
	overlap := math.Min(ly2, ry2) - math.Max(ly1, ry1)
	minSpan := math.Min(ly2-ly1, ry2-ry1)
	if minSpan <= 0 || overlap < minSpan*0.20 {
		return false
	}
	// 两侧都需包含实质文本（至少 10 个非空白字符）
	if ocrRuneCount(left) < 10 || ocrRuneCount(right) < 10 {
		return false
	}
	// 至少一侧具备实质栏宽（排除纯架构图内部两堆微小节点被强行当作两栏正文）
	lx1, lx2 := ocrExtentX(left)
	rx1, rx2 := ocrExtentX(right)
	if (lx2-lx1) < regW*0.12 || (rx2-rx1) < regW*0.12 {
		return false
	}
	return true
}

func (g *gapTreeCtx) isNarrowLeftSidebar(left, right []ocrBox) bool {
	lx1, lx2 := ocrExtentX(left)
	rx1, rx2 := ocrExtentX(right)
	totalW := rx2 - lx1
	if totalW <= 0 {
		return false
	}
	leftW := lx2 - lx1
	rightW := rx2 - rx1
	return leftW < totalW*0.32 && rightW >= totalW*0.48 && ocrRuneCount(right) > ocrRuneCount(left)*2
}

func (g *gapTreeCtx) recordColumnMode(left, right []ocrBox) {
	if g.hadVCut {
		return
	}
	g.hadVCut = true
	if g.isNarrowLeftSidebar(left, right) {
		g.detectedMode = "left_sidebar"
		return
	}
	lx1, lx2 := ocrExtentX(left)
	rx1, rx2 := ocrExtentX(right)
	totalW := rx2 - lx1
	if totalW > 0 && (rx2-rx1) < totalW*0.32 && (lx2-lx1) >= totalW*0.48 && ocrRuneCount(left) > ocrRuneCount(right)*2 {
		g.detectedMode = "right_sidebar"
		return
	}
	g.detectedMode = "multi_column"
}

// findCleanHorizontalBands 通过 Y 投影合并寻找零跨线的区块级水平大空白带（> 1.05*medH），
// 保持同一段落/并列栏的多行不被普通行距拆散，同时干净剥离页眉、通栏标题与上下独立版区。
func (g *gapTreeCtx) findCleanHorizontalBands(items []ocrBox) [][]ocrBox {
	if len(items) < 2 {
		return [][]ocrBox{items}
	}
	byY1 := append([]ocrBox(nil), items...)
	sort.Slice(byY1, func(i, j int) bool {
		if byY1[i].y1 != byY1[j].y1 {
			return byY1[i].y1 < byY1[j].y1
		}
		return byY1[i].x1 < byY1[j].x1
	})

	minBandGap := g.medH * 1.05
	var bands [][]ocrBox
	cur := []ocrBox{byY1[0]}
	curMaxY := byY1[0].y2
	for _, it := range byY1[1:] {
		if it.y1 > curMaxY+minBandGap {
			bands = append(bands, cur)
			cur = []ocrBox{it}
			curMaxY = it.y2
		} else {
			cur = append(cur, it)
			if it.y2 > curMaxY {
				curMaxY = it.y2
			}
		}
	}
	bands = append(bands, cur)
	return bands
}

// shouldSplitHorizontalBands 仅在水平分带能暴露子带内的垂直分栏（如剥离页眉/跨栏标题后露出双栏/侧栏），
// 或存在显著区块级纵向大留白（> 1.4*medH）时才拆分；普通单栏正文行保持整体进入叶节点以保留自然段缩进分析。
func (g *gapTreeCtx) shouldSplitHorizontalBands(bands [][]ocrBox) bool {
	if len(bands) < 2 {
		return false
	}
	// 检查任一子带内部是否存在干净垂直切分（例如剥离顶页眉后露出左右栏）
	for _, b := range bands {
		if _, ok := g.findCleanVerticalCut(b); ok {
			return true
		}
		if _, ok := g.findAnchoredVerticalCut(b); ok {
			return true
		}
	}
	// 若连续子带合并后能露出干净垂直切分（例如页眉独占 bands[0]，bands[1..] 合并后是完整双栏/侧栏）
	if len(bands) >= 3 {
		rest := flattenBands(bands[1:])
		if _, ok := g.findCleanVerticalCut(rest); ok {
			return true
		}
		init := flattenBands(bands[:len(bands)-1])
		if _, ok := g.findCleanVerticalCut(init); ok {
			return true
		}
	}
	return false
}

func flattenBands(bands [][]ocrBox) []ocrBox {
	n := 0
	for _, b := range bands {
		n += len(b)
	}
	out := make([]ocrBox, 0, n)
	for _, b := range bands {
		out = append(out, b...)
	}
	return out
}

// partitionAroundAnchors 按跨栏锚点（从上到下）将左右栏切分为纵向区段并递归排阅读序。
func (g *gapTreeCtx) partitionAroundAnchors(left, right, anchors []ocrBox, depth int) []string {
	sortedAnchors := ocrSortByCY(anchors)
	remLeft := ocrSortByCY(left)
	remRight := ocrSortByCY(right)

	var out []string
	emitPair := func(l, r []ocrBox) {
		if len(l) == 0 && len(r) == 0 {
			return
		}
		if len(l) > 0 && len(r) > 0 && g.isNarrowLeftSidebar(l, r) {
			out = append(out, g.partition(r, depth)...)
			out = append(out, g.partition(l, depth)...)
			return
		}
		out = append(out, g.partition(l, depth)...)
		out = append(out, g.partition(r, depth)...)
	}

	for _, anchor := range sortedAnchors {
		lAbove, lBelow := splitBoxesByY(remLeft, anchor.cy)
		rAbove, rBelow := splitBoxesByY(remRight, anchor.cy)
		emitPair(lAbove, rAbove)
		if s := ocrLayoutLeaf([]ocrBox{anchor}, g.medH); s != "" {
			out = append(out, s)
		}
		remLeft, remRight = lBelow, rBelow
	}
	emitPair(remLeft, remRight)
	return out
}

func splitBoxesByY(items []ocrBox, splitY float64) (above, below []ocrBox) {
	for _, it := range items {
		if it.cy < splitY {
			above = append(above, it)
		} else {
			below = append(below, it)
		}
	}
	return above, below
}

type ocrTextLine struct {
	x1, x2        float64
	y1, y2, cySum float64
	items         []ocrBox
}

func (l *ocrTextLine) cy() float64 { return l.cySum / float64(len(l.items)) }

// ocrLayoutLeaf 叶区块单栏排版：按 cy 聚行 → 行内按 x1 排 → 结合垂直间距与首行缩进还原自然段。
func ocrLayoutLeaf(items []ocrBox, medH float64) string {
	if len(items) == 0 {
		return ""
	}
	sorted := ocrSortByCY(items)
	var lines []ocrTextLine
	for _, it := range sorted {
		if len(lines) > 0 && math.Abs(it.cy-lines[len(lines)-1].cy()) <= medH*0.5 {
			ln := &lines[len(lines)-1]
			ln.items = append(ln.items, it)
			ln.cySum += it.cy
			if it.x1 < ln.x1 {
				ln.x1 = it.x1
			}
			if it.x2 > ln.x2 {
				ln.x2 = it.x2
			}
			if it.y1 < ln.y1 {
				ln.y1 = it.y1
			}
			if it.y2 > ln.y2 {
				ln.y2 = it.y2
			}
		} else {
			lines = append(lines, ocrTextLine{
				x1: it.x1, x2: it.x2, y1: it.y1, y2: it.y2, cySum: it.cy,
				items: []ocrBox{it},
			})
		}
	}

	// 计算叶区块主体左边界（取宽行的最小/25分位 x1），用于识别中文首行缩进分段
	blockLeftX := leafBodyLeftX(lines)

	var b strings.Builder
	for i, ln := range lines {
		sort.Slice(ln.items, func(a, c int) bool { return ln.items[a].x1 < ln.items[c].x1 })
		lineText := ocrJoinLine(ln.items, medH)
		if lineText == "" {
			continue
		}
		if i > 0 {
			prev := lines[i-1]
			vGap := ln.y1 - prev.y2
			isIndentedPara := blockLeftX >= 0 &&
				(ln.x1-blockLeftX) >= medH*1.3 &&
				(ln.x1-prev.x1) >= medH*0.9 &&
				(prev.x2-prev.x1) >= medH*8
			if vGap > medH*0.95 || isIndentedPara {
				b.WriteString("\n\n")
			} else {
				b.WriteByte('\n')
			}
		}
		b.WriteString(lineText)
	}
	return strings.TrimSpace(b.String())
}

func leafBodyLeftX(lines []ocrTextLine) float64 {
	if len(lines) < 4 {
		return -1
	}
	xs := make([]float64, len(lines))
	for i, ln := range lines {
		xs[i] = ln.x1
	}
	sort.Float64s(xs)
	return xs[len(xs)/4]
}

func ocrStripMarginNumbers(items []ocrBox, medH float64) ([]ocrBox, int) {
	minX, maxX := ocrExtentX(items)
	pageW := maxX - minX
	if pageW <= 200 {
		return items, 0
	}
	var wide []ocrBox
	for _, it := range items {
		if it.w >= pageW*0.45 {
			wide = append(wide, it)
		}
	}
	if len(wide) < 6 {
		return items, 0
	}
	xs1 := make([]float64, len(wide))
	xs2 := make([]float64, len(wide))
	for i, it := range wide {
		xs1[i], xs2[i] = it.x1, it.x2
	}
	sort.Float64s(xs1)
	sort.Float64s(xs2)
	bodyMinX := xs1[len(xs1)/4]
	bodyMaxX := xs2[(len(xs2)*3)/4]
	if bodyMaxX-bodyMinX < pageW*0.45 {
		return items, 0
	}

	out := make([]ocrBox, 0, len(items))
	dropped := 0
	for _, it := range items {
		outside := it.x2 < bodyMinX-medH*0.3 || it.x1 > bodyMaxX+medH*0.3
		if outside && ocrIsMarginNum(it.text) {
			shares := false
			for _, w := range wide {
				if math.Abs(it.cy-w.cy) <= medH*0.8 {
					shares = true
					break
				}
			}
			if shares {
				dropped++
				continue
			}
		}
		out = append(out, it)
	}
	return out, dropped
}

func ocrIsPureNumericColumn(col []ocrBox) bool {
	if len(col) == 0 {
		return true
	}
	numCount := 0
	for _, it := range col {
		if ocrIsShortNumeric(it.text) {
			numCount++
		}
	}
	return float64(numCount)/float64(len(col)) >= 0.50
}

func ocrDistinctLineCount(items []ocrBox, medH float64) int {
	if len(items) == 0 {
		return 0
	}
	sorted := ocrSortByCY(items)
	lines := 1
	lastCY := sorted[0].cy
	for _, it := range sorted[1:] {
		if math.Abs(it.cy-lastCY) > medH*0.5 {
			lines++
			lastCY = it.cy
		}
	}
	return lines
}

func ocrJoinLine(items []ocrBox, medH float64) string {
	var b strings.Builder
	for i, it := range items {
		if i > 0 {
			if (it.x1-items[i-1].x2) > medH*2.2 || ocrNeedsSpace(items[i-1].text, it.text) {
				b.WriteByte(' ')
			}
		}
		b.WriteString(it.text)
	}
	return strings.TrimSpace(b.String())
}

func ocrNeedsSpace(prev, next string) bool {
	pr, nr := []rune(prev), []rune(next)
	if len(pr) == 0 || len(nr) == 0 {
		return false
	}
	if unicode.Is(unicode.Han, pr[len(pr)-1]) && unicode.Is(unicode.Han, nr[0]) {
		return false
	}
	return true
}

func ocrBoundingRect(pts [][2]float64) (x1, y1, x2, y2 float64) {
	if len(pts) == 0 {
		return 0, 0, 0, 0
	}
	x1, y1, x2, y2 = pts[0][0], pts[0][1], pts[0][0], pts[0][1]
	for _, p := range pts[1:] {
		if p[0] < x1 {
			x1 = p[0]
		}
		if p[0] > x2 {
			x2 = p[0]
		}
		if p[1] < y1 {
			y1 = p[1]
		}
		if p[1] > y2 {
			y2 = p[1]
		}
	}
	return x1, y1, x2, y2
}

func ocrExtentX(items []ocrBox) (float64, float64) {
	minX, maxX := items[0].x1, items[0].x2
	for _, it := range items[1:] {
		if it.x1 < minX {
			minX = it.x1
		}
		if it.x2 > maxX {
			maxX = it.x2
		}
	}
	return minX, maxX
}

func ocrExtentY(items []ocrBox) (float64, float64) {
	minY, maxY := items[0].y1, items[0].y2
	for _, it := range items[1:] {
		if it.y1 < minY {
			minY = it.y1
		}
		if it.y2 > maxY {
			maxY = it.y2
		}
	}
	return minY, maxY
}

func ocrMedianHeight(items []ocrBox) float64 {
	hs := make([]float64, len(items))
	for i, it := range items {
		hs[i] = it.h
	}
	sort.Float64s(hs)
	if h := hs[len(hs)/2]; h >= 8 {
		return h
	}
	return 8
}

func ocrSortByCY(items []ocrBox) []ocrBox {
	cp := append([]ocrBox(nil), items...)
	sort.Slice(cp, func(i, j int) bool {
		if cp[i].cy != cp[j].cy {
			return cp[i].cy < cp[j].cy
		}
		return cp[i].x1 < cp[j].x1
	})
	return cp
}

func ocrRuneCount(col []ocrBox) int {
	n := 0
	for _, it := range col {
		for _, r := range it.text {
			if !unicode.IsSpace(r) {
				n++
			}
		}
	}
	return n
}

func ocrIsShortNumeric(s string) bool {
	rs := []rune(strings.TrimSpace(s))
	if len(rs) == 0 || len(rs) > 10 {
		return false
	}
	has := false
	for _, r := range rs {
		switch {
		case unicode.IsDigit(r), strings.ContainsRune("ivxlcdmIVXLCDM", r):
			has = true
		case strings.ContainsRune(".-·…()[]（）【】—– ", r):
		default:
			return false
		}
	}
	return has
}

func ocrIsMarginNum(s string) bool {
	rs := []rune(strings.TrimSpace(s))
	if len(rs) == 0 || len(rs) > 6 {
		return false
	}
	digits := 0
	for _, r := range rs {
		switch {
		case unicode.IsDigit(r):
			digits++
		case strings.ContainsRune("<>[]()〈〉《》「」【】 ", r):
		default:
			return false
		}
	}
	return digits >= 1 && digits <= 4
}
