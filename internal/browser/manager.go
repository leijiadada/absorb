package browser

// 浏览器命令队列与会话运行态。
// 桌面端工具把浏览器动作入队；侧栏轮询取走、扩展执行后回写结果。
// 本包不依赖 internal/chat 或 tool/*，避免 import 环。

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	capabilityTTL = 30 * time.Second
	defaultAction = 30 * time.Second
)

// Command 发给扩展的浏览器动作。
type Command struct {
	ID        string          `json:"id"`
	SessionID string          `json:"sessionId"`
	RequestID string          `json:"requestId"`
	Action    string          `json:"action"`
	Params    json.RawMessage `json:"params"`
	ExpiresAt int64           `json:"expiresAt"` // Unix 毫秒
	Replay    bool            `json:"replay"`
	Risk      string          `json:"risk"`
}

// Result 扩展回写结果。
type Result struct {
	ID    string          `json:"id"`
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error *ResultError    `json:"error,omitempty"`
}

// ResultError 失败结果码。
type ResultError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type entry struct {
	cmd  Command
	ch   chan Result
	once sync.Once
}

func (e *entry) deliver(r Result) {
	e.once.Do(func() { e.ch <- r })
}

// Manager 会话级命令队列。
type Manager struct {
	mu     sync.Mutex
	queues map[string][]*entry
	byID   map[string]*entry
	tabIDs map[string]int // sessionId -> 首轮上报的目标 tabId（续答/恢复轮回读）

	capsMu sync.RWMutex
	capsAt time.Time
}

// NewManager 创建空管理器。
func NewManager() *Manager {
	return &Manager{
		queues: make(map[string][]*entry),
		byID:   make(map[string]*entry),
		tabIDs: make(map[string]int),
	}
}

var (
	defaultMu       sync.RWMutex
	defaultInstance *Manager
)

// SetDefault 设置进程级默认管理器（由 main 在装配阶段调用）。
func SetDefault(m *Manager) {
	defaultMu.Lock()
	defaultInstance = m
	defaultMu.Unlock()
}

// Default 返回进程级默认管理器；未装配时返回 nil，所有方法对 nil 安全降级。
func Default() *Manager {
	defaultMu.RLock()
	defer defaultMu.RUnlock()
	return defaultInstance
}

// Enqueue 入队一个浏览器动作并等待结果。ctx 取消或 expiresAt 到期立即解阻塞。
func (m *Manager) Enqueue(ctx context.Context, sessionID, requestID, action string, params any, timeout time.Duration, replay bool, risk string) (Result, error) {
	if m == nil {
		return Result{}, errors.New("浏览器命令队列未装配")
	}
	if timeout <= 0 {
		timeout = defaultAction
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return Result{}, err
	}
	e := &entry{
		cmd: Command{
			ID:        uuid.NewString(),
			SessionID: sessionID,
			RequestID: requestID,
			Action:    action,
			Params:    raw,
			ExpiresAt: time.Now().Add(timeout).UnixMilli(),
			Replay:    replay,
			Risk:      risk,
		},
		ch: make(chan Result, 1),
	}
	m.mu.Lock()
	m.queues[sessionID] = append(m.queues[sessionID], e)
	m.byID[e.cmd.ID] = e
	m.mu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-e.ch:
		return res, nil
	case <-timer.C:
		m.remove(e)
		return Result{}, errors.New("浏览器动作超时")
	case <-ctx.Done():
		m.remove(e)
		return Result{}, ctx.Err()
	}
}

// Next 取走一个会话的队首命令。过期命令被丢弃并向等待方回 EXPIRED。
func (m *Manager) Next(sessionID string) *Command {
	if m == nil {
		return nil
	}
	now := time.Now().UnixMilli()
	m.mu.Lock()
	defer m.mu.Unlock()
	q := m.queues[sessionID]
	for len(q) > 0 {
		e := q[0]
		q = q[1:]
		if e.cmd.ExpiresAt > 0 && now > e.cmd.ExpiresAt {
			delete(m.byID, e.cmd.ID)
			e.deliver(Result{ID: e.cmd.ID, OK: false, Error: &ResultError{Code: "EXPIRED", Message: "命令已过期"}})
			continue
		}
		if len(q) == 0 {
			delete(m.queues, sessionID)
		} else {
			m.queues[sessionID] = q
		}
		c := e.cmd
		return &c
	}
	delete(m.queues, sessionID)
	return nil
}

// Complete 回写命令结果。
func (m *Manager) Complete(id string, res Result) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	e := m.byID[id]
	if e != nil {
		delete(m.byID, id)
	}
	m.mu.Unlock()
	if e == nil {
		return false
	}
	e.deliver(res)
	return true
}

// ExpireByRequest 中断指定 run 关联的全部命令（取消/模型异常时调用）。
func (m *Manager) ExpireByRequest(requestID, reason string) {
	if m == nil {
		return
	}
	if reason == "" {
		reason = "run 已结束"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// 已取走但尚未回写的命令也要能中断。
	for id, e := range m.byID {
		if e.cmd.RequestID == requestID {
			delete(m.byID, id)
			e.deliver(Result{ID: id, OK: false, Error: &ResultError{Code: "CANCELED", Message: reason}})
		}
	}
	for sid, q := range m.queues {
		kept := q[:0]
		for _, e := range q {
			if e.cmd.RequestID == requestID {
				// 已在 byID 循环里 deliver 并移除；这里只从队列剔除。
				continue
			}
			kept = append(kept, e)
		}
		if len(kept) == 0 {
			delete(m.queues, sid)
		} else {
			m.queues[sid] = kept
		}
	}
}

// ExpireAll 清空全部命令（桌面端退出时调用）。
func (m *Manager) ExpireAll(reason string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, e := range m.byID {
		delete(m.byID, id)
		e.deliver(Result{ID: id, OK: false, Error: &ResultError{Code: "DESKTOP_EXIT", Message: reason}})
	}
	for sid := range m.queues {
		delete(m.queues, sid)
	}
}

func (m *Manager) remove(e *entry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.byID[e.cmd.ID]; ok && cur == e {
		delete(m.byID, e.cmd.ID)
	}
	if q, ok := m.queues[e.cmd.SessionID]; ok {
		kept := q[:0]
		for _, item := range q {
			if item != e {
				kept = append(kept, item)
			}
		}
		if len(kept) == 0 {
			delete(m.queues, e.cmd.SessionID)
		} else {
			m.queues[e.cmd.SessionID] = kept
		}
	}
}

// RememberTabID 记录会话首轮上报的目标 tabId；tabID<=0 视为未知，不覆盖已记值。
func (m *Manager) RememberTabID(sessionID string, tabID int) {
	if m == nil || sessionID == "" || tabID <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tabIDs[sessionID] = tabID
}

// TabIDOf 回读会话的目标 tabId；未记录（含桌面端重启后）返回 0，
// 由扩展端 NO_TAB 拦截——安全默认，用户重新提问即重新上报。
func (m *Manager) TabIDOf(sessionID string) int {
	if m == nil || sessionID == "" {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tabIDs[sessionID]
}

// RegisterCapabilities 记录扩展上报的浏览器能力。
func (m *Manager) RegisterCapabilities() {
	if m == nil {
		return
	}
	m.capsMu.Lock()
	m.capsAt = time.Now()
	m.capsMu.Unlock()
}

// CapabilitiesFresh 判断扩展能力是否在有效期内上报。
func (m *Manager) CapabilitiesFresh() bool {
	if m == nil {
		return false
	}
	m.capsMu.RLock()
	defer m.capsMu.RUnlock()
	return !m.capsAt.IsZero() && time.Since(m.capsAt) < capabilityTTL
}

type replayKey struct{}

// WithReplayGuard 标记当前 run 为悬挂工具恢复轮（只回放只读动作）。
func WithReplayGuard(ctx context.Context, enabled bool) context.Context {
	return context.WithValue(ctx, replayKey{}, enabled)
}

// IsReplay 报告当前 run 是否为恢复轮。
func IsReplay(ctx context.Context) bool {
	v, _ := ctx.Value(replayKey{}).(bool)
	return v
}

type State struct {
	SessionID string
	TabID     int
	URL       string
	Manager   *Manager
}

type stateKey struct{}

// WithState 注入浏览器工具运行态。
func WithState(ctx context.Context, st State) context.Context {
	return context.WithValue(ctx, stateKey{}, st)
}

// StateFromContext 读取浏览器工具运行态。
func StateFromContext(ctx context.Context) (State, bool) {
	st, ok := ctx.Value(stateKey{}).(State)
	return st, ok
}
