package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
// 不超过 KV cache 容量的 90%。为 nil 时不检查；KVLimit 是按容量算的实现。
// inflightTokens 是这个后端正在推理的请求的预估 token 总数，est 是要放行的请求的预估 token 数。
// 后端空闲时一律放行（不调 Admit），一个比容量还大的请求也不会永远等下去。
type KVAdmission interface {
	Admit(backend string, inflightTokens, est int64) bool
}

// KVLimit 按 KV cache 容量做准入：在推理的预估 token 加上新请求不超过 Capacity×Ratio。
// vLLM 的容量看启动日志里的 GPU KV cache size（3090 上 Qwen3-8B-AWQ 是 48,752 token，docs/env.md）。
type KVLimit struct {
	Capacity int64   // KV cache 能放多少 token
	Ratio    float64 // 占用上限，<=0 时用 0.9
}

// Admit 实现 KVAdmission。
func (k KVLimit) Admit(_ string, inflightTokens, est int64) bool {
	r := k.Ratio
	if r <= 0 {
		r = 0.9
	}
	return float64(inflightTokens+est) <= r*float64(k.Capacity)
}

// PrefixMessages 是前缀指纹取拼好的上下文里前几条消息（6.6 节：前两三个段）。
// 稳定前缀布局下排在最前面的是系统提示、共享段，同一组 Agent 的请求指纹相同。
const PrefixMessages = 3

// Fingerprint 算请求的前缀指纹：前 PrefixMessages 条消息的角色和正文的 SHA-256，取前 16 个十六进制字符。
// 按拼好的消息而不是视图里段的顺序算，因为后端缓存认的是实际发出去的前缀。没有消息时返回空串。
func Fingerprint(msgs []Message) string {
	if len(msgs) == 0 {
		return ""
	}
	h := sha256.New()
	for _, m := range msgs[:min(len(msgs), PrefixMessages)] {
		h.Write([]byte(m.Role))
		h.Write([]byte{0})
		h.Write([]byte(m.Content))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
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
	Prefix    []string  // 视图里的段 ID（原始顺序），只做记录；亲和用的指纹按 Messages 算（Fingerprint）
}

// Result 是一次调用的结果。
type Result struct {
	Text     string
	ToolCall *ToolCall // 后端原生的 tool_calls 优先，没有时按文本约定解析 Text；不调用工具时为 nil
	Usage    Usage
	Backend  string
	Queued   time.Duration // 在网关里排队的时间
	Latency  time.Duration // 后端处理的时间
	Prefix   string        // 前缀指纹
	Warm     bool          // 放行时指纹在这个后端最近服务过的指纹里
	Jumped   bool          // 因为缓存亲和越过了排在前面的请求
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
	groups    map[string][]*lane // 同一个组的后端是同一个模型的几个实例，按指纹选实例
	groupOf   map[string]string  // 后端名 → 组名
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
	// AffinityWindow 是缓存亲和的优先级窗口（6.6 节）：和队头优先级相差小于它的请求才能因亲和先发。
	// 1 表示只在同优先级里亲和；<=0 关闭（E2 消融实验的「不开缓存亲和」）。
	AffinityWindow int
	// Group 不为空时，同组的后端当作同一模型的几个实例：请求发到最近服务过它指纹的实例，没有就发到最闲的。
	Group string
}

// NewWithLanes 用现成的后端建网关（测试和自定义后端用）。def 是默认后端名，maxTokens<=0 不限。
func NewWithLanes(def string, maxTokens int64, events *obs.Hub, lanes ...LaneConfig) (*Gateway, error) {
	g := &Gateway{def: def, maxTokens: maxTokens, lanes: map[string]*lane{}, groups: map[string][]*lane{},
		groupOf: map[string]string{}, events: events, agents: map[string]*Account{}}
	for _, lc := range lanes {
		name := lc.Backend.Name()
		if _, dup := g.lanes[name]; dup {
			return nil, fmt.Errorf("gateway: 后端 %s 重复", name)
		}
		l := newLane(lc.Backend, lc.MaxInflight, lc.TokensPerMin, lc.KV, lc.AffinityWindow)
		g.lanes[name] = l
		if lc.Group != "" {
			g.groups[lc.Group] = append(g.groups[lc.Group], l)
			g.groupOf[name] = lc.Group
		}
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
	raw := make(map[string]Backend, len(cfg.Backends))
	for _, b := range cfg.Backends {
		if b.Name == "" || b.BaseURL == "" {
			return nil, fmt.Errorf("gateway: 后端配置缺 name 或 base_url：%+v", b)
		}
		if err := CheckExtraBody(b.ExtraBody); err != nil {
			return nil, fmt.Errorf("gateway: 后端 %s：%w", b.Name, err)
		}
		var be Backend = &OpenAIBackend{BackendName: b.Name, BaseURL: b.BaseURL, Model: b.Model, Extra: b.ExtraBody}
		if b.APIKeyEnv != "" {
			key := os.Getenv(b.APIKeyEnv)
			if key == "" {
				be = unavailable{name: b.Name, err: fmt.Errorf("gateway: 后端 %s 需要环境变量 %s 里的密钥，但它没有设置", b.Name, b.APIKeyEnv)}
			} else {
				be.(*OpenAIBackend).APIKey = key
			}
		}
		raw[b.Name] = be
	}
	for _, b := range cfg.Backends {
		// 5.4 节：重试、熔断、转备用。备用后端用它的原始实现，不再套一层，免得互相转来转去
		r := &Resilient{Backend: raw[b.Name], Retries: b.Retries, Cooldown: time.Duration(b.BreakerS) * time.Second}
		if b.Fallback != "" {
			fb, ok := raw[b.Fallback]
			if !ok || b.Fallback == b.Name {
				return nil, fmt.Errorf("gateway: 后端 %s 的 fallback %q 不是另一个已配置的后端", b.Name, b.Fallback)
			}
			r.Fallback = fb
		}
		var be Backend = r
		lc := LaneConfig{Backend: be, MaxInflight: b.MaxInflight, TokensPerMin: b.TokensPerMin,
			AffinityWindow: b.AffinityWindow, Group: b.Group}
		if b.KVCapacityTokens > 0 {
			lc.KV = KVLimit{Capacity: b.KVCapacityTokens, Ratio: b.KVRatio}
		}
		lanes = append(lanes, lc)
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
	fp := Fingerprint(req.Messages)
	l = g.route(l, fp)
	name = l.backend.Name()
	if err := g.checkBudget(); err != nil {
		return nil, err
	}
	est := req.EstTokens
	if est <= 0 {
		est = estimateMessages(req.Messages) + int64(req.MaxTokens)
	}
	start := time.Now()
	release, info, err := l.acquire(ctx, req.Priority, est, fp)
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
		g.publish(req.Agent, name, Usage{}, queued, latency, fp, info, err)
		return nil, fmt.Errorf("gateway: 调用后端 %s: %w", name, err)
	}
	release(resp.Usage.PromptTokens + resp.Usage.CompletionTokens)
	g.charge(req.Agent, resp.Usage)
	g.publish(req.Agent, name, resp.Usage, queued, latency, fp, info, nil)
	// 后端没关掉思考模式时，思考块不进返回值和历史（#9 的兜底）
	out := &Result{Text: dropThink(resp.Text()), Usage: resp.Usage, Backend: name, Queued: queued, Latency: latency,
		Prefix: fp, Warm: info.Warm, Jumped: info.Jumped}
	if len(resp.Choices) > 0 {
		out.ToolCall = nativeToolCall(resp.Choices[0].Message)
	}
	if out.ToolCall == nil {
		out.ToolCall = ParseToolCall(out.Text)
	}
	return out, nil
}

// route 在实例组里选后端（6.6 节）：最近服务过这个指纹的实例优先（越近越好），
// 都没服务过就选排队加推理最少的；同样闲时保持原来的后端。不在组里的后端原样返回。
func (g *Gateway) route(l *lane, fp string) *lane {
	group := g.groups[g.groupOf[l.backend.Name()]]
	if len(group) < 2 {
		return l
	}
	best, bestWarm, bestLoad := l, l.warmth(fp), l.load()
	for _, c := range group {
		w, ld := c.warmth(fp), c.load()
		switch {
		case w >= 0 && (bestWarm < 0 || w < bestWarm):
		case w == bestWarm && ld < bestLoad:
		default:
			continue
		}
		best, bestWarm, bestLoad = c, w, ld
	}
	return best
}

// Stats 返回每个后端的出队统计（放行数、指纹热的次数、亲和插队次数）。
func (g *Gateway) Stats() map[string]LaneStats {
	out := make(map[string]LaneStats, len(g.lanes))
	for name, l := range g.lanes {
		out[name] = l.statsSnapshot()
	}
	return out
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
func (g *Gateway) publish(agent, backend string, u Usage, queued, latency time.Duration, fp string, info grant, err error) {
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
		"prefix":        fp,
		"warm":          info.Warm,
		"jumped":        info.Jumped,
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
