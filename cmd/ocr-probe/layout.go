package main

import (
	"absorb-agent/pkg/document/extract"
)

// LayoutResult 复用生产 pkg/document/extract 的 GapTree 版面结果，保证探针与正式管线零漂移。
type LayoutResult struct {
	Text         string
	LayoutMode   string
	DoubleColumn bool
	KeptBlocks   int
	DroppedNoise int
	AvgScore     float64
}

func assemblePageLayout(blocks []OCRBlock) LayoutResult {
	in := make([]extract.OCRBlock, len(blocks))
	for i, b := range blocks {
		in[i] = extract.OCRBlock{Box: b.Box, Text: b.Text, Score: b.Score}
	}
	res := extract.AssembleOCRLayout(in)
	return LayoutResult{
		Text:         res.Text,
		LayoutMode:   res.LayoutMode,
		DoubleColumn: res.LayoutMode == "multi_column",
		KeptBlocks:   res.KeptBlocks,
		DroppedNoise: res.DroppedNoise,
		AvgScore:     res.AvgScore,
	}
}
