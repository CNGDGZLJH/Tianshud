package gateway

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"tianshu/internal/config"
	"tianshu/internal/obs"
)

// ErrTokenBudget 表示全局 token 上限（配置 gateway.max_tokens）已经用完，新请求一律拒绝（9.6 节、附录 A.7）。
var ErrTokenBudget = errors.New("gateway: 全局 token 上限已用完")

// ErrUnknownBackend 表示请求指定的后端没有配置。
var ErrUnknownBackend = errors.New("gateway: 没有这个后端")

// KVAdmission 是本地后端的 KV 准入（4.6 节第 3 条、6.6 节）：正在推理的请求的 token 总数
// 不超过 KV cache 容量的 90%。第 3 周实现；为 nil 时不检查。
// inflightTokens 是这个后端正在推理的请求的预估 token 总数，est 是队头请求的预估 token 数。
type KVAdmission interface {
	Admit(backend string, inflightTokens, est int64) bool
}

// Affinity 是缓存亲和出队（6.6 节）的扩展点，第 3 周实现，现在没有调用方：
// 同等优先级下优先发出和刚发出去的请求前缀指纹（Request.Prefix 的前两三个段 ID）相同的请求，
// 并发到上次服务这个指纹的后端实例上。
type Affinity interface {
	Pick(backend string, prefixes [][]string) int
}

// Request 是一次经网关的模型调用。
type Request struct {
	Agent     string    // 发起调用的 Agent，用量记到它名下
	Priority  int       // Agent 的动态优先级 p(t)（ACB.Priority），越大越先发
	Backend   string    // 为空时用默认后端
	Messages  []Message // 拼好的上下文
	MaxTokens int       // 回复的最大 token 数，0 表示由后端决定
	EstTokens int64     // 令牌桶按它预扣；0 表示按 Messages 估计
	Tools     []string  // 本轮可用的工具名，按 OpenAI 格式声明给后端
	Prefix    []string  // 前缀段 ID 序列，留给缓存亲和（第 3 周），现在不用
}

// Result 是一次调用的结果。
type Result struct {
	Text     string
	ToolCall *ToolCall // 后端原生的 tool_calls 优先，没有时按文本约定解析 Text；不调用工具时为 nil
	Usage    Usage
	Backend  string
	Queued   time.Duration // 在网关里排队的时间
	Latency  time.Duration // 后端处理的时间
}

// Account 是累计用量，字段和 ACB.Usage 里模型调用的那几项对应。
type Account struct {
	PromptTokens int64 `json:"prompt_tokens"`
	CachedTokens int64 `json:"cached_tokens"` // prompt_cache_hit_tokens
	OutputTokens int64 `json:"output_tokens"`
	LLMCalls     int   `json:"llm_calls"`
}

// Total 是计入全局上限的 token 数：输入加输出。
func (a Account) Total() int64 { return a.PromptTokens + a.OutputTokens }

func (a *Account) add(u Usage) {
	a.PromptTokens += u.PromptTokens
	a.CachedTokens += u.CachedTokens()
	a.OutputTokens += u.CompletionTokens
	a.LLMCalls++
}

// Gateway 是模型网关：每个后端一条排队通道，统一记账。并发安全。
type Gateway struct {
	def       string
	maxTokens int64
	lanes     map[string]*lane
	events    *obs.Hub

	mu     sync.Mutex
	total  Account
	agents map[string]*Account
}

// LaneConfig 描述一个后端的限流参数。
type LaneConfig struct {
	Backend      Backend
	MaxInflight  int   // 最大并发，<=0 不限
	TokensPerMin int64 // 每分钟 token 数，<=0 不限
	KV           KVAdmission
}

// NewWithLanes 用现成的后端建网关（测试和自定义后端用）。def 是默认后端名，maxTokens<=0 不限。
func NewWithLanes(def string, maxTokens int64, events *obs.Hub, lanes ...LaneConfig) (*Gateway, error) {
	g := &Gateway{def: def, maxTokens: maxTokens, lanes: map[string]*lane{}, events: events, agents: map[string]*Account{}}
	for _, lc := range lanes {
		name := lc.Backend.Name()
		if _, dup := g.lanes[name]; dup {
			return nil, fmt.Errorf("gateway: 后端 %s 重复", name)
		}
		g.lanes[name] = newLane(lc.Backend, lc.MaxInflight, lc.TokensPerMin, lc.KV)
	}
	if _, ok := g.lanes[def]; !ok {
		return nil, fmt.Errorf("%w：默认后端 %q", ErrUnknownBackend, def)
	}
	return g, nil
}

// New 按配置建网关。三个后端（mock、vllm、deepseek）都是 OpenAI 兼容协议。
// 密钥按 api_key_env 从环境变量读；变量没设时后端照样建，调用时返回错误，不影响 tianshud 启动。
func New(cfg config.GatewayConfig, events *obs.Hub) (*Gateway, error) {
	lanes := make([]LaneConfig, 0, len(cfg.Backends))
	for _, b := range cfg.Backends {
		if b.Name == "" || b.BaseURL == "" {
			return nil, fmt.Errorf("gateway: 后端配置缺 name 或 base_url：%+v", b)
		}
		var be Backend = &OpenAIBackend{BackendName: b.Name, BaseURL: b.BaseURL, Model: b.Model}
		if b.APIKeyEnv != "" {
			key := os.Getenv(b.APIKeyEnv)
			if key == "" {
				be = unavailable{name: b.Name, err: fmt.Errorf("gateway: 后端 %s 需要环境变量 %s 里的密钥，但它没有设置", b.Name, b.APIKeyEnv)}
			} else {
				be.(*OpenAIBackend).APIKey = key
			}
		}
		lanes = append(lanes, LaneConfig{Backend: be, MaxInflight: b.MaxInflight, TokensPerMin: b.TokensPerMin})
	}
	return NewWithLanes(cfg.Default, cfg.MaxTokens, events, lanes...)
}

// unavailable 是配置不全、暂时不能用的后端：每次调用都返回同一个错误。
type unavailable struct {
	name string
	err  error
}

func (u unavailable) Name() string { return u.name }
func (u unavailable) Chat(context.Context, ChatRequest) (*ChatResponse, error) {
	return nil, u.err
}

// Call 排队、发送、记账。全局上限用完时返回 ErrTokenBudget；后端出错时也算一次调用失败，不记用量。
func (g *Gateway) Call(ctx context.Context, req Request) (*Result, error) {
	name := req.Backend
	if name == "" {
		name = g.def
	}
	l, ok := g.lanes[name]
	if !ok {
		return nil, fmt.Errorf("%w：%q", ErrUnknownBackend, name)
	}
	if err := g.checkBudget(); err != nil {
		return nil, err
	}
	est := req.EstTokens
	if est <= 0 {
		est = estimateMessages(req.Messages) + int64(req.MaxTokens)
	}
	start := time.Now()
	release, err := l.acquire(ctx, req.Priority, est)
	if err != nil {
		return nil, fmt.Errorf("gateway: 在后端 %s 排队时取消: %w", name, err)
	}
	queued := time.Since(start)
	// 排队期间别的请求可能把上限用完了
	if err := g.checkBudget(); err != nil {
		release(0)
		return nil, err
	}
	sent := time.Now()
	resp, err := l.backend.Chat(ctx, ChatRequest{Messages: req.Messages, MaxTokens: req.MaxTokens, Tools: toolDefs(req.Tools)})
	latency := time.Since(sent)
	if err != nil {
		release(est)
		g.publish(req.Agent, name, Usage{}, queued, latency, err)
		return nil, fmt.Errorf("gateway: 调用后端 %s: %w", name, err)
	}
	release(resp.Usage.PromptTokens + resp.Usage.CompletionTokens)
	g.charge(req.Agent, resp.Usage)
	g.publish(req.Agent, name, resp.Usage, queued, latency, nil)
	out := &Result{Text: resp.Text(), Usage: resp.Usage, Backend: name, Queued: queued, Latency: latency}
	if len(resp.Choices) > 0 {
		out.ToolCall = nativeToolCall(resp.Choices[0].Message)
	}
	if out.ToolCall == nil {
		out.ToolCall = ParseToolCall(out.Text)
	}
	return out, nil
}

func (g *Gateway) checkBudget() error {
	if g.maxTokens <= 0 {
		return nil
	}
	g.mu.Lock()
	used := g.total.Total()
	g.mu.Unlock()
	if used >= g.maxTokens {
		return fmt.Errorf("%w（已用 %d，上限 %d）", ErrTokenBudget, used, g.maxTokens)
	}
	return nil
}

func (g *Gateway) charge(agent string, u Usage) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.total.add(u)
	a := g.agents[agent]
	if a == nil {
		a = &Account{}
		g.agents[agent] = a
	}
	a.add(u)
}

// publish 发 llm.call 事件（obs.go 约定的字段 prompt_tokens、cached_tokens、latency_ms，另加几项便于排查）。
func (g *Gateway) publish(agent, backend string, u Usage, queued, latency time.Duration, err error) {
	if g.events == nil {
		return
	}
	data := map[string]any{
		"backend":       backend,
		"prompt_tokens": u.PromptTokens,
		"cached_tokens": u.CachedTokens(),
		"output_tokens": u.CompletionTokens,
		"latency_ms":    latency.Milliseconds(),
		"queue_ms":      queued.Milliseconds(),
	}
	if err != nil {
		data["error"] = err.Error()
	}
	g.events.Publish(obs.Event{Kind: "llm.call", Agent: agent, Data: data})
}

// Usage 返回某个 Agent 的累计用量。
func (g *Gateway) Usage(agent string) Account {
	g.mu.Lock()
	defer g.mu.Unlock()
	if a := g.agents[agent]; a != nil {
		return *a
	}
	return Account{}
}

// Total 返回全局累计用量。
func (g *Gateway) Total() Account {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.total
}

// Queued 返回某个后端排队中的请求数（观测和测试用）。
func (g *Gateway) Queued(backend string) int {
	if l, ok := g.lanes[backend]; ok {
		return l.queued()
	}
	return 0
}

// Backends 返回全部后端名字，按字母序。
func (g *Gateway) Backends() []string {
	out := make([]string, 0, len(g.lanes))
	for n := range g.lanes {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// estimateMessages 粗略估计 prompt 的 token 数：中文按字，其余按 4 字符一个（和 tools/mock_llm.py、ctxmgr 一致）。
func estimateMessages(msgs []Message) int64 {
	var n float64
	for _, m := range msgs {
		for _, r := range m.Content {
			if r > 127 {
				n++
			} else {
				n += 0.25
			}
		}
	}
	if n < 1 {
		return 1
	}
	return int64(n)
}
