package gateway

import (
	_ "embed"
	"encoding/json"
	"strings"
)

// ToolCall 是从模型回复里解析出的一次工具调用。
type ToolCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// ParseToolCall 按文本约定从回复正文里解析工具调用（后端没有返回原生 tool_calls 时才用，例如模拟服务）（docs/api.md 的 POST /v1/agents/{id}/llm）：
// 回复（去掉首尾空白和开头的 <think>…</think> 思考块，可以包在 ```json 代码块里）以一个 JSON 对象开头、
// 并且有非空字符串字段 "tool" 时，视为工具调用 {"tool": 名字, "args": {参数}}；其余一律是普通文本，返回 nil。
// 真模型（Qwen3）常在一条回复里连写几个调用，只取第一个，其余的它下一轮会再要；"tool" 是 none、null 时视为不调工具。
// 模拟服务和不支持原生 function calling 的后端都按这个格式回复。
func ParseToolCall(text string) *ToolCall {
	s := strings.TrimSpace(stripThink(text))
	if rest, ok := strings.CutPrefix(s, "```"); ok {
		rest = strings.TrimPrefix(rest, "json")
		if body, _, ok := strings.Cut(rest, "```"); ok {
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
	if err := json.NewDecoder(strings.NewReader(s)).Decode(&raw); err != nil || raw.Tool == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(*raw.Tool)) {
	case "", "none", "null":
		return nil
	}
	if raw.Args == nil {
		raw.Args = map[string]any{}
	}
	return &ToolCall{Name: *raw.Tool, Args: raw.Args}
}

// stripThink 去掉推理模型写在正文开头的思考块（<think>…</think>），只留后面的正文。没有思考块时原样返回。
func stripThink(text string) string {
	if !strings.HasPrefix(strings.TrimSpace(text), "<think>") {
		return text
	}
	if _, after, ok := strings.Cut(text, "</think>"); ok {
		return after
	}
	return text
}

// dropThink 去掉开头写完整了的思考块和它后面的空白；没有思考块或思考没写完时原样返回。
func dropThink(text string) string {
	if s := stripThink(text); s != text {
		return strings.TrimSpace(s)
	}
	return text
}

// toolSchemasJSON 是内置工具参数的 JSON Schema。B0（scenarios/b0/llm.py）读同一个文件，两边声明一样。
// 12.10 真模型复验：只声明成任意对象时，Qwen3 把 bash 的参数猜成 command，工具一律返回参数无效。
//
//go:embed tool_schemas.json
var toolSchemasJSON []byte

var toolSchemas = func() map[string]map[string]any {
	var m map[string]map[string]any
	if err := json.Unmarshal(toolSchemasJSON, &m); err != nil {
		panic("gateway: tool_schemas.json: " + err.Error())
	}
	return m
}()

// toolDefs 把工具名变成 OpenAI 格式的工具声明。内置工具按 tool_schemas.json 声明参数，
// 其余的声明成任意对象；参数是否合法仍由工具调用接口（POST /v1/agents/{id}/tool）检查。
func toolDefs(tools []string) []ToolDef {
	defs := make([]ToolDef, 0, len(tools))
	for _, name := range tools {
		var d ToolDef
		d.Type = "function"
		d.Function.Name = name
		d.Function.Description = "天枢工具 " + name + "，参数见工具说明"
		d.Function.Parameters = map[string]any{"type": "object"}
		if s, ok := toolSchemas[name]; ok {
			d.Function.Parameters = s
		}
		defs = append(defs, d)
	}
	return defs
}

// nativeToolCall 取回复里第一个原生工具调用；没有时返回 nil。arguments 不是合法 JSON 对象时参数记为空。
func nativeToolCall(m Message) *ToolCall {
	if len(m.ToolCalls) == 0 || m.ToolCalls[0].Function.Name == "" {
		return nil
	}
	f := m.ToolCalls[0].Function
	args := map[string]any{}
	if strings.TrimSpace(f.Arguments) != "" {
		if err := json.Unmarshal([]byte(f.Arguments), &args); err != nil || args == nil {
			args = map[string]any{}
		}
	}
	return &ToolCall{Name: f.Name, Args: args}
}

// History 是这次回复存进视图时的正文：原生工具调用没有正文，按文本约定的格式记下来，
// 下一轮拼 prompt 时模型能看到自己调用过什么。
func (tc *ToolCall) History() string {
	b, err := json.Marshal(map[string]any{"tool": tc.Name, "args": tc.Args})
	if err != nil {
		return tc.Name
	}
	return string(b)
}

// ToolPrompt 是附在 messages 最后的一条系统消息，告诉模型有哪些工具、怎么调用。
// 放在最后而不是最前，免得每个 Agent 的工具清单不同把共享前缀打断（6.4 节）。tools 为空时返回空串。
func ToolPrompt(tools []string) string {
	if len(tools) == 0 {
		return ""
	}
	return "可用的工具：" + strings.Join(tools, "、") +
		"。需要调用工具时用函数调用；不能用函数调用时，只回复一个 JSON 对象，不要写别的：{\"tool\": \"工具名\", \"args\": {参数}}；" +
		"不需要调用工具时，直接回复正文；任务里写明了要用哪些工具时，按顺序逐个调用，一个都不要跳过；都调用过以后，不要再调用工具，直接回复正文。"
}
