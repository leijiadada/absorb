// ingest.go 摄入编排（私有）：提取 → 结构 marks → 切块 → embed → Bundle/Sink。
// 库不持有存储：产物经 Bundle 交接入端落库，或经 Sink 流式回调（事务边界在
// Sink 实现侧，库不重放、不续传）。
package document

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"absorb-agent/pkg/document/extract"
)

// Process 摄入管线：提取 → 结构 → 切块 → embed → Bundle。
// 提取两形态（稳定面①）：
//   - 融合模式：注入 Extractor（WithExtractor）时 URL 语义归提取器（宿主
//     抓取链一步完成获取+提取），FetchPolicy 终审先于提取；
//   - 代抓模式：未注入 Extractor 时 URL 经 Fetcher 代抓字节 + 库内提取
//     （PDF 走 poppler 单引擎，文本直通；HTML 主内容提取属接入端预处理）。
//
// Bytes 自带时直接按字节提取，不经网络与策略。
func (p *Pipeline) Process(ctx context.Context, in Input) (*Bundle, error) {
	if strings.TrimSpace(in.URL) == "" && len(in.Bytes) == 0 {
		return nil, ErrInvalidInput
	}
	res, err := p.extractDocument(ctx, in)
	if err != nil {
		return nil, err
	}
	return p.assemble(ctx, in, res)
}

// ProcessStream 流式摄入：同一编排，产物经 Sink 回调交付（Meta → Sections →
// Chunks 顺序）；回调出错即中止且不再回调。
func (p *Pipeline) ProcessStream(ctx context.Context, in Input, sink Sink) error {
	if sink == nil {
		return ErrInvalidInput
	}
	b, err := p.Process(ctx, in)
	if err != nil {
		return err
	}
	if err := sink.OnMeta(ctx, b.Doc); err != nil {
		return err
	}
	for _, sec := range b.Sections {
		if err := sink.OnSection(ctx, sec); err != nil {
			return err
		}
	}
	for i, c := range b.Chunks {
		var vec []float32
		if b.Vectors != nil {
			vec = b.Vectors[i]
		}
		if err := sink.OnChunk(ctx, c, vec); err != nil {
			return err
		}
	}
	return nil
}

// extractDocument 提取段：按 Input 形态分流到融合/代抓/自带字节三路。
func (p *Pipeline) extractDocument(ctx context.Context, in Input) (*extract.Result, error) {
	url := strings.TrimSpace(in.URL)
	if len(in.Bytes) == 0 {
		// 公网 URL 终审先于任何获取（SSRF 拦截语义与宿主 prepare 一致）；
		// 失败映射为 invalid_url 产品状态
		if p.policy != nil {
			if err := p.policy.Check(ctx, url); err != nil {
				return nil, &extract.Error{Status: extract.StatusInvalidURL, Message: err.Error(), Err: err}
			}
		}
		if p.extractor != nil {
			return p.extractor.Extract(ctx, url)
		}
		if p.fetcher == nil {
			return nil, ErrNoFetcher
		}
		fr, err := p.fetcher.Fetch(ctx, FetchRequest{URL: url})
		if err != nil {
			return nil, err
		}
		in = Input{Title: in.Title, MIME: fr.MIME, Bytes: fr.Bytes, URL: fr.FinalURL, Meta: in.Meta}
		url = fr.FinalURL
	}
	if isPDFBytes(in.MIME, in.Bytes) {
		return extract.NewPDFExtractor(nil).ExtractBytes(ctx, url, in.Bytes)
	}
	// 非 PDF 字节直通：接入端已完成主内容提取（或本身就是纯文本）
	return &extract.Result{
		Content:     string(in.Bytes),
		ContentType: strings.TrimSpace(in.MIME),
		FinalURL:    url,
	}, nil
}

// isPDFBytes PDF 判定：MIME 含 pdf，或 MIME 缺失时按字节头嗅探（%PDF-）。
func isPDFBytes(mime string, data []byte) bool {
	if strings.Contains(strings.ToLower(mime), "pdf") {
		return true
	}
	if strings.TrimSpace(mime) == "" && len(data) >= 5 && string(data[:5]) == "%PDF-" {
		return true
	}
	return false
}

// assemble Bundle 组装段：空文本守卫 → 切块 + marks 赋值 → embed 端口。
func (p *Pipeline) assemble(ctx context.Context, in Input, res *extract.Result) (*Bundle, error) {
	text := res.Content
	if strings.TrimSpace(text) == "" {
		return nil, &extract.Error{Status: extract.StatusNoText, Message: "未提取到文本内容（可能是扫描件或图片型 PDF）"}
	}
	chunks := ChunkText(text)
	AssignSectionPaths(chunks, res.Marks)
	for i := range chunks {
		chunks[i].Index = i
	}
	b := &Bundle{
		Text: text,
		Doc: DocMeta{
			Title:      in.Title,
			FinalURL:   res.FinalURL,
			MIME:       res.ContentType,
			CharCount:  len([]rune(text)),
			ByteSize:   int64(len(text)),
			Truncated:  res.Truncated,
			ContentSHA: sha256Hex(text),
			FetchedAt:  time.Now(),
			Meta:       in.Meta,
		},
		Sections:    sectionsFromMarks(res.Marks),
		Chunks:      chunks,
		Marks:       res.Marks,
		Diagnostics: res.Diagnostics,
	}
	if p.embedder == nil {
		return b, nil
	}
	// 向量吃纯正文（F3c 定稿规则，与宿主 embeddingInput 同源）：结构只走
	// FTS section_path 元数据层
	texts := make([]string, len(chunks))
	for i, c := range chunks {
		texts[i] = c.Text
	}
	vecs, err := p.embedder.Embed(ctx, texts)
	if err != nil {
		return nil, err
	}
	b.Doc.EmbedModel = p.embedder.Model()
	b.Vectors = vecs
	return b, nil
}

// sectionsFromMarks marks → Sections：面包屑扁平化 + 标题层级/位置。标题
// 字符范围取 [Offset, Offset+len(Title))（提取层无标题终点信息）。marks 为
// 空返回 nil（HTML 路径无 marks，不产出空切片）。
func sectionsFromMarks(marks []HeadingMark) []Section {
	if len(marks) == 0 {
		return nil
	}
	out := make([]Section, 0, len(marks))
	for _, m := range marks {
		out = append(out, Section{
			Path:     MarkBreadcrumb(m),
			Level:    m.Level,
			CharFrom: m.Offset,
			CharTo:   m.Offset + len([]rune(m.Title)),
		})
	}
	return out
}

// sha256Hex 正文 SHA-256（幂等键：重摄入变更判定）。
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
