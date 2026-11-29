package browser

// 浏览器操作工具：通过 internal/browser 命令队列把动作发给扩展执行。
// 模型只提供字段内容，不直接给 CSS selector；selector 由站点配方在扩展侧固化。
// 方向约定：agent 只负责读表单与填表，发布/提交按钮由用户在网页上亲手点击，
// 工具集里不存在任何发布类动作（扩展端对 submitSelector 另有禁触护栏）。

import (
	"context"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/tool"
	"trpc.group/trpc-go/trpc-agent-go/tool/function"

	browserctl "absorb-agent/internal/browser"
)

const (
	inspectTimeout = 20 * time.Second
	actionTimeout  = 30 * time.Second
)

type output struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
	Content string `json:"content,omitempty"`
}

type inspectInput struct {
	Site string `json:"site,omitempty" jsonschema:"description=站点配方 id，例如 reddit-text-post"`
}

type fillInput struct {
	Fields     []field `json:"fields" jsonschema:"description=按规则字段 key 填充的内容"`
	SnapshotID string  `json:"snapshotId,omitempty"`
}

type field struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// NewTools 注册浏览器工具；未启用时返回空切片。
func NewTools(mgr *browserctl.Manager, enabled bool) []tool.Tool {
	if !enabled {
		return nil
	}
	return []tool.Tool{newInspect(mgr), newFill(mgr)}
}

func newInspect(mgr *browserctl.Manager) tool.CallableTool {
	fn := func(ctx context.Context, in inspectInput) (output, error) {
		return call(ctx, mgr, "inspect", map[string]any{"site": in.Site}, "read", inspectTimeout)
	}
	return function.NewFunctionTool(fn,
		function.WithName("browser_inspect_form"),
		function.WithDescription("读取当前页面匹配的表单规则与字段摘要。需要代填时先调用本工具；不返回整页 HTML。用户点击发布后，也可用本工具只读确认发布结果（如 URL 变为 /comments/）。"),
	)
}

func newFill(mgr *browserctl.Manager) tool.CallableTool {
	fn := func(ctx context.Context, in fillInput) (output, error) {
		return call(ctx, mgr, "fill", map[string]any{
			"fields":     in.Fields,
			"snapshotId": in.SnapshotID,
		}, "mutate", actionTimeout)
	}
	return function.NewFunctionTool(fn,
		function.WithName("browser_fill_form"),
		function.WithDescription("按已匹配规则批量填入字段。fields 用规则里的 key（如 subreddit/title/content/flair）。只填不提交：填完后告知用户在网页上核对并自行点击发布/提交，不存在代点发布的能力。"),
	)
}

func call(ctx context.Context, mgr *browserctl.Manager, action string, params map[string]any, risk string, timeout time.Duration) (output, error) {
	st, ok := browserctl.StateFromContext(ctx)
	if !ok || st.Manager == nil {
		return output{Success: false, Message: "浏览器会话状态不可用"}, nil
	}
	if browserctl.IsReplay(ctx) && risk != "read" {
		return output{Success: false, Message: "恢复轮已跳过写操作，请重新发起"}, nil
	}
	if !st.Manager.CapabilitiesFresh() {
		return output{Success: false, Message: "扩展未就绪：请确认侧栏已打开且扩展支持浏览器操作"}, nil
	}
	if params == nil {
		params = map[string]any{}
	}
	params["tabId"] = st.TabID
	res, err := mgr.Enqueue(ctx, st.SessionID, st.SessionID, action, params, timeout, browserctl.IsReplay(ctx), risk)
	if err != nil {
		return output{Success: false, Message: err.Error()}, nil
	}
	if !res.OK {
		msg := "浏览器动作失败"
		if res.Error != nil {
			msg = res.Error.Code + ": " + res.Error.Message
		}
		return output{Success: false, Message: msg}, nil
	}
	return output{Success: true, Content: string(res.Data)}, nil
}
