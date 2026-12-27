package main

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// LayoutResult 单页几何后处理结果。
type LayoutResult struct {
	Text         string
	DoubleColumn bool
	KeptBlocks   int
	DroppedNoise int
	AvgScore     float64
}

type boxItem struct {
	x1, y1, x2, y2 float64
	cx, cy, w, h   float64
	text           string
	score          float64
}

// assemblePageLayout 将 RapidOCR 的文本框数组整理为阅读顺序文本：
// 1. 过滤低置信度单字符噪点；
// 2. 检测是否为真正的双栏正文（排除目录页、右对齐页码/公式号等伪双栏）；
// 3. 若为双栏，按通栏块纵向分段，段内先左栏后右栏，避免跨栏标题被挪到页尾；
// 4. 合并同行文本框（严格按 y 聚类再按 x 排序）并按垂直间距合并段落。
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
		return LayoutResult{DroppedNoise: dropped}
	}

	medH := medianHeight(items)
	isDouble, splitX := detectDoubleColumn(items)

	var text string
	if isDouble {
		text = layoutDoubleColumnBands(items, splitX, medH)
	} else {
		text = layoutSingleColumn(items, medH)
	}

	return LayoutResult{
		Text:         text,
		DoubleColumn: isDouble,
		KeptBlocks:   len(items),
		DroppedNoise: dropped,
		AvgScore:     scoreSum / float64(len(items)),
	}
}

// layoutDoubleColumnBands 将双栏页按「跨中线通栏块」切分为纵向区段（bands）：
// 每段双栏区独立先排左栏再排右栏，跨栏标题/图表说明保留在原垂直位置，不再被挤到页尾。
func layoutDoubleColumnBands(items []boxItem, splitX, medH float64) string {
	sorted := make([]boxItem, len(items))
	copy(sorted, items)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].cy != sorted[j].cy {
			return sorted[i].cy < sorted[j].cy
		}
		return sorted[i].x1 < sorted[j].x1
	})

	isSpanning := func(it boxItem) bool {
		return it.x1 < splitX-medH && it.x2 > splitX+medH
	}

	var parts []string
	var leftCol, rightCol []boxItem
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

	var spanBuf []boxItem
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
// 目录页右侧几乎全是此类短编号块，用于区分真双栏正文与目录/编号页。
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
			// 允许页码/公式号标点与引导点线
		default:
			return false
		}
	}
	return hasDigitOrRoman
}

// detectDoubleColumn 严格双栏判定，防止目录页（左标题 + 右页码）或右对齐公式号误判为双栏：
// 1. 页面主体水平范围 44%~56% 存在低跨线中缝（跨中线块占比 < 20%）；
// 2. 左右两侧各有 ≥ 5 个非跨栏块；
// 3. 左右两栏均具备真实正文栏宽（各自跨度 ≥ 页宽 25%，且中位块宽 ≥ 页宽 15%）；
// 4. 左右两栏均具备均衡的实质文字量（任一侧字符数 ≥ 另一侧 25% 且 ≥ 30 字）；
// 5. 右栏中页码/纯编号块占比 < 35%（一票否决目录页与公式编号页）。
func detectDoubleColumn(items []boxItem) (bool, float64) {
	if len(items) < 10 {
		return false, 0
	}
	minX, maxX := items[0].x1, items[0].x2
	for _, it := range items[1:] {
		if it.x1 < minX {
			minX = it.x1
		}
		if it.x2 > maxX {
			maxX = it.x2
		}
	}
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
	minX, maxX := col[0].x1, col[0].x2
	widths := make([]float64, len(col))
	numericCount := 0
	for i, it := range col {
		if it.x1 < minX {
			minX = it.x1
		}
		if it.x2 > maxX {
			maxX = it.x2
		}
		widths[i] = it.w
		if isShortNumericToken(it.text) {
			numericCount++
		}
	}
	// 栏整体跨度至少占页宽 25%，且块宽中位数至少占页宽 15%
	if (maxX-minX) < pageW*0.25 {
		return false
	}
	if medianFloat(widths) < pageW*0.15 {
		return false
	}
	// 超过 35% 是纯数字/页码块 → 视为目录页码列或表格数字列，非双栏正文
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
	// 严格按 cy 升序（保证排序 comparator 传递性，不发生跨行跳位）
	sorted := make([]boxItem, len(items))
	copy(sorted, items)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].cy != sorted[j].cy {
			return sorted[i].cy < sorted[j].cy
		}
		return sorted[i].x1 < sorted[j].x1
	})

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
	// 两边都是汉字时不加空格；汉字与页码/英文/数字相邻时保留空格
	if unicode.Is(unicode.Han, last) && unicode.Is(unicode.Han, first) {
		return false
	}
	return true
}
