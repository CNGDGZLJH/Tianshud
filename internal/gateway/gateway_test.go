package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var _ Backend = (*OpenAIBackend)(nil)

func TestOpenAIBackend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer k" {
			t.Errorf("Authorization = %q", got)
		}
		var req ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.Model != "m" {
			t.Errorf("没有填默认模型：%q", req.Model)
		}
		_, _ = w.Write([]byte(`{"id":"x","choices":[{"index":0,"finish_reason":"stop",
			"message":{"role":"assistant","content":"好"}}],
			"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11,
			"prompt_cache_hit_tokens":8,"prompt_cache_miss_tokens":2}}`))
	}))
	defer srv.Close()

	b := &OpenAIBackend{BackendName: "test", BaseURL: srv.URL + "/v1/", APIKey: "k", Model: "m"}
	resp, err := b.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "你好"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text() != "好" || resp.Usage.PromptCacheHitTokens != 8 {
		t.Fatalf("回复解析不对：%+v", resp)
	}
}

func TestOpenAIBackendHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "额度不足", http.StatusTooManyRequests)
	}))
	defer srv.Close()
	b := &OpenAIBackend{BackendName: "test", BaseURL: srv.URL}
	_, err := b.Chat(context.Background(), ChatRequest{})
	if err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("应当返回带状态码的错误，实际 %v", err)
	}
}
