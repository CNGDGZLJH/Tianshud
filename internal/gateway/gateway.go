// Package gateway 是模型网关（规划书 4.6、6.6 节）：所有模型调用都经过这里排队，
// 按后端限流、按优先级出队、KV 准入、缓存亲和，并统计用量。
//
// 负责人：安南。
// 三个后端（模拟服务、DeepSeek、vLLM）都走 OpenAI 兼容协议（OpenAIBackend）。
// 第 1 周（第 4 章第 5 步）：按后端限流（并发数、每分钟 token 数的令牌桶）、
// 按 Agent 优先级出队、用量记账和全局 token 上限，见 router.go、lane.go。
// 第 3 周（6.6 节）：KV 准入（KVLimit）和缓存亲和（lane.pickLocked 按前缀指纹出队，Gateway.route 按指纹选实例）。
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Message 是一条对话消息，格式和 OpenAI 的 /v1/chat/completions 一致。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// ToolCalls 是后端原生的工具调用（OpenAI 格式；vLLM 开了工具调用解析、DeepSeek 都这样返回），只出现在回复里。
	ToolCalls []NativeToolCall `json:"tool_calls,omitempty"`
}

// NativeToolCall 是 OpenAI 格式的一次工具调用，Arguments 是 JSON 字符串。
type NativeToolCall struct {
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// ToolDef 是请求里 OpenAI 格式的工具声明。
type ToolDef struct {
	Type     string `json:"type"` // 固定为 function
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description,omitempty"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}

// ChatRequest 是发给后端的请求。
type ChatRequest struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Temperature float64   `json:"temperature"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Tools       []ToolDef `json:"tools,omitempty"`
}

// Usage 是用量。prompt_cache_hit_tokens、prompt_cache_miss_tokens 的字段名和 DeepSeek API 一致。
type Usage struct {
	PromptTokens          int64 `json:"prompt_tokens"`
	CompletionTokens      int64 `json:"completion_tokens"`
	TotalTokens           int64 `json:"total_tokens"`
	PromptCacheHitTokens  int64 `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens int64 `json:"prompt_cache_miss_tokens"`
	// PromptTokensDetails 是 OpenAI 格式的缓存命中数（vLLM 用它），DeepSeek 和模拟服务用 prompt_cache_hit_tokens。
	PromptTokensDetails *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
}

// CachedTokens 返回前缀缓存命中的 token 数，两种字段写法都认。
func (u Usage) CachedTokens() int64 {
	if u.PromptCacheHitTokens == 0 && u.PromptTokensDetails != nil {
		return u.PromptTokensDetails.CachedTokens
	}
	return u.PromptCacheHitTokens
}

// ChatResponse 是后端的回复（只取我们用到的字段）。
type ChatResponse struct {
	ID      string `json:"id"`
	Choices []struct {
		Index        int     `json:"index"`
		FinishReason string  `json:"finish_reason"`
		Message      Message `json:"message"`
	} `json:"choices"`
	Usage Usage `json:"usage"`
}

// Text 返回第一个候选的正文。
func (r *ChatResponse) Text() string {
	if len(r.Choices) == 0 {
		return ""
	}
	return r.Choices[0].Message.Content
}

// Backend 是模型后端的扩展点。新增一个后端只需要实现这个接口。
type Backend interface {
	Name() string
	Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error)
}

// OpenAIBackend 调用 OpenAI 兼容的 /chat/completions 接口。
type OpenAIBackend struct {
	BackendName string         // 后端名字，例如 mock、deepseek、vllm
	BaseURL     string         // 例如 http://127.0.0.1:8900/v1
	APIKey      string         // 为空时不发 Authorization 头；不要写进配置文件，从环境变量读
	Model       string         // 请求里没写模型时用它
	Client      *http.Client   // 为空时用一个带超时的默认客户端
	Timeout     time.Duration  // 默认 10 分钟
	Extra       map[string]any // 并进请求体的后端专用参数（配置里的 extra_body），不覆盖标准字段
}

// reservedBody 是 ChatRequest 自己的字段，extra_body 不能写。
var reservedBody = map[string]bool{"model": true, "messages": true, "temperature": true, "max_tokens": true, "tools": true, "stream": true}

// CheckExtraBody 检查 extra_body 里有没有写标准字段。
func CheckExtraBody(extra map[string]any) error {
	for k := range extra {
		if reservedBody[k] {
			return fmt.Errorf("extra_body 不能写请求的标准字段 %q", k)
		}
	}
	return nil
}

// encode 把请求编成 JSON，再并进 Extra。
func (b *OpenAIBackend) encode(req ChatRequest) ([]byte, error) {
	body, err := json.Marshal(req)
	if err != nil || len(b.Extra) == 0 {
		return body, err
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	for k, v := range b.Extra {
		if reservedBody[k] {
			continue
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("extra_body.%s: %w", k, err)
		}
		m[k] = raw
	}
	return json.Marshal(m)
}

func (b *OpenAIBackend) Name() string { return b.BackendName }

// Chat 发一次请求。非 2xx 的状态码作为错误返回，带上响应正文的开头便于排查。
func (b *OpenAIBackend) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	if req.Model == "" {
		req.Model = b.Model
	}
	body, err := b.encode(req)
	if err != nil {
		return nil, fmt.Errorf("gateway: 编码请求: %w", err)
	}
	url := strings.TrimRight(b.BaseURL, "/") + "/chat/completions"
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("gateway: 构造请求: %w", err)
	}
	hreq.Header.Set("Content-Type", "application/json")
	if b.APIKey != "" {
		hreq.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	resp, err := b.client().Do(hreq)
	if err != nil {
		return nil, fmt.Errorf("gateway: 请求后端 %s: %w", b.BackendName, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("gateway: 读后端 %s 的回复: %w", b.BackendName, err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, &HTTPError{Backend: b.BackendName, Status: resp.StatusCode, Body: string(data)}
	}
	var out ChatResponse
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("gateway: 解析后端 %s 的回复: %w", b.BackendName, err)
	}
	return &out, nil
}

func (b *OpenAIBackend) client() *http.Client {
	if b.Client != nil {
		return b.Client
	}
	t := b.Timeout
	if t == 0 {
		t = 10 * time.Minute
	}
	return &http.Client{Timeout: t}
}
