package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"trpc.group/trpc-go/trpc-agent-go/session"
)

// 文档聚合（M2.5）：Document 按 URL 锚定原始资料，knowledge_sources.source_document_id
// 回链；documents 表承担文档身份锚点与正文提取存储（document_contents / chunks）。
// 原M2.5「阅读摘要（层次A）」保存链路已下线：AI 单轮回答由对话历史承载，
// 文档级概览如需落地应基于正文重新生成，而非保存任意一次问答。

// ErrOriginSession 来源会话不存在或不可访问（create 校验）。
// HTTP 层映射 400 并给固定中文提示。
var ErrOriginSession = fmt.Errorf("%w: origin session unavailable", ErrValidation)

// checkOriginSession L1 来源校验：origin sessionId 必须在存储中真实存在。
// 空会话 ID 视为缺依据（历史快照可能缺失），同样拒绝；查询性"不存在"
// （sql.ErrNoRows / 空 key）映射 ErrOriginSession，其余错误原样上抛（500），
// 不把存储故障伪装成用户输入问题。
func (s *Service) checkOriginSession(ctx context.Context, app, user, sessionID string) error {
	if sessionID == "" {
		return ErrOriginSession
	}
	sess, err := s.st.GetSession(ctx, session.Key{AppName: app, UserID: user, SessionID: sessionID})
	if err == nil && sess != nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrOriginSession
	}
	if err != nil {
		return err
	}
	return ErrOriginSession
}
