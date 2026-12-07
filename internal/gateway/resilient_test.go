package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// flaky 前 fails 次返回 err，之后成功。
type flaky struct {
	name  string
	fails int
	err   error
	calls int
}

func (f *flaky) Name() string { return f.name }
func (f *flaky) Chat(context.Context, ChatRequest) (*ChatResponse, error) {
	f.calls++
	if f.calls <= f.fails {
		return nil, f.err
	}
	return &ChatResponse{ID: f.name}, nil
}

func noSleep(slept *[]time.Duration) func(context.Context, time.Duration) error {
	return func(_ context.Context, d time.Duration) error {
		*slept = append(*slept, d)
		return nil
	}
}

func TestResilientRetriesThenSucceeds(t *testing.T) {
	var slept []time.Duration
	b := &flaky{name: "a", fails: 2, err: &HTTPError{Backend: "a", Status: 503}}
	r := &Resilient{Backend: b, Sleep: noSleep(&slept)}
	resp, err := r.Chat(context.Background(), ChatRequest{})
	if err != nil || resp.ID != "a" || b.calls != 3 {
		t.Fatalf("应当重试两次后成功：%v，调用 %d 次", err, b.calls)
	}
	if len(slept) != 2 || slept[0] != 500*time.Millisecond || slept[1] != time.Second {
		t.Fatalf("退避应当是 0.5s、1s：%v", slept)
	}
	if r.Open() {
		t.Fatal("成功后不应熔断")
	}
}

func TestResilientNoRetryOn4xx(t *testing.T) {
	var slept []time.Duration
	b := &flaky{name: "a", fails: 5, err: &HTTPError{Backend: "a", Status: 400}}
	r := &Resilient{Backend: b, Sleep: noSleep(&slept)}
	if _, err := r.Chat(context.Background(), ChatRequest{}); err == nil || b.calls != 1 || len(slept) != 0 {
		t.Fatalf("400 不应重试：%v，调用 %d 次", err, b.calls)
	}
	// 调用方取消也不重试
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b2 := &flaky{name: "b", fails: 5, err: context.Canceled}
	r2 := &Resilient{Backend: b2, Sleep: noSleep(&slept)}
	if _, err := r2.Chat(ctx, ChatRequest{}); err == nil || b2.calls != 1 {
		t.Fatalf("取消后不应重试：%v，调用 %d 次", err, b2.calls)
	}
}

func TestResilientTripsAndFallsBack(t *testing.T) {
	var slept []time.Duration
	now := time.Unix(1000, 0)
	b := &flaky{name: "a", fails: 100, err: &HTTPError{Backend: "a", Status: 429}}
	fb := &flaky{name: "backup"}
	r := &Resilient{Backend: b, Fallback: fb, Sleep: noSleep(&slept), Now: func() time.Time { return now }}
	resp, err := r.Chat(context.Background(), ChatRequest{Model: "a-model"})
	if err != nil || resp.ID != "backup" || b.calls != 4 || !r.Open() {
		t.Fatalf("重试 3 次后应熔断并转备用：%v，主后端调用 %d 次，熔断 %v", err, b.calls, r.Open())
	}
	// 熔断期间直接走备用，不再打主后端
	if resp, err := r.Chat(context.Background(), ChatRequest{}); err != nil || resp.ID != "backup" || b.calls != 4 {
		t.Fatalf("熔断期间：%v，主后端调用 %d 次", err, b.calls)
	}
	// 30 秒后半开：再试主后端
	now = now.Add(31 * time.Second)
	b.fails = 0
	if resp, err := r.Chat(context.Background(), ChatRequest{}); err != nil || resp.ID != "a" {
		t.Fatalf("冷却后应回到主后端：%v", err)
	}
	retried, tripped, diverted := r.Stats()
	if retried != 3 || tripped != 1 || diverted != 2 {
		t.Fatalf("统计：重试 %d、熔断 %d、转备用 %d", retried, tripped, diverted)
	}
}

func TestResilientOpenWithoutFallback(t *testing.T) {
	var slept []time.Duration
	b := &flaky{name: "a", fails: 100, err: &HTTPError{Backend: "a", Status: 500}}
	r := &Resilient{Backend: b, Retries: -1, Sleep: noSleep(&slept)}
	if _, err := r.Chat(context.Background(), ChatRequest{}); err == nil || b.calls != 1 {
		t.Fatalf("Retries<0 应当不重试直接熔断：%v，调用 %d 次", err, b.calls)
	}
	if _, err := r.Chat(context.Background(), ChatRequest{}); !errors.Is(err, ErrCircuitOpen) || b.calls != 1 {
		t.Fatalf("熔断中没有备用后端应当立即返回 ErrCircuitOpen：%v", err)
	}
}

// 真 HTTP：模拟服务头两次回 503（tsctl chaos llm 的效果），经 OpenAIBackend + Resilient 第三次拿到回复。
func TestResilientOverHTTP(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) <= 2 {
			http.Error(w, `{"error":"chaos"}`, http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"model":"mock","choices":[{"message":{"role":"assistant","content":"好"}}]}`))
	}))
	defer srv.Close()
	r := &Resilient{Backend: &OpenAIBackend{BackendName: "mock", BaseURL: srv.URL}, Base: time.Millisecond}
	resp, err := r.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil || resp.Text() != "好" || n.Load() != 3 {
		t.Fatalf("应当第三次成功：%v，请求 %d 次", err, n.Load())
	}
}
