package document

// ingest 编排测试：Bundle 组装（chunks/marks/sections/vectors 配对）、
// ProcessStream 回调序与配对、错误形态（空输入/无端口/空文本）。
// 生产形态两路：HTML 样例有标题行无 marks（路径来自标题分区）；PDF 样例
// 无标题行有 marks（路径来自中点赋值）——两者不共存（marks 赋值覆盖语义
// 与宿主原实现一致）。

import (
	"context"
	"errors"
	"strings"
	"testing"

	"absorb-agent/pkg/document/extract"
)

// fakeExtractor 预置产物替身。
type fakeIngestExtractor struct {
	res *extract.Result
	err error
}

func (f fakeIngestExtractor) Extract(ctx context.Context, url string) (*extract.Result, error) {
	return f.res, f.err
}

// fakeIngestEmbedder 记录输入并返回定长向量。
type fakeIngestEmbedder struct {
	inputs []string
}

func (f *fakeIngestEmbedder) Model() string { return "fake-embed-model" }

func (f *fakeIngestEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	f.inputs = append(f.inputs, texts...)
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{float32(i + 1)}
	}
	return out, nil
}

var ingestHTMLSample = "# 部署指南\n\n" + strings.Repeat("安装章节的正文内容。", 60) +
	"\n\n## 高级配置\n\n" + strings.Repeat("配置章节的正文内容。", 60)

// ingestPDFSample 纯文本样例（无标题行）：导语 1000 rune + 标题行 + 正文
// 1000 rune，marks 指向标题行首（模拟 extract 产物）。
var ingestPDFSample = strings.Repeat("甲", 1000) + "\n第二章 高级配置\n" + strings.Repeat("乙", 1000)

func TestProcessBundleAssembly(t *testing.T) {
	ctx := context.Background()
	emb := &fakeIngestEmbedder{}
	p := New(
		WithExtractor(fakeIngestExtractor{res: &extract.Result{
			Content: ingestHTMLSample, ContentType: "text/markdown", FinalURL: "https://x/final",
		}}),
		WithEmbedder(emb),
	)
	b, err := p.Process(ctx, Input{URL: "https://x/doc", Title: "文档"})
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if b.Text != ingestHTMLSample {
		t.Fatal("Bundle.Text 应携带完整正文")
	}
	if b.Doc.MIME != "text/markdown" || b.Doc.FinalURL != "https://x/final" || b.Doc.Truncated {
		t.Fatalf("DocMeta 元信息不符: %+v", b.Doc)
	}
	if b.Doc.CharCount != len([]rune(ingestHTMLSample)) || b.Doc.ByteSize != int64(len(ingestHTMLSample)) {
		t.Fatalf("字数/字节数不符: %+v", b.Doc)
	}
	if b.Doc.ContentSHA == "" {
		t.Fatal("ContentSHA 缺失")
	}
	if len(b.Chunks) != 2 || b.Chunks[0].SectionPath != "部署指南" || b.Chunks[1].SectionPath != "部署指南 > 高级配置" {
		t.Fatalf("切块/面包屑不符: %+v", b.Chunks)
	}
	for i, c := range b.Chunks {
		if c.Index != i {
			t.Fatalf("chunk %d Index = %d", i, c.Index)
		}
	}
	if b.Sections != nil || b.Marks != nil {
		t.Fatalf("无 marks 时 Sections/Marks 应为空: %+v %+v", b.Sections, b.Marks)
	}
	if len(b.Vectors) != len(b.Chunks) || b.Doc.EmbedModel != "fake-embed-model" {
		t.Fatalf("向量配对/模型标识不符: %+v", b.Doc)
	}
	if len(emb.inputs) != len(b.Chunks) {
		t.Fatalf("embed 输入数不符: %d", len(emb.inputs))
	}
	for i, in := range emb.inputs {
		if in != b.Chunks[i].Text {
			t.Fatalf("embed 输入 %d 应为纯正文", i)
		}
	}
}

// TestProcessMarkAssignment PDF 形态：无标题行纯文本 + marks 中点赋值。
func TestProcessMarkAssignment(t *testing.T) {
	ctx := context.Background()
	markOffset := len([]rune(strings.Repeat("甲", 1000))) + 1 // 标题行首（导语后）
	mark := extract.HeadingMark{
		Offset: markOffset, Level: 1, Title: "第二章 高级配置",
		Path: []string{"第二章 高级配置"},
	}
	p := New(WithExtractor(fakeIngestExtractor{res: &extract.Result{
		Content: ingestPDFSample, ContentType: "application/pdf", Marks: []extract.HeadingMark{mark},
	}}))
	b, err := p.Process(ctx, Input{URL: "https://x/book.pdf"})
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(b.Marks) != 1 || len(b.Sections) != 1 || b.Sections[0].Path != "第二章 高级配置" || b.Sections[0].Level != 1 {
		t.Fatalf("Marks/Sections 透传不符: %+v %+v", b.Marks, b.Sections)
	}
	covered := 0
	for _, c := range b.Chunks {
		// 中点越过 mark 的块归新章节（块边界等价不变式由 chunker/marks_test 兜底）
		if c.SectionPath == "第二章 高级配置" {
			covered++
		}
	}
	if covered == 0 {
		t.Fatalf("中点赋值未生效: %+v", b.Chunks)
	}
}

func TestProcessStreamCallbackOrder(t *testing.T) {
	ctx := context.Background()
	mark := extract.HeadingMark{Offset: 0, Level: 1, Title: "部署指南", Path: []string{"部署指南"}}
	p := New(
		WithExtractor(fakeIngestExtractor{res: &extract.Result{
			Content: ingestHTMLSample, ContentType: "text/markdown", Marks: []extract.HeadingMark{mark},
		}}),
		WithEmbedder(&fakeIngestEmbedder{}),
	)
	rec := &sinkRecorder{}
	if err := p.ProcessStream(ctx, Input{URL: "https://x/doc"}, rec); err != nil {
		t.Fatalf("ProcessStream: %v", err)
	}
	if rec.metas != 1 || rec.sections != 1 || rec.chunks == 0 {
		t.Fatalf("回调次数异常: metas=%d sections=%d chunks=%d", rec.metas, rec.sections, rec.chunks)
	}
	if rec.order[0] != "meta" {
		t.Fatalf("首回调应为 meta: %v", rec.order)
	}
	if rec.metas+rec.sections+rec.chunks != len(rec.order) || rec.errs != 0 || !rec.vecPaired {
		t.Fatalf("回调序/错误/向量配对异常: %+v", rec)
	}
}

// sinkRecorder 回调记录器：事件序 + 向量配对断言。
type sinkRecorder struct {
	metas, sections, chunks, errs int
	order                         []string
	vecPaired                     bool
}

func (r *sinkRecorder) OnMeta(ctx context.Context, m DocMeta) error {
	r.metas++
	r.order = append(r.order, "meta")
	return nil
}

func (r *sinkRecorder) OnSection(ctx context.Context, s Section) error {
	r.sections++
	r.order = append(r.order, "section")
	return nil
}

func (r *sinkRecorder) OnChunk(ctx context.Context, c Chunk, vec []float32) error {
	r.chunks++
	r.order = append(r.order, "chunk")
	if vec == nil || len(vec) != 1 {
		r.errs++
	} else {
		r.vecPaired = r.vecPaired || vec[0] > 0
	}
	return nil
}

func TestProcessErrorShapes(t *testing.T) {
	ctx := context.Background()
	t.Run("空输入", func(t *testing.T) {
		if _, err := New().Process(ctx, Input{}); err != ErrInvalidInput {
			t.Fatalf("err = %v, want ErrInvalidInput", err)
		}
	})
	t.Run("无提取器无抓取器", func(t *testing.T) {
		if _, err := New().Process(ctx, Input{URL: "https://x"}); err != ErrNoFetcher {
			t.Fatalf("err = %v, want ErrNoFetcher", err)
		}
	})
	t.Run("空文本按 no_text 拒绝", func(t *testing.T) {
		p := New(WithExtractor(fakeIngestExtractor{res: &extract.Result{Content: "   \n "}}))
		_, err := p.Process(ctx, Input{URL: "https://x"})
		var ee *extract.Error
		if err == nil || !errors.As(err, &ee) || ee.Status != extract.StatusNoText {
			t.Fatalf("err = %v, want no_text", err)
		}
	})
	t.Run("Sink 回调错误中止", func(t *testing.T) {
		p := New(WithExtractor(fakeIngestExtractor{res: &extract.Result{Content: ingestHTMLSample}}))
		want := context.Canceled
		err := p.ProcessStream(ctx, Input{URL: "https://x"}, failOnceSink{want: want})
		if err != want {
			t.Fatalf("err = %v, want %v", err, want)
		}
	})
}

// failOnceSink meta 即失败的回调（验证出错即中止）。
type failOnceSink struct{ want error }

func (s failOnceSink) OnMeta(ctx context.Context, m DocMeta) error     { return s.want }
func (s failOnceSink) OnSection(ctx context.Context, s2 Section) error { return nil }
func (s failOnceSink) OnChunk(ctx context.Context, c Chunk, v []float32) error {
	return nil
}
