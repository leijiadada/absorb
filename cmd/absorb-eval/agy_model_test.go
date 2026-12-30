package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/model/provider"
	"trpc.group/trpc-go/trpc-agent-go/tool"
)

type stubTool struct {
	decl *tool.Declaration
}

func (s stubTool) Declaration() *tool.Declaration { return s.decl }

func TestAGYProviderRegistered(t *testing.T) {
	m, err := provider.Model("agy", "gemini-4-neon-high", provider.WithExtraFields(map[string]any{
		"effort": "medium",
	}))
	if err != nil {
		t.Fatalf("provider.Model(agy) failed: %v", err)
	}
	if m.Info().Name != "gemini-4-neon-high" {
		t.Fatalf("Info().Name = %q, want gemini-4-neon-high", m.Info().Name)
	}
}

func TestAGYModel_PlainTextJudge(t *testing.T) {
	var capturedArgs []string
	var capturedDir string
	m := newAGYModel("gemini-4-neon-high",
		withAGYEffort("low"),
		withAGYTimeout(45*time.Second),
		withAGYExecFunc(func(ctx context.Context, dir, bin string, args []string) ([]byte, []byte, error) {
			capturedDir = dir
			capturedArgs = append([]string(nil), args...)
			out := `{"conversation_id":"conv-1","status":"SUCCESS","response":"Score: 1.0","usage":{"input_tokens":100,"output_tokens":12,"total_tokens":112}}`
			return []byte(out), nil, nil
		}),
	)

	ch, err := m.GenerateContent(context.Background(), &model.Request{
		Messages: []model.Message{
			model.NewSystemMessage("You are a strict judge."),
			model.NewUserMessage("Rate this answer."),
		},
	})
	if err != nil {
		t.Fatalf("GenerateContent error: %v", err)
	}
	resp := <-ch
	if resp == nil || resp.Error != nil {
		t.Fatalf("unexpected resp: %+v", resp)
	}
	if !resp.Done || resp.IsPartial {
		t.Fatalf("expected final response, got Done=%v IsPartial=%v", resp.Done, resp.IsPartial)
	}
	if got := resp.Choices[0].Message.Content; got != "Score: 1.0" {
		t.Fatalf("content = %q, want Score: 1.0", got)
	}
	if resp.Usage == nil || resp.Usage.TotalTokens != 112 {
		t.Fatalf("unexpected usage: %+v", resp.Usage)
	}
	if capturedDir == "" {
		t.Fatalf("expected isolated temp workDir, got empty")
	}
	joined := strings.Join(capturedArgs, " ")
	for _, want := range []string{"--output-format json", "--disable-slash-commands", "--model gemini-4-neon-high", "--effort low", "--print-timeout 45s"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args %q missing %q", joined, want)
		}
	}
	if strings.Contains(joined, "--json-schema") {
		t.Fatalf("plain text call should not pass --json-schema: %q", joined)
	}
}

func TestAGYModel_StructuredOutputPreference(t *testing.T) {
	var capturedArgs []string
	m := newAGYModel("gemini-4-neon-high",
		withAGYExecFunc(func(ctx context.Context, dir, bin string, args []string) ([]byte, []byte, error) {
			capturedArgs = append([]string(nil), args...)
			out := `{"conversation_id":"conv-2","status":"SUCCESS","response":"Sure! Here is JSON:\n{\"score\":1}","structured_output":{"score":1,"reason":"accurate"}}`
			return []byte(out), nil, nil
		}),
	)

	ch, err := m.GenerateContent(context.Background(), &model.Request{
		Messages: []model.Message{model.NewUserMessage("Judge this")},
		StructuredOutput: &model.StructuredOutput{
			Type: model.StructuredOutputJSONSchema,
			JSONSchema: &model.JSONSchemaConfig{
				Name: "judge_result",
				Schema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"score":  map[string]any{"type": "number"},
						"reason": map[string]any{"type": "string"},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("GenerateContent error: %v", err)
	}
	resp := <-ch
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(resp.Choices[0].Message.Content), &parsed); err != nil {
		t.Fatalf("expected valid JSON from structured_output, got %q: %v", resp.Choices[0].Message.Content, err)
	}
	if parsed["reason"] != "accurate" {
		t.Fatalf("expected structured_output payload, got %+v", parsed)
	}
	if !strings.Contains(strings.Join(capturedArgs, " "), "--json-schema") {
		t.Fatalf("expected --json-schema in args: %v", capturedArgs)
	}
}

func TestAGYModel_SubjectToolCalls(t *testing.T) {
	m := newAGYModel("gemini-4-carbon-medium",
		withAGYExecFunc(func(ctx context.Context, dir, bin string, args []string) ([]byte, []byte, error) {
			last := args[len(args)-1]
			if !strings.Contains(last, "<available_tools>") || !strings.Contains(last, "read_page") {
				t.Errorf("prompt missing serialized tool declarations: %s", last)
			}
			out := `{"conversation_id":"conv-3","status":"SUCCESS","structured_output":{"action":"tool_calls","content":"","tool_calls":[{"name":"read_page","arguments_json":"{\"section\":\"intro\"}"}]}}`
			return []byte(out), nil, nil
		}),
	)

	ch, err := m.GenerateContent(context.Background(), &model.Request{
		Messages: []model.Message{
			model.NewSystemMessage("Follow Absorb rules."),
			model.NewUserMessage("Read the intro section."),
		},
		Tools: map[string]tool.Tool{
			"read_page": stubTool{decl: &tool.Declaration{
				Name:        "read_page",
				Description: "Read a page section",
			}},
		},
	})
	if err != nil {
		t.Fatalf("GenerateContent error: %v", err)
	}
	resp := <-ch
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}
	if !resp.IsToolCallResponse() {
		t.Fatalf("expected tool call response, got choices=%+v", resp.Choices)
	}
	tc := resp.Choices[0].Message.ToolCalls[0]
	if tc.Function.Name != "read_page" {
		t.Fatalf("tool name = %q, want read_page", tc.Function.Name)
	}
	if string(tc.Function.Arguments) != `{"section":"intro"}` {
		t.Fatalf("tool args = %q, want {\"section\":\"intro\"}", string(tc.Function.Arguments))
	}
}

func TestAGYModel_CLIErrorHandling(t *testing.T) {
	m := newAGYModel("gemini-4-neon-high",
		withAGYExecFunc(func(ctx context.Context, dir, bin string, args []string) ([]byte, []byte, error) {
			return []byte(`{"status":"ERROR","error":"quota exceeded"}`), nil, errors.New("exit status 1")
		}),
	)
	ch, err := m.GenerateContent(context.Background(), &model.Request{
		Messages: []model.Message{model.NewUserMessage("hi")},
	})
	if err != nil {
		t.Fatalf("unexpected sync error: %v", err)
	}
	resp := <-ch
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "quota exceeded") {
		t.Fatalf("expected quota exceeded error, got %+v", resp.Error)
	}
}

func TestParseAGYCLIOutput_LeadingNoise(t *testing.T) {
	raw := []byte("warning: some startup note\n{\"conversation_id\":\"c1\",\"status\":\"SUCCESS\",\"response\":\"ok\"}\n")
	out, err := parseAGYCLIOutput(raw)
	if err != nil {
		t.Fatalf("parseAGYCLIOutput failed: %v", err)
	}
	if out.Response != "ok" {
		t.Fatalf("response = %q, want ok", out.Response)
	}
}

func TestAGYModel_TransientRetry(t *testing.T) {
	attempts := 0
	m := newAGYModel("gemini-4-neon-high",
		withAGYExecFunc(func(ctx context.Context, dir, bin string, args []string) ([]byte, []byte, error) {
			attempts++
			if attempts == 1 {
				return []byte(`{"status":"ERROR","error":"model gemini-4-neon-high is not recognized as a known model"}`), nil, errors.New("exit status 1")
			}
			return []byte(`{"conversation_id":"conv-retry","status":"SUCCESS","response":"recovered"}`), nil, nil
		}),
	)
	ch, err := m.GenerateContent(context.Background(), &model.Request{
		Messages: []model.Message{model.NewUserMessage("hi")},
	})
	if err != nil {
		t.Fatalf("GenerateContent error: %v", err)
	}
	resp := <-ch
	if resp.Error != nil {
		t.Fatalf("expected retry recovery, got error: %v", resp.Error)
	}
	if attempts != 2 || resp.Choices[0].Message.Content != "recovered" {
		t.Fatalf("attempts=%d content=%q", attempts, resp.Choices[0].Message.Content)
	}
}
