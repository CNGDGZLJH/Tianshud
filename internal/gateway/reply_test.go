package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
	// #12：去掉这句时，真模型在要求的工具都用过以后仍会原样再调一次（12.10 实验，见 docs/decisions.md）
	if !strings.Contains(ToolPrompt([]string{"grep"}), "不要再调用工具") {
		t.Fatal("工具说明里要有收尾的那句")
	}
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

func TestParseToolCallQwen3(t *testing.T) {
	// 12.03 真模型（Qwen3-8B）的回复：思考块后面连写三个调用，最后一个是 none
	reply := "<think>\n先读文件，再搜索。\n</think>\n\n" +
		"{\"tool\": \"read_file\", \"args\": {\"path\": \"repo/calc.py\"}}\n" +
		"{\"tool\": \"grep\", \"args\": {\"path\": \"repo\", \"pattern\": \"def add\"}}\n" +
		"{\"tool\": \"none\", \"args\": {\"message\": \"add 做加法\"}}"
	tc := ParseToolCall(reply)
	if tc == nil || tc.Name != "read_file" || tc.Args["path"] != "repo/calc.py" {
		t.Fatalf("应当取第一个调用 read_file，得到 %+v", tc)
	}
	for _, s := range []string{
		"{\"tool\": \"none\", \"args\": {\"message\": \"完成\"}}",
		"<think>想好了</think>\nadd 函数返回 a + b。",
		"<think>没写完的思考",
	} {
		if tc := ParseToolCall(s); tc != nil {
			t.Errorf("%q 不应当是工具调用，得到 %+v", s, tc)
		}
	}
	if tc := ParseToolCall("```json\n{\"tool\": \"list_dir\", \"args\": {}}\n```\n后面的话"); tc == nil || tc.Name != "list_dir" {
		t.Errorf("代码块后面有正文时也应当认出调用，得到 %+v", tc)
	}
}
