package browser

import (
	"context"
	"testing"
	"time"
)

func TestManagerEnqueueNextComplete(t *testing.T) {
	m := NewManager()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan Result, 1)
	go func() {
		res, err := m.Enqueue(ctx, "s1", "r1", "inspect", map[string]any{"tabId": 1}, time.Second, false, "read")
		if err != nil {
			t.Errorf("enqueue: %v", err)
			return
		}
		done <- res
	}()
	var cmd *Command
	for i := 0; i < 100 && cmd == nil; i++ {
		cmd = m.Next("s1")
		if cmd == nil {
			time.Sleep(time.Millisecond)
		}
	}
	if cmd == nil || cmd.Action != "inspect" || cmd.Risk != "read" {
		t.Fatalf("unexpected command: %+v", cmd)
	}
	if !m.Complete(cmd.ID, Result{ID: cmd.ID, OK: true, Data: []byte(`{"ok":1}`)}) {
		t.Fatal("complete failed")
	}
	res := <-done
	if !res.OK || string(res.Data) != `{"ok":1}` {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestManagerExpireByRequest(t *testing.T) {
	m := NewManager()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := m.Enqueue(ctx, "s1", "r1", "fill", map[string]any{}, time.Second, false, "mutate")
		done <- err
	}()
	for i := 0; i < 100; i++ {
		if cmd := m.Next("s1"); cmd != nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	m.ExpireByRequest("r1", "canceled")
	if err := <-done; err != nil {
		t.Fatalf("expected nil error with CANCELED result, got %v", err)
	}
}

func TestTabIDMemory(t *testing.T) {
	m := NewManager()
	if got := m.TabIDOf("s1"); got != 0 {
		t.Fatalf("未记录时应返回 0，got %d", got)
	}
	m.RememberTabID("s1", 42)
	if got := m.TabIDOf("s1"); got != 42 {
		t.Fatalf("expected 42, got %d", got)
	}
	m.RememberTabID("s1", 0) // 未知值不得覆盖已记 tabId
	if got := m.TabIDOf("s1"); got != 42 {
		t.Fatalf("0 不应覆盖已记值，got %d", got)
	}
	m.RememberTabID("s1", 7)
	if got := m.TabIDOf("s1"); got != 7 {
		t.Fatalf("expected 7, got %d", got)
	}
	m.RememberTabID("", 9) // 空 sessionId 忽略
	if got := m.TabIDOf("s1"); got != 7 {
		t.Fatalf("空 sessionId 不应影响其他会话，got %d", got)
	}
	if (*Manager)(nil).TabIDOf("s1") != 0 {
		t.Fatal("nil manager 应安全降级")
	}
	(*Manager)(nil).RememberTabID("s1", 5) // 不应 panic
}
