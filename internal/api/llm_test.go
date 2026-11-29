package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tianshu/internal/acb"
	"tianshu/internal/ctxmgr"
	"tianshu/internal/gateway"
)

// llmFake 是一个按顺序回复的 OpenAI 兼容假后端，记下收到的 messages。
func llmFake(t *testing.T, replies ...string) (*httptest.Server, *[][]gateway.Message) {
	t.Helper()
	var got [][]gateway.Message
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req gateway.ChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		got = append(got, req.Messages)
		resp := map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": replies[n%len(replies)]}}},
			"usage":   map[string]any{"prompt_tokens": 50, "completion_tokens": 5, "total_tokens": 55, "prompt_cache_hit_tokens": 20},
		}
		n++
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func llmPost(s *Server, group, header, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/v1/agents/a-1/llm", strings.NewReader(body))
	req.Header.Set("X-Agent-Id", header)
	req = req.WithContext(context.WithValue(req.Context(), peerKey{}, peer{pid: 1, group: group}))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestLLMCall(t *testing.T) {
	s := newTestServer(t)
	group := "/sys/fs/cgroup/tianshu/a-1"
	if err := s.ST.PutACB(&acb.ACB{ID: "a-1", Role: "coder", State: acb.Thinking, CgroupPath: group, Priority: 7}); err != nil {
		t.Fatal(err)
	}
	if rec := llmPost(s, group, "a-1", `{}`); rec.Code != http.StatusNotImplemented {
		t.Fatalf("没装网关时应当返回 501，实际 %d", rec.Code)
	}
	srv, got := llmFake(t, `{"tool": "read_file", "args": {"path": "README.md"}}`, "改好了。")
	gw, err := gateway.NewWithLanes("mock", 0, nil, gateway.LaneConfig{Backend: &gateway.OpenAIBackend{BackendName: "mock", BaseURL: srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	cm := ctxmgr.NewManager()
	s.LLM = &LLMService{Gateway: gw, Ctx: cm}

	if rec := llmPost(s, group, "a-2", `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("冒充别的 Agent 应当返回 403，实际 %d", rec.Code)
	}
	if rec := llmPost(s, group, "a-1", `{"tools":["read_file"]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("视图为空时应当返回 400，实际 %d %s", rec.Code, rec.Body)
	}

	// 先放一个系统段进视图（相当于 SDK 的 ctx.append），再带一条新消息调用
	if _, err := cm.AppendTo("a-1", cm.Put(ctxmgr.System, "system", "", "你是 Coder。")); err != nil {
		t.Fatal(err)
	}
	rec := llmPost(s, group, "a-1", `{"tools":["read_file","bash"],"messages":[{"role":"user","content":"修 bug"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("模型调用失败：%d %s", rec.Code, rec.Body)
	}
	var r1 struct {
		Text     string            `json:"text"`
		ToolCall *gateway.ToolCall `json:"tool_call"`
		Usage    gateway.Usage     `json:"usage"`
		Backend  string            `json:"backend"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &r1); err != nil {
		t.Fatal(err)
	}
	if r1.ToolCall == nil || r1.ToolCall.Name != "read_file" || r1.ToolCall.Args["path"] != "README.md" ||
		r1.Usage.PromptTokens != 50 || r1.Backend != "mock" {
		t.Fatalf("回复不对：%s", rec.Body)
	}
	sent := (*got)[0]
	if len(sent) != 3 || sent[0].Content != "你是 Coder。" || sent[1].Content != "修 bug" ||
		sent[2].Role != "system" || !strings.Contains(sent[2].Content, "read_file") {
		t.Fatalf("发给后端的 messages 不对：%+v", sent)
	}

	// 第二次调用：上一轮的回复已经作为历史进了视图；回复是正文，tool_call 为 null
	rec = llmPost(s, group, "a-1", `{}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"tool_call":null`) ||
		!strings.Contains(rec.Body.String(), "改好了") {
		t.Fatalf("第二次回复不对：%d %s", rec.Code, rec.Body)
	}
	if sent := (*got)[1]; len(sent) != 3 || sent[2].Role != "assistant" || !strings.Contains(sent[2].Content, "read_file") {
		t.Fatalf("上一轮回复应当进了视图：%+v", sent)
	}
	// 工具结果段（role=tool）发给后端时变成用户消息
	if _, err := cm.AppendTo("a-1", cm.Put(ctxmgr.ToolOut, "tool", "a-1", "README 的内容")); err != nil {
		t.Fatal(err)
	}
	if rec := llmPost(s, group, "a-1", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("第三次调用失败：%d %s", rec.Code, rec.Body)
	}
	if sent := (*got)[2]; sent[len(sent)-1].Role != "user" || !strings.Contains(sent[len(sent)-1].Content, "README 的内容") {
		t.Fatalf("工具结果应当按用户消息发：%+v", sent)
	}
	if u := gw.Usage("a-1"); u.LLMCalls != 3 || u.CachedTokens != 60 {
		t.Fatalf("网关记账不对：%+v", u)
	}
}

func TestLLMTokenBudget(t *testing.T) {
	s := newTestServer(t)
	group := "/sys/fs/cgroup/tianshu/a-1"
	if err := s.ST.PutACB(&acb.ACB{ID: "a-1", State: acb.Thinking, CgroupPath: group}); err != nil {
		t.Fatal(err)
	}
	srv, _ := llmFake(t, "好")
	gw, err := gateway.NewWithLanes("mock", 55, nil, gateway.LaneConfig{Backend: &gateway.OpenAIBackend{BackendName: "mock", BaseURL: srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	s.LLM = &LLMService{Gateway: gw, Ctx: ctxmgr.NewManager()}
	body := `{"messages":[{"role":"user","content":"你好"}]}`
	if rec := llmPost(s, group, "a-1", body); rec.Code != http.StatusOK {
		t.Fatalf("第一次应当成功：%d %s", rec.Code, rec.Body)
	}
	if rec := llmPost(s, group, "a-1", body); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("用完全局上限后应当返回 429，实际 %d %s", rec.Code, rec.Body)
	}
	if rec := llmPost(s, group, "a-1", `{"backend":"没有","messages":[]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("未知后端应当返回 400，实际 %d", rec.Code)
	}
}
