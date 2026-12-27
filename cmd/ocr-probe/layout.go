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
	cx, cy, h      float64
	text           string
	score          float64
}

// assemblePageLayout 将 RapidOCR 的文本框数组整理为阅读顺序文本：
// 1. 过滤低置信度单字符噪点；
// 2. 检测是否为双栏版面，分栏排阅读序；
// 3. 合并同行文本框（自动处理中英文空格）；
// 4. 按垂直间距合并段落。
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
			cx: (x1 + x2) / 2, cy: (y1 + y2) / 2, h: y2 - y1,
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
		var fullTop, leftCol, rightCol, fullBottom []boxItem
		// 判定顶/底部跨栏区：先找左右栏的垂直边界，再把跨中线的通栏块归到顶或底
		for _, it := range items {
			spansMid := it.x1 < splitX-medH && it.x2 > splitX+medH
			if !spansMid {
				if it.cx < splitX {
					leftCol = append(leftCol, it)
				} else {
					rightCol = append(rightCol, it)
				}
			}
		}
		colTopY := math.MaxFloat64
		for _, it := range leftCol {
			if it.y1 < colTopY {
				colTopY = it.y1
			}
		}
		for _, it := range rightCol {
			if it.y1 < colTopY {
				colTopY = it.y1
			}
		}
		for _, it := range items {
			spansMid := it.x1 < splitX-medH && it.x2 > splitX+medH
			if !spansMid {
				continue
			}
			if it.cy <= colTopY {
				fullTop = append(fullTop, it)
			} else {
				fullBottom = append(fullBottom, it)
			}
		}
		var parts []string
		for _, group := range [][]boxItem{fullTop, leftCol, rightCol, fullBottom} {
			if s := layoutSingleColumn(group, medH); s != "" {
				parts = append(parts, s)
			}
		}
		text = strings.Join(parts, "\n\n")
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

// detectDoubleColumn 轻量双栏判定：在页面水平范围的 42%~58% 内寻找贯通中缝，
// 满足左右两侧各有 ≥4 个非跨栏块且跨中线块占比 < 20%。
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
	width := maxX - minX
	if width <= 200 {
		return false, 0
	}

	bestSplit := minX + width*0.5
	bestCross := len(items) + 1
	bestLeft, bestRight := 0, 0
	for pct := 0.44; pct <= 0.56; pct += 0.02 {
		sx := minX + width*pct
		var left, right, cross int
		for _, it := range items {
			switch {
			case it.x2 <= sx:
				left++
			case it.x1 >= sx:
				right++
			default:
				cross++
			}
		}
		if left >= 4 && right >= 4 && cross < bestCross {
			bestCross = cross
			bestSplit = sx
			bestLeft = left
			bestRight = right
		}
	}
	if bestLeft >= 4 && bestRight >= 4 && float64(bestCross)/float64(len(items)) < 0.20 {
		return true, bestSplit
	}
	return false, 0
}

type textLine struct {
	y1, y2, cy float64
	items      []boxItem
}

func layoutSingleColumn(items []boxItem, medH float64) string {
	if len(items) == 0 {
		return ""
	}
	sorted := make([]boxItem, len(items))
	copy(sorted, items)
	sort.Slice(sorted, func(i, j int) bool {
		if math.Abs(sorted[i].cy-sorted[j].cy) <= medH*0.45 {
			return sorted[i].x1 < sorted[j].x1
		}
		return sorted[i].cy < sorted[j].cy
	})

	var lines []textLine
	for _, it := range sorted {
		if len(lines) > 0 && math.Abs(it.cy-lines[len(lines)-1].cy) <= medH*0.5 {
			ln := &lines[len(lines)-1]
			ln.items = append(ln.items, it)
			if it.y1 < ln.y1 {
				ln.y1 = it.y1
			}
			if it.y2 > ln.y2 {
				ln.y2 = it.y2
			}
			ln.cy = (ln.y1 + ln.y2) / 2
		} else {
			lines = append(lines, textLine{y1: it.y1, y2: it.y2, cy: it.cy, items: []boxItem{it}})
		}
	}

	var b strings.Builder
	for i, ln := range lines {
		sort.Slice(ln.items, func(a, c int) bool { return ln.items[a].x1 < ln.items[c].x1 })
		lineText := joinLineItems(ln.items)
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

func joinLineItems(items []boxItem) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	for i, it := range items {
		if i > 0 && needsSpaceBetween(items[i-1].text, it.text) {
			b.WriteByte(' ')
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
	// 两边都是汉字时不加空格；英文/数字相邻时补空格
	if unicode.Is(unicode.Han, last) && unicode.Is(unicode.Han, first) {
		return false
	}
	return true
}
