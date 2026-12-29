// 查询预处理：使用与索引侧一致的 SharedAnalyzer 生成词法 MATCH 表达式。
package document

// prepQuery 查询预处理：产出词法路的 MATCH 表达式。空结果表示无有效词项，
// 由 Search 转为 ErrInvalidInput。
func prepQuery(text string) string {
	return SharedAnalyzer().QueryExpression(text)
}
