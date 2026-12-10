package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tianshu/internal/config"
	"tianshu/internal/obs"
)

// fakeServer 是一个 OpenAI 兼容的假后端：每次回复固定的 usage；
// gate 不为 nil 时，每个请求先从 gate 收到一个值才回复，用来卡住后端。
type fakeServer struct {
	srv      *httptest.Server
	gate     chan struct{}
	cur, max atomic.Int32
	mu       sync.Mutex
	order    []string // 按到达后端的顺序记下每个请求最后一条消息的内容
}

func newFake(t *testing.T, gated bool) *fakeServer {
	t.Helper()
	f := &fakeServer{}
	if gated {
		f.gate = make(chan struct{})
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		n := f.cur.Add(1)
		for {
			m := f.max.Load()
			if n <= m || f.max.CompareAndSwap(m, n) {
				break
			}
		}
		f.mu.Lock()
		if len(req.Messages) > 0 {
			f.order = append(f.order, req.Messages[len(req.Messages)-1].Content)
		}
		f.mu.Unlock()
		if f.gate != nil {
			<-f.gate
		}
		f.cur.Add(-1)
		_, _ = w.Write([]byte(`{"id":"x","choices":[{"index":0,"finish_reason":"stop",
			"message":{"role":"assistant","content":"好"}}],
			"usage":{"prompt_tokens":100,"completion_tokens":10,"total_tokens":110,
			"prompt_cache_hit_tokens":64,"prompt_cache_miss_tokens":36}}`))
	}))
	t.Cleanup(func() {
		if f.gate != nil {
			close(f.gate)
		}
		f.srv.Close()
	})
	return f
}

func (f *fakeServer) backend(name string) Backend {
	return &OpenAIBackend{BackendName: name, BaseURL: f.srv.URL + "/v1"}
}

func msg(s string) []Message { return []Message{{Role: "user", Content: s}} }

// waitFor 轮询到条件成立，最多 3 秒。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等不到：%s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestMaxInflight(t *testing.T) {
	f := newFake(t, true)
	g, err := NewWithLanes("b", 0, nil, LaneConfig{Backend: f.backend("b"), MaxInflight: 2})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := g.Call(context.Background(), Request{Agent: "a-1", Messages: msg(fmt.Sprint(i))}); err != nil {
				t.Error(err)
			}
		}()
	}
	waitFor(t, "两个请求进到后端、三个在排队", func() bool { return f.cur.Load() == 2 && g.Queued("b") == 3 })
	for range 5 {
		f.gate <- struct{}{}
	}
	wg.Wait()
	if m := f.max.Load(); m != 2 {
		t.Fatalf("后端同时处理的请求最多应为 2，实际 %d", m)
	}
}

func TestPriorityOrder(t *testing.T) {
	f := newFake(t, true)
	g, err := NewWithLanes("b", 0, nil, LaneConfig{Backend: f.backend("b"), MaxInflight: 1})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	call := func(content string, p int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := g.Call(context.Background(), Request{Agent: content, Priority: p, Messages: msg(content)}); err != nil {
				t.Error(err)
			}
		}()
	}
	call("占位", 0)
	waitFor(t, "第一个请求占住后端", func() bool { return f.cur.Load() == 1 })
	// 按低、中、高、中的顺序到达；出队应当是高、中、中（先到的先发）、低
	for i, c := range []struct {
		name string
		p    int
	}{{"低", 1}, {"中1", 5}, {"高", 9}, {"中2", 5}} {
		call(c.name, c.p)
		waitFor(t, "请求进队", func() bool { return g.Queued("b") == i+1 })
	}
	for range 5 {
		f.gate <- struct{}{}
	}
	wg.Wait()
	want := []string{"占位", "高", "中1", "中2", "低"}
	if fmt.Sprint(f.order) != fmt.Sprint(want) {
		t.Fatalf("出队顺序 %v，应为 %v", f.order, want)
	}
}

func TestTokenBucket(t *testing.T) {
	f := newFake(t, false)
	// 每分钟 12000 个 token，即每秒补 200 个；桶开始是满的
	g, err := NewWithLanes("b", 0, nil, LaneConfig{Backend: f.backend("b"), TokensPerMin: 12000})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// 第一个请求预扣 12000 把桶抽干；后端实际只报 110，差额退回桶里
	if _, err := g.Call(ctx, Request{Messages: msg("a"), EstTokens: 12000}); err != nil {
		t.Fatal(err)
	}
	// 退回以后桶里约有 11890，下一个预扣 11990 的请求要等约 0.5 秒
	start := time.Now()
	if _, err := g.Call(ctx, Request{Messages: msg("b"), EstTokens: 11990}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 400*time.Millisecond || d > 2*time.Second {
		t.Fatalf("令牌不够时应当等约 0.5 秒，实际等了 %v", d)
	}
}

func TestTokenBucketCancel(t *testing.T) {
	f := newFake(t, false)
	g, err := NewWithLanes("b", 0, nil, LaneConfig{Backend: f.backend("b"), TokensPerMin: 60})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Call(context.Background(), Request{Messages: msg("a"), EstTokens: 60}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := g.Call(ctx, Request{Messages: msg("b"), EstTokens: 60}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("排队时超时应当返回 DeadlineExceeded，实际 %v", err)
	}
	if n := g.Queued("b"); n != 0 {
		t.Fatalf("取消的请求应当退出队列，还剩 %d 个", n)
	}
}

func TestAccountingAndEvent(t *testing.T) {
	f := newFake(t, false)
	hub := obs.NewHub()
	events, stop := hub.Subscribe(8)
	defer stop()
	g, err := NewWithLanes("b", 0, hub, LaneConfig{Backend: f.backend("b")})
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"a-1", "a-1", "a-2"} {
		if _, err := g.Call(context.Background(), Request{Agent: agent, Messages: msg("x")}); err != nil {
			t.Fatal(err)
		}
	}
	want := Account{PromptTokens: 200, CachedTokens: 128, OutputTokens: 20, LLMCalls: 2}
	if got := g.Usage("a-1"); got != want {
		t.Fatalf("a-1 的用量 %+v，应为 %+v", got, want)
	}
	if got := g.Total(); got.LLMCalls != 3 || got.Total() != 330 {
		t.Fatalf("全局用量不对：%+v", got)
	}
	e := <-events
	if e.Kind != "llm.call" || e.Agent != "a-1" || e.Data["prompt_tokens"] != int64(100) ||
		e.Data["cached_tokens"] != int64(64) || e.Data["backend"] != "b" {
		t.Fatalf("llm.call 事件不对：%+v", e)
	}
	if _, ok := e.Data["latency_ms"]; !ok {
		t.Fatal("llm.call 事件缺 latency_ms")
	}
}

func TestGlobalTokenLimit(t *testing.T) {
	f := newFake(t, false)
	// 每次调用记 110 个 token，上限 200：前两次放行（第二次开始前只用了 110），第三次拒绝
	g, err := NewWithLanes("b", 200, nil, LaneConfig{Backend: f.backend("b")})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if _, err := g.Call(context.Background(), Request{Messages: msg("x")}); err != nil {
			t.Fatalf("第 %d 次不应被拒：%v", i+1, err)
		}
	}
	if _, err := g.Call(context.Background(), Request{Messages: msg("x")}); !errors.Is(err, ErrTokenBudget) {
		t.Fatalf("超过上限应当返回 ErrTokenBudget，实际 %v", err)
	}
	if n := len(f.order); n != 2 {
		t.Fatalf("被拒的请求不应发到后端，后端收到 %d 个", n)
	}
}

func TestBackendErrorNotCharged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "坏了", http.StatusInternalServerError)
	}))
	defer srv.Close()
	g, err := NewWithLanes("b", 0, nil, LaneConfig{Backend: &OpenAIBackend{BackendName: "b", BaseURL: srv.URL}, MaxInflight: 1})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // 第二次能发出去，说明出错时并发名额还回来了
		if _, err := g.Call(context.Background(), Request{Agent: "a-1", Messages: msg("x")}); err == nil {
			t.Fatal("后端出错应当返回错误")
		}
	}
	if u := g.Usage("a-1"); u.LLMCalls != 0 {
		t.Fatalf("失败的调用不应记账：%+v", u)
	}
}

func TestNewFromConfig(t *testing.T) {
	cfg, err := config.Load("../../configs/dev.yaml")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEEPSEEK_API_KEY", "")
	g, err := New(cfg.Gateway, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(g.Backends()) != "[deepseek mock vllm]" {
		t.Fatalf("后端列表 %v", g.Backends())
	}
	// 没有密钥时 deepseek 照样建好，调用时报出缺哪个环境变量
	_, err = g.Call(context.Background(), Request{Backend: "deepseek", Messages: msg("x")})
	if err == nil || !strings.Contains(err.Error(), "DEEPSEEK_API_KEY") {
		t.Fatalf("缺密钥时应当报出环境变量名，实际 %v", err)
	}
	if _, err := g.Call(context.Background(), Request{Backend: "没有", Messages: msg("x")}); !errors.Is(err, ErrUnknownBackend) {
		t.Fatalf("未知后端应当返回 ErrUnknownBackend，实际 %v", err)
	}
	if _, err := New(config.GatewayConfig{Default: "x"}, nil); !errors.Is(err, ErrUnknownBackend) {
		t.Fatalf("默认后端不存在时应当报错，实际 %v", err)
	}
}

func TestVLLMCachedTokens(t *testing.T) {
	var u Usage
	if err := json.Unmarshal([]byte(`{"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":6}}`), &u); err != nil {
		t.Fatal(err)
	}
	if u.CachedTokens() != 6 {
		t.Fatalf("应当认 vLLM 的 prompt_tokens_details.cached_tokens，实际 %d", u.CachedTokens())
	}
}

// #9：vLLM 后端按配置的 extra_body 发 chat_template_kwargs 关思考模式；后端仍回了思考块时，
// 返回值和工具调用解析都不带它。extra_body 写标准字段时网关不启动。
func TestExtraBodyAndThink(t *testing.T) {
	cfg, err := config.Load("../../configs/dev.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var vllm config.Backend
	for _, b := range cfg.Gateway.Backends {
		if b.Name == "vllm" {
			vllm = b
		}
	}
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = nil
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"<think>\n想一想\n</think>\n\n{\"tool\":\"grep\",\"args\":{\"pattern\":\"x\"}}"}}],"usage":{"prompt_tokens":5,"completion_tokens":3}}`))
	}))
	defer srv.Close()
	vllm.BaseURL = srv.URL + "/v1"
	g, err := New(config.GatewayConfig{Default: "vllm", Backends: []config.Backend{vllm}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := g.Call(context.Background(), Request{Messages: msg("x")})
	if err != nil {
		t.Fatal(err)
	}
	kw, _ := got["chat_template_kwargs"].(map[string]any)
	if v, ok := kw["enable_thinking"]; !ok || v != false || got["model"] != "qwen3-8b" {
		t.Fatalf("请求体没有关思考模式或丢了模型名：%v", got)
	}
	if strings.Contains(res.Text, "think") || res.ToolCall == nil || res.ToolCall.Name != "grep" {
		t.Fatalf("思考块应当去掉、工具调用照常解析：%q %+v", res.Text, res.ToolCall)
	}
	vllm.ExtraBody = map[string]any{"model": "别的"}
	if _, err := New(config.GatewayConfig{Default: "vllm", Backends: []config.Backend{vllm}}, nil); err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("extra_body 覆盖标准字段时应当报错，实际 %v", err)
	}
}

func TestDropThink(t *testing.T) {
	for in, want := range map[string]string{
		"<think>想</think>\n\n答案":  "答案",
		"答案":                      "答案",
		"<think>没写完":              "<think>没写完",
		"  <think></think>  答案  ": "答案",
	} {
		if got := dropThink(in); got != want {
			t.Errorf("dropThink(%q) = %q，想要 %q", in, got, want)
		}
	}
}

// 内置工具声明了参数（tool_schemas.json），模型不用猜参数名；其余工具仍是任意对象。
func TestToolDefsSchemas(t *testing.T) {
	defs := toolDefs([]string{"bash", "read_file", "自定义"})
	props, _ := defs[0].Function.Parameters["properties"].(map[string]any)
	if _, ok := props["cmd"]; !ok || fmt.Sprint(defs[1].Function.Parameters["required"]) != "[path]" {
		t.Fatalf("内置工具的参数声明不对：%+v", defs)
	}
	if fmt.Sprint(defs[2].Function.Parameters) != "map[type:object]" {
		t.Fatalf("未知工具应当是任意对象：%+v", defs[2].Function.Parameters)
	}
}
