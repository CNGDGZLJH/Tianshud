package gateway

import "testing"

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
