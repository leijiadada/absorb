package askuser

// ask_user 工具：向用户提问的强制挂起点（官方 Human-in-the-Loop 模式）。
// 工具声明 LongRunning 并立即返回 pending 结果，本轮 run 由 /api/ask 侧终止
// （internal/chat/handler.go drain 拦截）；用户回答经 /api/ask/answer 以官方
// 约定的更新 JSON 作为新 user message 发起续答 run（examples/humaninloop 范式）。
// 定位边界：仅用于指代无法消解需用户定夺、或 Guided 学习开场确认已有理解两种场景。
// 一次调用可携带一批问题（questions），用户一次性作答；连环追问由续答轮再次调用承担，
// 服务端不对连环轮次记账（上限由提示词与前端循环约束）。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"trpc.group/trpc-go/trpc-agent-go/tool"
	"trpc.group/trpc-go/trpc-agent-go/tool/function"

	"absorb-agent/internal/log"
)

// 工具结果状态机：pending（等待回答）→ answered（已回答）/ skipped（用户未作答转新问题）。
const (
	StatusPending  = "pending"
	StatusAnswered = "answered"
	StatusSkipped  = "skipped"
)

// pending 语义标签：ask_user 恒为 clarify。confirm_publish 等复用同一挂起协议的工具
// 写入各自的 kind，drain 拦截、续答端点与前端卡片按形状复用（不校验工具名），
// 审计与前端渲染据此区分语义；缺省或非法值一律按 clarify 处理。
const KindClarify = "clarify"

// 单次提问的规模上限：问题数超限裁剪、候选项滤空后截断，防模型一次灌入过多内容。
const (
	maxQuestions = 4
	maxOptions   = 4
)

// QuestionInput 模型侧单题入参。required 缺省视为必答（指针区分"未声明"与
// 显式 false）；multi 声明多选题（选项可多选，答案拼接）。两者由前端逐题
// 向导卡片消费：必答题未答禁用前进，非必答可留空跳过。
// Options 收原始 JSON（json.RawMessage）：选项兼容纯字符串数组与
// {label, description} 对象数组两种形态，由 normalizeOptions 归一。
type QuestionInput struct {
	Question string          `json:"question"`
	Options  json.RawMessage `json:"options,omitempty"`
	Required *bool           `json:"required,omitempty"`
	Multi    bool            `json:"multi,omitempty"`
}

type input struct {
	Questions []QuestionInput `json:"questions"`
}

// Option 单选项：label 必填；description 可选副标题，前端渲染为选项行的灰色说明。
type Option struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// UnmarshalJSON 兼容两种选项形态：纯字符串（等价 {label}）与对象 {label, description}。
// confirm_publish 等同形状工具与历史 pending 帧仍可能下发字符串数组，解析不能因此断。
func (o *Option) UnmarshalJSON(data []byte) error {
	var label string
	if err := json.Unmarshal(data, &label); err == nil {
		o.Label = strings.TrimSpace(label)
		return nil
	}
	var raw struct {
		Label       string `json:"label"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	o.Label = strings.TrimSpace(raw.Label)
	o.Description = strings.TrimSpace(raw.Description)
	return nil
}

// Question pending 结果里的一题：id 按序编号，回答请求与更新 JSON 都靠它对齐。
type Question struct {
	ID       string   `json:"id"`
	Question string   `json:"question"`
	Options  []Option `json:"options,omitempty"`
	Required *bool    `json:"required,omitempty"`
	Multi    bool     `json:"multi,omitempty"`
}

type PendingOutput struct {
	Status    string     `json:"status"` // 恒为 pending
	TicketID  string     `json:"ticket_id"`
	Kind      string     `json:"kind,omitempty"`
	Questions []Question `json:"questions"`
}

// ErrorOutput questions 无有效内容时的普通失败结果：返回错误让模型看到原因并可重试，
// 不返回 0 问 pending——ParsePending 要求 len(questions)>0，0 问 pending 会在 drain
// 层被当普通结果放行（不弹卡不拦截），模型却误以为已提问成功。
type ErrorOutput struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

// NewAskUserTool 注册 ask_user 工具。WithLongRunning(true) 使框架把该调用标记进
// 事件 LongRunningToolIDs；pending 结果照常落库，续答由应用层编排（官方 HITL 范式）。
func NewAskUserTool() tool.CallableTool {
	fn := func(ctx context.Context, in input) (any, error) {
		qs := normalizeQuestions(in.Questions)
		if len(qs) == 0 {
			return ErrorOutput{Success: false, Message: "questions 不能为空"}, nil
		}
		out := PendingOutput{
			Status:    StatusPending,
			TicketID:  uuid.NewString(),
			Kind:      KindClarify,
			Questions: qs,
		}
		log.Infof("[Absorb] ask_user pending: ticket=%s questions=%d", out.TicketID, len(out.Questions))
		return out, nil
	}
	return function.NewFunctionTool(fn,
		function.WithName("ask_user"),
		function.WithDescription(
			"向用户提出一批问题并等待回答。仅两种场景可用："+
				"1) 用户问题的指代结合页面标题、划词与全文仍无法唯一确定（候选解读无明显主次），"+
				"需要用户定夺后再回答；2) 用户明确要求学习引导（带我理解/带我学）时，开场确认已有理解。"+
				"questions 列出本次要问的全部问题（最多 4 个，每题一句话，可附 2-4 个候选选项），"+
				"一次调用列全，不要分多次调用；用户会一次性回答全部问题，回答后若确需追问，"+
				"可在续答轮再次调用，连环不超过 2 轮。其余场景一律直接回答，不要调用。"+
				"每题可用 required（缺省必答；false 表示可跳过，未回答的题会以（未回答）记录）"+
				"与 multi（true 表示该题选项可多选）修饰；选项可带 description 副标题"+
					"（一句话说明该选项的含义/代价），帮助用户理解差异。",
		),
		function.WithLongRunning(true),
		// 输出为双形态（pending 结果 / questions 为空的失败结果），返回 any 需显式
		// 提供输出 schema——框架对 O=any 会尝试从 nil 反射类型生成 schema 并 panic
		function.WithOutputSchema(&tool.Schema{Type: "object"}),
		function.WithInputSchema(&tool.Schema{
			Type:     "object",
			Required: []string{"questions"},
			Properties: map[string]*tool.Schema{
				"questions": {
					Type:        "array",
					Description: "1-4 个问题，一次列全",
					Items: &tool.Schema{
						Type:     "object",
						Required: []string{"question"},
						Properties: map[string]*tool.Schema{
							"question": {
								Type:        "string",
								Description: "一句话问题",
							},
							"options": {
								Type: "array",
								Items: &tool.Schema{
									Type:     "object",
									Required: []string{"label"},
									Properties: map[string]*tool.Schema{
										"label":       {Type: "string", Description: "选项标题，一句话"},
										"description": {Type: "string", Description: "选项副标题（说明该选项的含义/代价），可省略"},
									},
								},
								Description: "2-4 个候选项（如候选解读），可省略，用户也可自由回答",
							},
							"required": {
								Type:        "boolean",
								Description: "缺省必答；false 表示该题可跳过",
							},
							"multi": {
								Type:        "boolean",
								Description: "true 表示该题选项可多选",
							},
						},
					},
				},
			},
		}),
	)
}

// normalizeQuestions 裁剪至 maxQuestions、滤掉空题干、按序编号 q1..qn。
func normalizeQuestions(in []QuestionInput) []Question {
	qs := make([]Question, 0, len(in))
	for _, qi := range in {
		if len(qs) >= maxQuestions {
			break
		}
		q := strings.TrimSpace(qi.Question)
		if q == "" {
			continue
		}
		qs = append(qs, Question{
			ID:       fmt.Sprintf("q%d", len(qs)+1),
			Question: q,
			Options:  normalizeOptions(qi.Options),
			Required: qi.Required,
			Multi:    qi.Multi,
		})
	}
	return qs
}

// normalizeOptions 解析选项原始 JSON：字符串数组与对象数组均可（Option 的
// UnmarshalJSON 归一）；label 滤空截断至 maxOptions。形态非法按无选项处理
// （该题退化为纯文本题，前端只渲染自由输入）。
func normalizeOptions(raw json.RawMessage) []Option {
	if len(raw) == 0 {
		return nil
	}
	var out []Option
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	trimmed := make([]Option, 0, len(out))
	for _, o := range out {
		if len(trimmed) >= maxOptions {
			break
		}
		if o.Label == "" {
			continue
		}
		trimmed = append(trimmed, o)
	}
	return trimmed
}

// ParsePending 从工具结果 content 解析 pending 提问（按形状不按工具名——
// confirm_publish 等同形状工具的结果同样命中）。非 pending、缺 ticket 或无有效
// 问题返回 nil（/api/ask drain 拦截与 /api/ask/answer 回读共用）。
func ParsePending(content string) *PendingOutput {
	var out PendingOutput
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		return nil
	}
	if out.Status != StatusPending || out.TicketID == "" || len(out.Questions) == 0 {
		return nil
	}
	return &out
}

// Answer 回答请求/更新 JSON 里的一条答案：question 文本由服务端回读补全，
// 续答轮模型无需回读历史即可见"问题-答案"对。
type Answer struct {
	QuestionID string `json:"question_id"`
	Question   string `json:"question,omitempty"`
	Answer     string `json:"answer"`
}

// BuildAnswerUpdate 把用户回答组装成官方 HITL 更新 JSON：
// 作为下一条 user message 发起新 Run，模型据此继续回答。
func BuildAnswerUpdate(ticketID string, answers []Answer) string {
	b, _ := json.Marshal(struct {
		Status   string   `json:"status"`
		TicketID string   `json:"ticket_id"`
		Answers  []Answer `json:"answers"`
	}{
		Status:   StatusAnswered,
		TicketID: ticketID,
		Answers:  answers,
	})
	return string(b)
}

// BuildSkippedUpdate 用户未回答提问、转而发起新问题时的更新 JSON：
// 显式关闭 pending 提问，避免模型把新问题误当回答。
func BuildSkippedUpdate(ticketID string) string {
	b, _ := json.Marshal(map[string]string{
		"status":    StatusSkipped,
		"ticket_id": ticketID,
	})
	return string(b)
}
