package knowledge

import (
	"absorb-agent/internal/store/storage"
)

// 知识事件种类（SSE type 字段值，由桥接层透出给前端刷新知识列表）。
const (
	EventCreated = "knowledge.created"
	EventUpdated = "knowledge.updated"
	EventDeleted = "knowledge.deleted"
)

// KnowledgeEvent 知识变更事件：Service 在成功写入后向 onChange 出口发出的极薄通知。
// Item 为变更后的条目快照（deleted 为删除前快照）。
type KnowledgeEvent struct {
	Kind string                 `json:"type"`
	Item *storage.KnowledgeItem `json:"item"`
}

// SetOnChange 替换变更事件出口（nil 清空全部订阅，兼容单订阅用法与单测）。
func (s *Service) SetOnChange(fn func(KnowledgeEvent)) {
	s.onChangeMu.Lock()
	defer s.onChangeMu.Unlock()
	if fn == nil {
		s.onChanges = nil
		return
	}
	s.onChanges = []func(KnowledgeEvent){fn}
}

// AddOnChange 追加一个变更事件订阅者（供扩展 HTTP SSE 与桌面端 Wails 共同订阅）。
// 回调在业务请求 goroutine 上同步执行，实现方须自行保证非阻塞。
func (s *Service) AddOnChange(fn func(KnowledgeEvent)) {
	if fn == nil {
		return
	}
	s.onChangeMu.Lock()
	defer s.onChangeMu.Unlock()
	s.onChanges = append(s.onChanges, fn)
}

// emit 向全部订阅者投递变更事件（拷贝切片后在锁外触发，避免回调重入死锁）。
func (s *Service) emit(ev KnowledgeEvent) {
	s.onChangeMu.RLock()
	subs := make([]func(KnowledgeEvent), len(s.onChanges))
	copy(subs, s.onChanges)
	s.onChangeMu.RUnlock()
	for _, fn := range subs {
		fn(ev)
	}
}
