// 查询预处理（design §7.1 ①）：检索词规范化与词表扩展。
// 当前实现为分析器 OR 表达式——与索引侧共用同一 TextAnalyzer，分词不一致
// 即检索失效；同义词扩展词表在此接缝接入。
package document

// prepQuery 查询预处理：产出词法路的 MATCH 表达式。空结果表示无有效词项，
// 由 Search 转为 ErrInvalidInput。
func prepQuery(text string) string {
	return SharedAnalyzer().QueryExpression(text)
}
