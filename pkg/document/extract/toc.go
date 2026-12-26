package extract

// 目录页两级剥离（页级整删 + 行级条目行），同步维护 HeadingMark 偏移不变量
// （落在被删页/行的 mark 丢弃，其余前移修正）。
// 必须在结构匹配之后执行，避免页级删除移除 \f 破坏 docling ±2 页窗口；
// 整书删除页占比超过 15% 时放弃页级仅做行级，行级跳过围栏代码块内部。

import (
	"regexp"
	"sort"
	"strings"
)

// tocEntryRe 目录条目行：标题文本 + 引导线 + 行尾页码（1~4 位）。
// 三种引导形态：空格分隔点串（". . . . "，poppler 渲染常见）、连续点串
// （"......"）、中文省略号（"……"）。页码必须在行尾（允许尾随空白）——
// 正文里 "版本 1.2.3.4"（点后跟数字而非行尾）与 "等待……"（无行尾页码）
// 均不匹配；代码行 fmt.Println("a....1") 因行尾是引号不匹配。
var tocEntryRe = regexp.MustCompile(`(?:(?:\.\s*){3,}|\.{4,}|(?:…\s*){2,})\d{1,4}\s*$`)

// tocFenceRe 围栏标记行（``` 或 ~~~ 开头）——行级剥离跳过围栏内部。
var tocFenceRe = regexp.MustCompile("^(```|~~~)")

// 页级判定与护栏参数。
const (
	tocPageDensity   = 0.30 // 页内非空行中目录条目行占比阈值
	tocPageMinLines  = 10   // 参与判定的最少非空行数（短页不判，防误伤版权页等）
	tocMaxDroppedPct = 0.15 // 整书删除页数占总页数上限，超出视为误伤
)

// stripTOC 执行页级与行级目录剥离，返回剥离后文本与偏移修正后的 marks。
func stripTOC(content string, marks []HeadingMark) (string, []HeadingMark) {
	out, outMarks, _, _ := stripTOCWithStats(content, marks)
	return out, outMarks
}

// stripTOCWithStats 同 stripTOC，额外返回删除页数与删除行数供生产日志观测。
func stripTOCWithStats(content string, marks []HeadingMark) (string, []HeadingMark, int, int) {
	pagesDropped := 0
	if strings.Contains(content, "\f") {
		content, marks, pagesDropped = dropTOCPagesMarks(content, marks)
	}
	var linesDropped int
	content, marks, linesDropped = stripTOCLinesMarks(content, marks)
	return content, marks, pagesDropped, linesDropped
}

// stripTOCDiag 带统计版（测试与诊断用）：返回剥离后文本、删除页数、删除行数。
func stripTOCDiag(content string) (string, int, int) {
	pagesDropped := 0
	if strings.Contains(content, "\f") {
		content, _, pagesDropped = dropTOCPagesMarks(content, nil)
	}
	linesDropped := 0
	content, _, linesDropped = stripTOCLinesMarks(content, nil)
	return content, pagesDropped, linesDropped
}

// dropTOCPagesMarks 页级删除：按 \f 分页，先统计全部密度达标页——数量超过
// 总页数 15% 上限时判定为误伤（正常书籍的目录页远低于此占比），放弃页级
// 整体回退（只做行级）；未超限则全部删除。落在我们删除页上的 marks 一并
// 丢弃，其余按页前缀 rune 数（含页间 \f）前移修正。
func dropTOCPagesMarks(content string, marks []HeadingMark) (string, []HeadingMark, int) {
	pages := strings.Split(content, "\f")
	lens := make([]int, len(pages))
	starts := make([]int, len(pages)) // 页首 rune 偏移（页间 \f 计 1）
	at := 0
	for i, pg := range pages {
		starts[i] = at
		lens[i] = len([]rune(pg))
		at += lens[i] + 1
	}
	var tocIdx []int
	for i, pg := range pages {
		if isTOCPage(pg) {
			tocIdx = append(tocIdx, i)
		}
	}
	if len(tocIdx) == 0 || float64(len(tocIdx)) > float64(len(pages))*tocMaxDroppedPct {
		return content, marks, 0
	}
	drop := make(map[int]bool, len(tocIdx))
	for _, i := range tocIdx {
		drop[i] = true
	}
	// shift[i] = 页 i 之前累计删除的 rune 数（被删页各贡献 len+1，含 \f）
	shift := make([]int, len(pages))
	acc := 0
	for i := range pages {
		shift[i] = acc
		if drop[i] {
			acc += lens[i] + 1
		}
	}
	out := make([]HeadingMark, 0, len(marks))
	for _, m := range marks {
		pi := sort.Search(len(starts), func(j int) bool { return starts[j] > m.Offset }) - 1
		if pi < 0 {
			pi = 0
		}
		if drop[pi] {
			continue // 标题行随页删除
		}
		m.Offset -= shift[pi]
		out = append(out, m)
	}
	return strings.Join(keepPages(pages, drop), "\f"), out, len(tocIdx)
}

// keepPages 过滤掉 drop 标记的页。
func keepPages(pages []string, drop map[int]bool) []string {
	kept := make([]string, 0, len(pages))
	for i, pg := range pages {
		if !drop[i] {
			kept = append(kept, pg)
		}
	}
	return kept
}

// isTOCPage 页级判定：非空行 ≥ tocPageMinLines 且目录条目行占比 ≥ tocPageDensity。
func isTOCPage(pg string) bool {
	nonEmpty, tocLines := 0, 0
	for _, ln := range strings.Split(pg, "\n") {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		nonEmpty++
		if tocEntryRe.MatchString(t) {
			tocLines++
		}
	}
	if nonEmpty < tocPageMinLines {
		return false
	}
	return float64(tocLines)/float64(nonEmpty) >= tocPageDensity
}

// stripTOCLines 行级剥离（纯文本，测试入口）：删除围栏外的目录条目行。
func stripTOCLines(content string) string {
	out, _, _ := stripTOCLinesMarks(content, nil)
	return out
}

// stripTOCLinesMarks 行级剥离（marks 感知）：删除围栏外的目录条目行，落在
// 被删行上的 marks 丢弃，其余按行前缀 rune 数（含换行）前移修正。围栏状态
// 逐行翻转（``` / ~~~），围栏内的行原样保留。
func stripTOCLinesMarks(content string, marks []HeadingMark) (string, []HeadingMark, int) {
	lines := strings.Split(content, "\n")
	offs := make([]int, len(lines)) // 行首 rune 偏移（换行计 1）
	at := 0
	for i, ln := range lines {
		offs[i] = at
		at += len([]rune(ln)) + 1
	}
	inFence := false
	dropped := 0
	drop := make([]bool, len(lines))
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if tocFenceRe.MatchString(t) {
			inFence = !inFence
		}
		if !inFence && tocEntryRe.MatchString(t) {
			drop[i] = true
			dropped++
		}
	}
	if dropped == 0 {
		return content, marks, 0
	}
	// shift[i] = 行 i 之前累计删除的 rune 数（被删行各贡献 len+1，含换行）
	shift := make([]int, len(lines))
	acc := 0
	for i := range lines {
		shift[i] = acc
		if drop[i] {
			acc += len([]rune(lines[i])) + 1
		}
	}
	out := make([]HeadingMark, 0, len(marks))
	for _, m := range marks {
		li := sort.Search(len(offs), func(j int) bool { return offs[j] > m.Offset }) - 1
		if li < 0 {
			li = 0
		}
		if drop[li] {
			continue // 标题行被剥离（目录行不该有 mark，防御性兜底）
		}
		m.Offset -= shift[li]
		out = append(out, m)
	}
	var b strings.Builder
	for i, ln := range lines {
		if drop[i] {
			continue
		}
		b.WriteString(ln)
		b.WriteByte('\n')
	}
	result := b.String()
	if !strings.HasSuffix(content, "\n") { // 保持原文末尾换行状态
		result = strings.TrimSuffix(result, "\n")
	}
	return result, out, dropped
}
