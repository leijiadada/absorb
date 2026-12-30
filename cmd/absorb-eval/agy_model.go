package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/model/provider"
	"trpc.group/trpc-go/trpc-agent-go/tool"
)

const (
	agyProviderName       = "agy"
	defaultAGYSubject     = "gemini-4-carbon-medium"
	defaultAGYJudge       = "gemini-4-neon-high"
	defaultAGYTimeout     = 180 * time.Second
	maxAGYPromptArgBytes  = 120 * 1024 // Linux MAX_ARG_STRLEN is 128 KiB per single argv element
	agyToolEnvelopeSchema = `{"type":"object","properties":{"action":{"type":"string","enum":["final","tool_calls"]},"content":{"type":"string"},"tool_calls":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"arguments_json":{"type":"string"}},"required":["name","arguments_json"]}}},"required":["action"]}`
)

func init() {
	provider.Register(agyProviderName, newAGYProvider)
}

// agyExecFunc abstracts running the agy CLI for unit testing.
type agyExecFunc func(ctx context.Context, dir, bin string, args []string) (stdout, stderr []byte, err error)

// agyModel adapts the local `agy -p --output-format json` CLI into a trpc-agent-go
// model.Model so both LLM-as-a-Judge and (optionally) Absorb's Subject runner can
// reuse the current agy login credentials in an isolated fresh session per call.
type agyModel struct {
	modelName string
	effort    string
	bin       string
	timeout   time.Duration
	workDir   string
	execFn    agyExecFunc
}

type agyModelOption func(*agyModel)

func withAGYEffort(effort string) agyModelOption {
	return func(m *agyModel) { m.effort = strings.TrimSpace(effort) }
}

func withAGYBin(bin string) agyModelOption {
	return func(m *agyModel) {
		if strings.TrimSpace(bin) != "" {
			m.bin = strings.TrimSpace(bin)
		}
	}
}

func withAGYTimeout(d time.Duration) agyModelOption {
	return func(m *agyModel) {
		if d > 0 {
			m.timeout = d
		}
	}
}

func withAGYExecFunc(fn agyExecFunc) agyModelOption {
	return func(m *agyModel) { m.execFn = fn }
}

func withAGYWorkDir(dir string) agyModelOption {
	return func(m *agyModel) { m.workDir = dir }
}

func newAGYModel(modelName string, opts ...agyModelOption) *agyModel {
	m := &agyModel{
		modelName: strings.TrimSpace(modelName),
		bin:       "agy",
		timeout:   defaultAGYTimeout,
		execFn:    defaultAGYExec,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

func newAGYProvider(opts *provider.Options) (model.Model, error) {
	if opts == nil {
		return nil, errors.New("agy provider options are nil")
	}
	modelName := strings.TrimSpace(opts.ModelName)
	if modelName == "" {
		modelName = defaultAGYJudge
	}
	var mOpts []agyModelOption
	if opts.ExtraFields != nil {
		if v, ok := opts.ExtraFields["effort"].(string); ok && strings.TrimSpace(v) != "" {
			mOpts = append(mOpts, withAGYEffort(v))
		}
		if v, ok := opts.ExtraFields["bin"].(string); ok && strings.TrimSpace(v) != "" {
			mOpts = append(mOpts, withAGYBin(v))
		}
		if v, ok := opts.ExtraFields["timeout_seconds"].(int); ok && v > 0 {
			mOpts = append(mOpts, withAGYTimeout(time.Duration(v)*time.Second))
		}
	}
	return newAGYModel(modelName, mOpts...), nil
}

func defaultAGYExec(ctx context.Context, dir, bin string, args []string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func (m *agyModel) Info() model.Info {
	return model.Info{Name: m.modelName}
}

func (m *agyModel) GenerateContent(ctx context.Context, req *model.Request) (<-chan *model.Response, error) {
	if req == nil {
		return nil, errors.New("agy model: request is nil")
	}
	ch := make(chan *model.Response, 1)
	go func() {
		defer close(ch)
		resp, err := m.invokeOnce(ctx, req)
		if err != nil {
			ch <- &model.Response{
				ID:        fmt.Sprintf("agy-err-%d", time.Now().UnixNano()),
				Object:    "chat.completion",
				Created:   time.Now().Unix(),
				Model:     m.modelName,
				Error:     model.ResponseErrorFromError(err, "agy_error"),
				Timestamp: time.Now(),
				Done:      true,
				IsPartial: false,
			}
			return
		}
		ch <- resp
	}()
	return ch, nil
}

type agyCLIOutput struct {
	ConversationID   string          `json:"conversation_id"`
	Status           string          `json:"status"`
	Response         string          `json:"response"`
	Error            string          `json:"error"`
	StructuredOutput json.RawMessage `json:"structured_output"`
	Usage            struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
		TotalTokens  int `json:"total_tokens"`
	} `json:"usage"`
}

type agyToolEnvelope struct {
	Action    string `json:"action"`
	Content   string `json:"content"`
	ToolCalls []struct {
		Name          string `json:"name"`
		ArgumentsJSON string `json:"arguments_json"`
	} `json:"tool_calls"`
}

func (m *agyModel) invokeOnce(ctx context.Context, req *model.Request) (*model.Response, error) {
	hasTools := len(req.Tools) > 0
	var schemaJSON string
	switch {
	case hasTools:
		schemaJSON = agyToolEnvelopeSchema
	case req.StructuredOutput != nil && req.StructuredOutput.Type == model.StructuredOutputJSONSchema && req.StructuredOutput.JSONSchema != nil:
		b, err := json.Marshal(req.StructuredOutput.JSONSchema.Schema)
		if err != nil {
			return nil, fmt.Errorf("marshal structured output schema: %w", err)
		}
		schemaJSON = string(b)
	}

	prompt, err := formatAGYPrompt(req, hasTools)
	if err != nil {
		return nil, err
	}
	if len(prompt) > maxAGYPromptArgBytes {
		return nil, fmt.Errorf("agy prompt size (%d bytes) exceeds CLI argument limit (%d bytes)", len(prompt), maxAGYPromptArgBytes)
	}

	workDir := m.workDir
	var cleanup func()
	if workDir == "" {
		tmp, err := os.MkdirTemp("", "absorb-eval-agy-*")
		if err != nil {
			return nil, fmt.Errorf("create isolated agy temp dir: %w", err)
		}
		workDir = tmp
		cleanup = func() { _ = os.RemoveAll(tmp) }
	}
	if cleanup != nil {
		defer cleanup()
	}

	args := buildAGYArgs(m.modelName, m.effort, schemaJSON, m.timeout, prompt)

	callCtx := ctx
	var cancel context.CancelFunc
	if m.timeout > 0 {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			callCtx, cancel = context.WithTimeout(ctx, m.timeout)
			defer cancel()
		}
	}

	const maxTransientRetries = 2
	var (
		stdout, stderr []byte
		execErr        error
		parsed         *agyCLIOutput
		parseErr       error
	)
	for attempt := 0; attempt <= maxTransientRetries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(attempt*2) * time.Second
			select {
			case <-callCtx.Done():
				return nil, callCtx.Err()
			case <-time.After(backoff):
			}
		}
		stdout, stderr, execErr = m.execFn(callCtx, workDir, m.bin, args)
		parsed, parseErr = parseAGYCLIOutput(stdout)
		if execErr == nil && parseErr == nil && (parsed.Status == "" || strings.EqualFold(parsed.Status, "SUCCESS")) {
			break
		}
		if attempt < maxTransientRetries && isTransientAGYError(execErr, parsed, parseErr, stderr) {
			continue
		}
		break
	}
	if execErr != nil {
		if parseErr == nil && parsed.Error != "" {
			return nil, fmt.Errorf("agy cli failed: %s", parsed.Error)
		}
		errMsg := strings.TrimSpace(string(stderr))
		if errMsg == "" {
			errMsg = strings.TrimSpace(string(stdout))
		}
		return nil, fmt.Errorf("agy cli failed (%v): %s", execErr, errMsg)
	}
	if parseErr != nil {
		return nil, fmt.Errorf("parse agy json output: %w (stderr=%q)", parseErr, strings.TrimSpace(string(stderr)))
	}
	if parsed.Status != "" && !strings.EqualFold(parsed.Status, "SUCCESS") {
		if parsed.Error != "" {
			return nil, fmt.Errorf("agy returned status=%s: %s", parsed.Status, parsed.Error)
		}
		return nil, fmt.Errorf("agy returned status=%s", parsed.Status)
	}

	var usage *model.Usage
	if parsed.Usage.TotalTokens > 0 || parsed.Usage.InputTokens > 0 || parsed.Usage.OutputTokens > 0 {
		usage = &model.Usage{
			PromptTokens:     parsed.Usage.InputTokens,
			CompletionTokens: parsed.Usage.OutputTokens,
			TotalTokens:      parsed.Usage.TotalTokens,
		}
	}

	now := time.Now()
	respID := parsed.ConversationID
	if respID == "" {
		respID = fmt.Sprintf("agy-%d", now.UnixNano())
	}

	if hasTools {
		msg, finishReason, err := decodeToolEnvelope(parsed)
		if err != nil {
			return nil, err
		}
		return &model.Response{
			ID:      respID,
			Object:  "chat.completion",
			Created: now.Unix(),
			Model:   m.modelName,
			Choices: []model.Choice{{
				Index:        0,
				Message:      msg,
				FinishReason: &finishReason,
			}},
			Usage:     usage,
			Timestamp: now,
			Done:      true,
			IsPartial: false,
		}, nil
	}

	content := extractAGYTextContent(parsed, schemaJSON != "")
	stop := "stop"
	return &model.Response{
		ID:      respID,
		Object:  "chat.completion",
		Created: now.Unix(),
		Model:   m.modelName,
		Choices: []model.Choice{{
			Index:        0,
			Message:      model.NewAssistantMessage(content),
			FinishReason: &stop,
		}},
		Usage:     usage,
		Timestamp: now,
		Done:      true,
		IsPartial: false,
	}, nil
}

func buildAGYArgs(modelName, effort, schemaJSON string, timeout time.Duration, prompt string) []string {
	args := []string{
		"--output-format", "json",
		"--disable-slash-commands",
	}
	if modelName != "" {
		args = append(args, "--model", modelName)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	if schemaJSON != "" {
		args = append(args, "--json-schema", schemaJSON)
	}
	if timeout > 0 {
		args = append(args, "--print-timeout", timeout.String())
	}
	// Attach prompt directly to -p= to prevent flag parsing ambiguity when prompt starts with '-'.
	args = append(args, "-p="+prompt)
	return args
}

func parseAGYCLIOutput(stdout []byte) (*agyCLIOutput, error) {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return nil, errors.New("empty stdout from agy")
	}
	var out agyCLIOutput
	if err := json.Unmarshal(trimmed, &out); err == nil {
		return &out, nil
	}
	// Fallback: scan lines from the end in case spinner/warning lines preceded the JSON object.
	lines := bytes.Split(trimmed, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		if err := json.Unmarshal(line, &out); err == nil {
			return &out, nil
		}
	}
	return nil, fmt.Errorf("no valid json object found in stdout: %q", truncateForLog(string(trimmed), 300))
}

func extractAGYTextContent(out *agyCLIOutput, expectStructured bool) string {
	if expectStructured && hasNonNullRawJSON(out.StructuredOutput) {
		return strings.TrimSpace(string(out.StructuredOutput))
	}
	return strings.TrimSpace(out.Response)
}

func decodeToolEnvelope(out *agyCLIOutput) (model.Message, string, error) {
	raw := bytes.TrimSpace(out.StructuredOutput)
	if !hasNonNullRawJSON(raw) {
		raw = bytes.TrimSpace([]byte(out.Response))
	}
	var env agyToolEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		// Graceful fallback: treat raw response text as final assistant content rather than aborting.
		return model.NewAssistantMessage(strings.TrimSpace(out.Response)), "stop", nil
	}
	if strings.EqualFold(strings.TrimSpace(env.Action), "tool_calls") && len(env.ToolCalls) > 0 {
		calls := make([]model.ToolCall, 0, len(env.ToolCalls))
		baseID := time.Now().UnixNano()
		for i, tc := range env.ToolCalls {
			name := strings.TrimSpace(tc.Name)
			if name == "" {
				continue
			}
			argsStr := strings.TrimSpace(tc.ArgumentsJSON)
			if argsStr == "" {
				argsStr = "{}"
			} else if !json.Valid([]byte(argsStr)) {
				wrapped, _ := json.Marshal(map[string]string{"raw": argsStr})
				argsStr = string(wrapped)
			}
			calls = append(calls, model.ToolCall{
				ID:   fmt.Sprintf("call_agy_%d_%d", baseID, i),
				Type: "function",
				Function: model.FunctionDefinitionParam{
					Name:      name,
					Arguments: []byte(argsStr),
				},
			})
		}
		if len(calls) > 0 {
			return model.Message{
				Role:      model.RoleAssistant,
				Content:   env.Content,
				ToolCalls: calls,
			}, "tool_calls", nil
		}
	}
	return model.NewAssistantMessage(env.Content), "stop", nil
}

func formatAGYPrompt(req *model.Request, hasTools bool) (string, error) {
	var b strings.Builder
	b.WriteString("You are acting purely as an LLM backend for an automated evaluation harness.\n")
	b.WriteString("CRITICAL RULES:\n")
	b.WriteString("1. Do NOT invoke any of your own CLI, file, shell, web, or MCP tools.\n")
	b.WriteString("2. Ignore your default coding-assistant persona; follow ONLY the <system> instructions and <conversation> messages below.\n")
	if hasTools {
		b.WriteString("3. When you need to call one of the harness tools listed in <available_tools>, return JSON with action=\"tool_calls\" and tool_calls=[{\"name\":\"...\",\"arguments_json\":\"{...}\"}]. Otherwise return JSON with action=\"final\" and put your complete user-facing response in \"content\".\n")
	} else {
		b.WriteString("3. Output ONLY the requested response directly with no preamble or meta-commentary.\n")
	}
	b.WriteString("\n")

	if hasTools {
		names := make([]string, 0, len(req.Tools))
		for name := range req.Tools {
			names = append(names, name)
		}
		sort.Strings(names)

		decls := make([]*tool.Declaration, 0, len(names))
		for _, name := range names {
			t := req.Tools[name]
			if t == nil {
				continue
			}
			if d := t.Declaration(); d != nil {
				decls = append(decls, d)
			}
		}
		declJSON, err := json.MarshalIndent(decls, "", "  ")
		if err != nil {
			return "", fmt.Errorf("marshal tool declarations: %w", err)
		}
		b.WriteString("<available_tools>\n")
		b.Write(declJSON)
		b.WriteString("\n</available_tools>\n\n")
	}

	b.WriteString("<conversation>\n")
	for _, msg := range req.Messages {
		text := flattenMessageText(msg)
		switch msg.Role {
		case model.RoleSystem:
			b.WriteString("<system>\n")
			b.WriteString(text)
			b.WriteString("\n</system>\n\n")
		case model.RoleUser:
			b.WriteString("<user>\n")
			b.WriteString(text)
			b.WriteString("\n</user>\n\n")
		case model.RoleAssistant:
			b.WriteString("<assistant>\n")
			if text != "" {
				b.WriteString(text)
				b.WriteString("\n")
			}
			for _, tc := range msg.ToolCalls {
				fmt.Fprintf(&b, "<tool_call id=%q name=%q>%s</tool_call>\n",
					tc.ID, tc.Function.Name, string(tc.Function.Arguments))
			}
			b.WriteString("</assistant>\n\n")
		case model.RoleTool:
			fmt.Fprintf(&b, "<tool_result id=%q name=%q>\n%s\n</tool_result>\n\n",
				msg.ToolID, msg.ToolName, text)
		default:
			fmt.Fprintf(&b, "<message role=%q>\n%s\n</message>\n\n", string(msg.Role), text)
		}
	}
	b.WriteString("</conversation>\n")
	return b.String(), nil
}

func flattenMessageText(msg model.Message) string {
	if msg.Content != "" && len(msg.ContentParts) == 0 {
		return msg.Content
	}
	var parts []string
	if msg.Content != "" {
		parts = append(parts, msg.Content)
	}
	for _, p := range msg.ContentParts {
		if p.Text != nil && *p.Text != "" {
			parts = append(parts, *p.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func hasNonNullRawJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func truncateForLog(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

func hasAGYBinary() bool {
	_, err := exec.LookPath("agy")
	return err == nil
}

// isTransientAGYError identifies sporadic shared-server / startup race errors under concurrent agy -p calls.
func isTransientAGYError(execErr error, parsed *agyCLIOutput, parseErr error, stderr []byte) bool {
	var parts []string
	if execErr != nil {
		parts = append(parts, execErr.Error())
	}
	if parsed != nil && parsed.Error != "" {
		parts = append(parts, parsed.Error)
	}
	if parseErr != nil {
		parts = append(parts, parseErr.Error())
	}
	if len(stderr) > 0 {
		parts = append(parts, string(stderr))
	}
	msg := strings.ToLower(strings.Join(parts, " "))
	for _, needle := range []string{
		"is not recognized as a known model",
		"connection refused",
		"connection reset",
		"temporary failure",
		"eof",
		"server unavailable",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}
