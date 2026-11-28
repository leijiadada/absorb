package document

import "errors"

// 哨兵错误（errors.Is 判定；端口实现错误以 %w 包装并附来源标签）。
var (
	ErrNoFetcher         = errors.New("document: Input.URL 触发抓取但未注入 Fetcher")
	ErrNoRetrievalSource = errors.New("document: 词法与向量数据源均未注入")
	ErrInvalidInput      = errors.New("document: 输入不合法（空文档/空查询等）")
)
