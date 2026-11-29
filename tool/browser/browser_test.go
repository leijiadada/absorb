package browser

import (
	"context"
	"encoding/json"
	"testing"

	"trpc.group/trpc-go/trpc-agent-go/tool"

	browserctl "absorb-agent/internal/browser"
)

func TestToolsRegisteredWhenEnabled(t *testing.T) {
	tools := NewTools(browserctl.NewManager(), true)
	if len(tools) != 2 {
		t.Fatalf("expected 2 tools, got %d", len(tools))
	}
	want := []string{"browser_inspect_form", "browser_fill_form"}
	for i, tt := range tools {
		if got := tt.Declaration().Name; got != want[i] {
			t.Fatalf("tool %d: got %s, want %s", i, got, want[i])
		}
	}
	if len(NewTools(browserctl.NewManager(), false)) != 0 {
		t.Fatal("disabled should register no tools")
	}
}

func TestReplaySkipsMutatingAction(t *testing.T) {
	mgr := browserctl.NewManager()
	mgr.RegisterCapabilities()
	tools := NewTools(mgr, true)
	ctx := browserctl.WithReplayGuard(context.Background(), true)
	ctx = browserctl.WithState(ctx, browserctl.State{SessionID: "s1", TabID: 1, Manager: mgr})

	callable, ok := tools[1].(tool.CallableTool)
	if !ok {
		t.Fatal("tool is not callable")
	}
	raw, err := callable.Call(ctx, []byte(`{"fields":[{"key":"title","value":"x"}]}`))
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	b, _ := json.Marshal(raw)
	var out output
	_ = json.Unmarshal(b, &out)
	if out.Success || out.Message != "恢复轮已跳过写操作，请重新发起" {
		t.Fatalf("unexpected output: %+v", out)
	}
}
