package main

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// LayoutResult 单页几何后处理结果。
type LayoutResult struct {
	Text             string
	LayoutMode       string // single / double_column / left_sidebar / right_sidebar
	DoubleColumn     bool   // 兼容旧字段：double_column 时为 true
	KeptBlocks       int
	DroppedNoise     int
	DroppedMarginNum int
	AvgScore         float64
}

type boxItem struct {
	x1, y1, x2, y2 float64
	cx, cy, w, h   float64
	text           string
	score          float64
}

// assemblePageLayout 将 RapidOCR 的文本框数组整理为阅读顺序文本：
// 1. 过滤低置信度单字符噪点；
// 2. 判定版面形态：真双栏正文 / 左右不对称侧边注释栏（如日式图解技术书）/ 标准单栏；
// 3. 单栏正文中剥离严格落在版心外侧、且与正文同行的孤立 1-4 位原书页码边注；
// 4. 按严格 cy 排序、同行聚类、水平间距拼接与段落合并输出。
func assemblePageLayout(blocks []OCRBlock) LayoutResult {
	var items []boxItem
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
		x1, y1, x2, y2 := boundingRect(b.Box)
		if x2 <= x1 || y2 <= y1 {
			dropped++
			continue
		}
		items = append(items, boxItem{
			x1: x1, y1: y1, x2: x2, y2: y2,
			cx: (x1 + x2) / 2, cy: (y1 + y2) / 2,
			w: x2 - x1, h: y2 - y1,
			text: txt, score: b.Score,
		})
		scoreSum += b.Score
	}
	if len(items) == 0 {
		return LayoutResult{LayoutMode: "single", DroppedNoise: dropped}
	}

	medH := medianHeight(items)

	// 1. 优先判定对称双栏（论文/双页摊开扫描书）
	if isDouble, splitX := detectDoubleColumn(items); isDouble {
		return LayoutResult{
			Text:         layoutDoubleColumnBands(items, splitX, medH),
			LayoutMode:   "double_column",
			DoubleColumn: true,
			KeptBlocks:   len(items),
			DroppedNoise: dropped,
			AvgScore:     scoreSum / float64(len(items)),
		}
	}

	// 2. 判定不对称侧边栏（如左 20% 注释/图题栏 + 右 70% 正文栏）
	if mode, splitX := detectAsymmetricSidebar(items); mode != "" {
		return LayoutResult{
			Text:         layoutSidebarPage(items, mode, splitX, medH),
			LayoutMode:   mode,
			DoubleColumn: false,
			KeptBlocks:   len(items),
			DroppedNoise: dropped,
			AvgScore:     scoreSum / float64(len(items)),
		}
	}

	// 3. 标准单栏：温和过滤版心外孤立页码边注（如译著左右边栏 <21] / [22>）
	cleaned, marginDropped := stripMarginCalloutNumbers(items, medH)

	return LayoutResult{
		Text:             layoutSingleColumn(cleaned, medH),
		LayoutMode:       "single",
		DoubleColumn:     false,
		KeptBlocks:       len(cleaned),
		DroppedNoise:     dropped,
		DroppedMarginNum: marginDropped,
		AvgScore:         scoreSum / float64(len(items)),
	}
}

// layoutDoubleColumnBands 将双栏页按「跨中线通栏块」切分为纵向区段（bands）：
// 每段双栏区独立先排左栏再排右栏，跨栏标题/图表说明保留在原垂直位置。
func layoutDoubleColumnBands(items []boxItem, splitX, medH float64) string {
	sorted := sortByCY(items)
	isSpanning := func(it boxItem) bool {
		return it.x1 < splitX-medH && it.x2 > splitX+medH
	}

	var parts []string
	var leftCol, rightCol, spanBuf []boxItem
	flushColumns := func() {
		if s := layoutSingleColumn(leftCol, medH); s != "" {
			parts = append(parts, s)
		}
		if s := layoutSingleColumn(rightCol, medH); s != "" {
			parts = append(parts, s)
		}
		leftCol = leftCol[:0]
		rightCol = rightCol[:0]
	}
	flushSpan := func() {
		if len(spanBuf) == 0 {
			return
		}
		if s := layoutSingleColumn(spanBuf, medH); s != "" {
			parts = append(parts, s)
		}
		spanBuf = spanBuf[:0]
	}

	for _, it := range sorted {
		if isSpanning(it) {
			flushColumns()
			spanBuf = append(spanBuf, it)
			continue
		}
		flushSpan()
		if it.cx < splitX {
			leftCol = append(leftCol, it)
		} else {
			rightCol = append(rightCol, it)
		}
	}
	flushSpan()
	flushColumns()
	return strings.Join(parts, "\n\n")
}

// layoutSidebarPage 处理不对称侧边栏页面：先输出连续主正文（含跨栏页眉/标题），
// 再将侧边注释/图题作为一个完整块附在页末，彻底避免侧栏行横向撕裂正文句子。
func layoutSidebarPage(items []boxItem, mode string, splitX, medH float64) string {
	var mainItems, sideItems []boxItem
	for _, it := range items {
		isLeft := it.x2 <= splitX
		isRight := it.x1 >= splitX
		switch mode {
		case "left_sidebar":
			if isLeft {
				sideItems = append(sideItems, it)
			} else {
				mainItems = append(mainItems, it)
			}
		case "right_sidebar":
			if isRight {
				sideItems = append(sideItems, it)
			} else {
				mainItems = append(mainItems, it)
			}
		default:
			mainItems = append(mainItems, it)
		}
	}
	mainText := layoutSingleColumn(mainItems, medH)
	sideText := layoutSingleColumn(sideItems, medH)
	if sideText == "" {
		return mainText
	}
	if mainText == "" {
		return sideText
	}
	return mainText + "\n\n" + sideText
}

// detectAsymmetricSidebar 检测不对称文字侧边栏（如左 15%-30% 注释/图题栏 + 右 60%-75% 正文栏）：
// 1. 垂直中缝位于页面 18%-38%（左侧栏）或 62%-82%（右侧栏）；
// 2. 跨缝块极少（< 10%，通常只有页眉）；
// 3. 侧栏至少有 3 个块且包含实质文字（>= 12 字，纯页码/编号块占比 < 35%，绝不误命中目录页码列）；
// 4. 主栏至少有 8 个块、跨度 >= 页宽 45%、中位块宽 >= 页宽 20%。
func detectAsymmetricSidebar(items []boxItem) (string, float64) {
	if len(items) < 12 {
		return "", 0
	}
	minX, maxX := horizontalExtent(items)
	pageW := maxX - minX
	if pageW <= 200 {
		return "", 0
	}

	type cand struct {
		mode   string
		splitX float64
		cross  int
		gap    float64
	}
	var best cand
	found := false

	checkRange := func(mode string, loPct, hiPct float64) {
		for pct := loPct; pct <= hiPct; pct += 0.02 {
			sx := minX + pageW*pct
			var left, right []boxItem
			var cross int
			leftMaxX := minX
			rightMinX := maxX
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
					cross++
				}
			}
			gap := rightMinX - leftMaxX
			if gap < pageW*0.03 {
				continue
			}
			if float64(cross)/float64(len(items)) >= 0.10 {
				continue
			}

			var side, main []boxItem
			if mode == "left_sidebar" {
				side, main = left, right
			} else {
				side, main = right, left
			}
			if len(side) < 3 || len(main) < 8 {
				continue
			}
			if !isRealTextSidebar(side) || !isWideMainColumn(main, pageW) {
				continue
			}
			if !found || cross < best.cross || (cross == best.cross && gap > best.gap) {
				best = cand{mode: mode, splitX: (leftMaxX + rightMinX) / 2, cross: cross, gap: gap}
				found = true
			}
		}
	}

	checkRange("left_sidebar", 0.18, 0.36)
	checkRange("right_sidebar", 0.64, 0.82)
	if !found {
		return "", 0
	}
	return best.mode, best.splitX
}

func isRealTextSidebar(col []boxItem) bool {
	if len(col) < 3 {
		return false
	}
	numericCount := 0
	runes := 0
	for _, it := range col {
		if isShortNumericToken(it.text) {
			numericCount++
		}
		for _, r := range it.text {
			if !unicode.IsSpace(r) {
				runes++
			}
		}
	}
	if runes < 12 {
		return false
	}
	return float64(numericCount)/float64(len(col)) < 0.35
}

func isWideMainColumn(col []boxItem, pageW float64) bool {
	if len(col) < 8 {
		return false
	}
	cMinX, cMaxX := horizontalExtent(col)
	if (cMaxX - cMinX) < pageW*0.45 {
		return false
	}
	widths := make([]float64, len(col))
	for i, it := range col {
		widths[i] = it.w
	}
	return medianFloat(widths) >= pageW*0.20
}

// stripMarginCalloutNumbers 过滤单栏正文中严格落在版心左右外侧的孤立 1-4 位页码边注
// （如译著页边的 <21] / [22> 原书页码标记），满足全部严格条件才删，避免误伤目录与正文数字：
// 1. 页面至少有 6 个宽正文行（宽度 >= 页宽 45%），用来锚定稳定的 [bodyMinX, bodyMaxX]；
// 2. 目标块文本是 1-4 位纯数字/带简单箭头符号；
// 3. 目标块完全落在正文版心外侧（x2 < bodyMinX - 0.3*medH 或 x1 > bodyMaxX + 0.3*medH）；
// 4. 与某条宽正文行处于同一水平行（|cy - body.cy| <= 0.8*medH）。
func stripMarginCalloutNumbers(items []boxItem, medH float64) ([]boxItem, int) {
	minX, maxX := horizontalExtent(items)
	pageW := maxX - minX
	if pageW <= 200 {
		return items, 0
	}
	var wide []boxItem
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
		xs1[i] = it.x1
		xs2[i] = it.x2
	}
	sort.Float64s(xs1)
	sort.Float64s(xs2)
	// 取宽正文行左边界的 25 分位、右边界的 75 分位作为正文主版心边界
	bodyMinX := xs1[len(xs1)/4]
	bodyMaxX := xs2[(len(xs2)*3)/4]
	if bodyMaxX-bodyMinX < pageW*0.45 {
		return items, 0
	}

	out := make([]boxItem, 0, len(items))
	dropped := 0
	for _, it := range items {
		outsideLeft := it.x2 < bodyMinX-medH*0.3
		outsideRight := it.x1 > bodyMaxX+medH*0.3
		if (outsideLeft || outsideRight) && isMarginCalloutNum(it.text) {
			sharesBodyLine := false
			for _, w := range wide {
				if math.Abs(it.cy-w.cy) <= medH*0.8 {
					sharesBodyLine = true
					break
				}
			}
			if sharesBodyLine {
				dropped++
				continue
			}
		}
		out = append(out, it)
	}
	return out, dropped
}

func isMarginCalloutNum(s string) bool {
	s = strings.TrimSpace(s)
	rs := []rune(s)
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

func horizontalExtent(items []boxItem) (float64, float64) {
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

func boundingRect(pts [][2]float64) (x1, y1, x2, y2 float64) {
	if len(pts) == 0 {
		return 0, 0, 0, 0
	}
	x1, y1 = pts[0][0], pts[0][1]
	x2, y2 = pts[0][0], pts[0][1]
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

func medianHeight(items []boxItem) float64 {
	hs := make([]float64, len(items))
	for i, it := range items {
		hs[i] = it.h
	}
	sort.Float64s(hs)
	h := hs[len(hs)/2]
	if h < 8 {
		return 8
	}
	return h
}

func medianFloat(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := make([]float64, len(vals))
	copy(cp, vals)
	sort.Float64s(cp)
	return cp[len(cp)/2]
}

// isShortNumericToken 判断块文本是否为纯页码/编号/点线（如 "18"、"124"、"(4.1)"、"......"、"iv"）。
func isShortNumericToken(s string) bool {
	s = strings.TrimSpace(s)
	rs := []rune(s)
	if len(rs) == 0 || len(rs) > 10 {
		return false
	}
	hasDigitOrRoman := false
	for _, r := range rs {
		switch {
		case unicode.IsDigit(r):
			hasDigitOrRoman = true
		case strings.ContainsRune("ivxlcdmIVXLCDM", r):
			hasDigitOrRoman = true
		case strings.ContainsRune(".-·…()[]（）【】—– ", r):
		default:
			return false
		}
	}
	return hasDigitOrRoman
}

// detectDoubleColumn 严格对称双栏判定（排除目录页与右对齐编号页）。
func detectDoubleColumn(items []boxItem) (bool, float64) {
	if len(items) < 10 {
		return false, 0
	}
	minX, maxX := horizontalExtent(items)
	pageW := maxX - minX
	if pageW <= 200 {
		return false, 0
	}

	bestSplit := 0.0
	bestCross := len(items) + 1
	found := false

	for pct := 0.44; pct <= 0.56; pct += 0.02 {
		sx := minX + pageW*pct
		var left, right []boxItem
		var cross int
		for _, it := range items {
			switch {
			case it.x2 <= sx:
				left = append(left, it)
			case it.x1 >= sx:
				right = append(right, it)
			default:
				cross++
			}
		}
		if len(left) < 5 || len(right) < 5 {
			continue
		}
		if float64(cross)/float64(len(items)) >= 0.20 {
			continue
		}
		if !isRealBodyColumn(left, pageW) || !isRealBodyColumn(right, pageW) {
			continue
		}
		leftChars := columnRuneCount(left)
		rightChars := columnRuneCount(right)
		if leftChars < 30 || rightChars < 30 {
			continue
		}
		minChars, maxChars := leftChars, rightChars
		if minChars > maxChars {
			minChars, maxChars = maxChars, minChars
		}
		if float64(minChars)/float64(maxChars) < 0.25 {
			continue
		}
		if cross < bestCross {
			bestCross = cross
			bestSplit = sx
			found = true
		}
	}
	return found, bestSplit
}

func isRealBodyColumn(col []boxItem, pageW float64) bool {
	if len(col) == 0 {
		return false
	}
	minX, maxX := horizontalExtent(col)
	widths := make([]float64, len(col))
	numericCount := 0
	for i, it := range col {
		widths[i] = it.w
		if isShortNumericToken(it.text) {
			numericCount++
		}
	}
	if (maxX-minX) < pageW*0.25 {
		return false
	}
	if medianFloat(widths) < pageW*0.15 {
		return false
	}
	if float64(numericCount)/float64(len(col)) >= 0.35 {
		return false
	}
	return true
}

func columnRuneCount(col []boxItem) int {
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

func sortByCY(items []boxItem) []boxItem {
	sorted := make([]boxItem, len(items))
	copy(sorted, items)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].cy != sorted[j].cy {
			return sorted[i].cy < sorted[j].cy
		}
		return sorted[i].x1 < sorted[j].x1
	})
	return sorted
}

type textLine struct {
	y1, y2, cySum float64
	items         []boxItem
}

func (l *textLine) cy() float64 {
	return l.cySum / float64(len(l.items))
}

func layoutSingleColumn(items []boxItem, medH float64) string {
	if len(items) == 0 {
		return ""
	}
	sorted := sortByCY(items)

	var lines []textLine
	for _, it := range sorted {
		if len(lines) > 0 && math.Abs(it.cy-lines[len(lines)-1].cy()) <= medH*0.5 {
			ln := &lines[len(lines)-1]
			ln.items = append(ln.items, it)
			ln.cySum += it.cy
			if it.y1 < ln.y1 {
				ln.y1 = it.y1
			}
			if it.y2 > ln.y2 {
				ln.y2 = it.y2
			}
		} else {
			lines = append(lines, textLine{y1: it.y1, y2: it.y2, cySum: it.cy, items: []boxItem{it}})
		}
	}

	var b strings.Builder
	for i, ln := range lines {
		sort.Slice(ln.items, func(a, c int) bool { return ln.items[a].x1 < ln.items[c].x1 })
		lineText := joinLineItems(ln.items, medH)
		if lineText == "" {
			continue
		}
		if i > 0 {
			gap := ln.y1 - lines[i-1].y2
			if gap > medH*0.95 {
				b.WriteString("\n\n")
			} else {
				b.WriteByte('\n')
			}
		}
		b.WriteString(lineText)
	}
	return strings.TrimSpace(b.String())
}

func joinLineItems(items []boxItem, medH float64) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	for i, it := range items {
		if i > 0 {
			hGap := it.x1 - items[i-1].x2
			if hGap > medH*2.2 || needsSpaceBetween(items[i-1].text, it.text) {
				b.WriteByte(' ')
			}
		}
		b.WriteString(it.text)
	}
	return strings.TrimSpace(b.String())
}

func needsSpaceBetween(prev, next string) bool {
	pr := []rune(prev)
	nr := []rune(next)
	if len(pr) == 0 || len(nr) == 0 {
		return false
	}
	last := pr[len(pr)-1]
	first := nr[0]
	if unicode.Is(unicode.Han, last) && unicode.Is(unicode.Han, first) {
		return false
	}
	return true
}
