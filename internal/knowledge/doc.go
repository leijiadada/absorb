package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"trpc.group/trpc-go/trpc-agent-go/session"
)

// Document 按 URL 锚定原始资料，供 knowledge_sources.source_document_id 回链。

// ErrOriginSession 来源会话不存在或不可访问（create 校验）。
// HTTP 层映射 400 并给固定中文提示。
var ErrOriginSession = fmt.Errorf("%w: origin session unavailable", ErrValidation)

// checkOriginSession 校验来源会话在存储中真实存在；不存在返回 ErrOriginSession，
// 存储故障原样上抛，不把存储错误伪装成用户输入问题。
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
