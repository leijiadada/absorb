// 会话与文档归属匹配：扩展无文档身份时保持原有跨页会话行为。
export function bindingFromIdentity(identity) {
  if (!identity || !identity.instanceId) return null;
  return {
    instanceId: String(identity.instanceId),
    fileKey: String(identity.fileKey || ''),
    url: String(identity.url || ''),
    title: String(identity.title || '')
  };
}

export function evaluateSessionForDocument(session, identity) {
  const nextBinding = bindingFromIdentity(identity);
  if (!session) return { reuse: false, binding: nextBinding, reason: 'no-session' };
  const current = session.documentBinding && typeof session.documentBinding === 'object'
    ? session.documentBinding
    : null;
  if (current) {
    if (!nextBinding) return { reuse: false, binding: null, reason: 'missing-document' };
    if (current.instanceId && current.instanceId === nextBinding.instanceId) {
      return { reuse: true, binding: nextBinding, reason: 'same-instance' };
    }
    if (current.fileKey && nextBinding.fileKey && current.fileKey === nextBinding.fileKey) {
      return { reuse: true, binding: nextBinding, reason: 'same-file' };
    }
    return { reuse: false, binding: nextBinding, reason: 'other-document' };
  }
  if (!nextBinding) return { reuse: true, binding: null, reason: 'no-document' };
  const hasHistory = !!session.sessionId
    || (Array.isArray(session.messages) && session.messages.length > 0)
    || (Array.isArray(session.quotes) && session.quotes.length > 0);
  if (hasHistory) return { reuse: false, binding: nextBinding, reason: 'unowned-session' };
  return { reuse: true, binding: nextBinding, reason: 'fresh-session' };
}
