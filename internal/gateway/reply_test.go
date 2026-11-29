package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseToolCall(t *testing.T) {
	for _, tc := range []struct {
		text, name string
		nargs      int
	}{
		{`{"tool": "read_file", "args": {"path": "README.md"}}`, "read_file", 1},
		{"  ```json\n{\"tool\":\"bash\",\"args\":{\"cmd\":\"ls\",\"timeout\":5}}\n```  ", "bash", 2},
		{`{"tool":"run_tests"}`, "run_tests", 0},
		{"好的，任务完成。", "", 0},
		{`{"answer": 42}`, "", 0},
		{`{"tool": ""}`, "", 0},
		{`{"tool": "x"`, "", 0},
		{`先读文件：{"tool":"read_file"}`, "", 0},
	} {
		got := ParseToolCall(tc.text)
		if tc.name == "" {
			if got != nil {
				t.Errorf("%q 不应解析成工具调用：%+v", tc.text, got)
			}
			continue
		}
		if got == nil || got.Name != tc.name || len(got.Args) != tc.nargs || got.Args == nil {
			t.Errorf("%q 解析成 %+v，应为 %s（%d 个参数）", tc.text, got, tc.name, tc.nargs)
		}
	}
}

func TestToolPrompt(t *testing.T) {
	if ToolPrompt(nil) != "" {
		t.Fatal("没有工具时不加提示")
	}
	if p := ToolPrompt([]string{"bash", "read_file"}); p == "" {
		t.Fatal("有工具时应当有提示")
	}
}

// 后端返回原生 tool_calls（vLLM 开了工具调用解析、DeepSeek）时直接用；请求里带 OpenAI 格式的 tools。
func TestNativeToolCalls(t *testing.T) {
	var got ChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":null,
			"tool_calls":[{"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"path\": \"README.md\"}"}}]}}],
			"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13}}`))
	}))
	defer srv.Close()
	g, err := NewWithLanes("v", 0, nil, LaneConfig{Backend: &OpenAIBackend{BackendName: "v", BaseURL: srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := g.Call(context.Background(), Request{Messages: msg("读 README"), Tools: []string{"read_file", "bash"}})
	if err != nil {
		t.Fatal(err)
	}
	if r.ToolCall == nil || r.ToolCall.Name != "read_file" || r.ToolCall.Args["path"] != "README.md" || r.Text != "" {
		t.Fatalf("原生工具调用解析不对：%+v", r)
	}
	if len(got.Tools) != 2 || got.Tools[0].Type != "function" || got.Tools[1].Function.Name != "bash" ||
		got.Tools[0].Function.Parameters["type"] != "object" {
		t.Fatalf("请求里的 tools 不对：%+v", got.Tools)
	}
	if h := r.ToolCall.History(); h != `{"args":{"path":"README.md"},"tool":"read_file"}` {
		t.Fatalf("存进视图的正文不对：%s", h)
	}
	// 没有原生 tool_calls 时，按文本约定解析
	if tc := nativeToolCall(Message{Content: "x"}); tc != nil {
		t.Fatal("没有 tool_calls 时应当返回 nil")
	}
	// arguments 不是合法 JSON 时参数为空，不报错
	bad := Message{ToolCalls: make([]NativeToolCall, 1)}
	bad.ToolCalls[0].Function.Name, bad.ToolCalls[0].Function.Arguments = "bash", "{坏"
	if tc := nativeToolCall(bad); tc == nil || tc.Name != "bash" || len(tc.Args) != 0 {
		t.Fatalf("坏参数的处理不对：%+v", tc)
	}
}
