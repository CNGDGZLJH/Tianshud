package gateway

import (
	"encoding/json"
	"strings"
)

// ToolCall 是从模型回复里解析出的一次工具调用。
type ToolCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// ParseToolCall 按约定从回复正文里解析工具调用（docs/api.md 的 POST /v1/agents/{id}/llm）：
// 整个回复（去掉首尾空白，可以包在 ```json 代码块里）是一个 JSON 对象、并且有非空字符串字段 "tool" 时，
// 视为工具调用 {"tool": 名字, "args": {参数}}；其余一律是普通文本，返回 nil。
// 模拟服务和不支持原生 function calling 的后端都按这个格式回复。
func ParseToolCall(text string) *ToolCall {
	s := strings.TrimSpace(text)
	if rest, ok := strings.CutPrefix(s, "```"); ok {
		rest = strings.TrimPrefix(rest, "json")
		if body, ok := strings.CutSuffix(strings.TrimSpace(rest), "```"); ok {
			s = strings.TrimSpace(body)
		}
	}
	if !strings.HasPrefix(s, "{") {
		return nil
	}
	var raw struct {
		Tool *string        `json:"tool"`
		Args map[string]any `json:"args"`
	}
	if err := json.Unmarshal([]byte(s), &raw); err != nil || raw.Tool == nil || *raw.Tool == "" {
		return nil
	}
	if raw.Args == nil {
		raw.Args = map[string]any{}
	}
	return &ToolCall{Name: *raw.Tool, Args: raw.Args}
}

// ToolPrompt 是附在 messages 最后的一条系统消息，告诉模型有哪些工具、怎么调用。
// 放在最后而不是最前，免得每个 Agent 的工具清单不同把共享前缀打断（6.4 节）。tools 为空时返回空串。
func ToolPrompt(tools []string) string {
	if len(tools) == 0 {
		return ""
	}
	return "可用的工具：" + strings.Join(tools, "、") +
		"。需要调用工具时，只回复一个 JSON 对象，不要写别的：{\"tool\": \"工具名\", \"args\": {参数}}；" +
		"不需要调用工具时，直接回复正文。"
}
