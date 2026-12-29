package retriever

import (
	"strings"
	"testing"
)

func TestRenderPipeTableSpanLimit(t *testing.T) {
	// 恶意超大 colspan/rowspan 不得 OOM，且能迅速返回而不崩溃
	evil := `<html><body><table>
		<tr><td colspan="999999" rowspan="999999">boom</td></tr>
		<tr><td colspan="999999">still safe</td></tr>
	</table><p>正文保留</p></body></html>`
	out := ExtractPageText(evil)
	if !strings.Contains(out, "正文保留") {
		t.Fatalf("expected paragraph preserved, got: %q", out)
	}

	// 正常小表格仍应渲染为 Markdown 管道表
	normal := `<html><body><table>
		<tr><th>ColA</th><th>ColB</th></tr>
		<tr><td>1</td><td>2</td></tr>
	</table></body></html>`
	outNormal := ExtractPageText(normal)
	if !strings.Contains(outNormal, "| ColA | ColB |") || !strings.Contains(outNormal, "| 1 | 2 |") {
		t.Fatalf("expected normal pipe table, got: %q", outNormal)
	}
}
