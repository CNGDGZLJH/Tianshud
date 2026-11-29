package gateway

import (
	"bufio"
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestRealMockLLM 起真的 tools/mock_llm.py（不模拟延迟），经网关发两次同前缀的请求：
// 第二次应当有前缀缓存命中，记账里能看到。没有 python3 时跳过。
func TestRealMockLLM(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("没有 python3，跳过对真模拟服务的测试")
	}
	cmd := exec.Command(py, "../../tools/mock_llm.py", "--port", "0", "--no-delay")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("起不了 mock_llm.py：%v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	// 第一行是「mock_llm 监听 http://127.0.0.1:<端口>/v1」
	lines := make(chan string, 1)
	go func() {
		s := bufio.NewScanner(out)
		if s.Scan() {
			lines <- s.Text()
		}
		close(lines)
	}()
	var base string
	select {
	case line := <-lines:
		_, base, _ = strings.Cut(line, "监听 ")
	case <-time.After(10 * time.Second):
		t.Fatal("mock_llm.py 10 秒内没有起来")
	}
	if !strings.HasPrefix(base, "http://") {
		t.Fatalf("没读到 mock_llm.py 的地址：%q", base)
	}

	g, err := NewWithLanes("mock", 0, nil, LaneConfig{
		Backend: &OpenAIBackend{BackendName: "mock", BaseURL: base, Model: "mock"}, MaxInflight: 4, TokensPerMin: 1e6})
	if err != nil {
		t.Fatal(err)
	}
	sys := Message{Role: "system", Content: strings.Repeat("你在天枢上运行，遵守能力表。", 40)}
	for _, q := range []string{"第一个问题", "第二个问题"} {
		r, err := g.Call(context.Background(), Request{Agent: "a-1", Messages: []Message{sys, {Role: "user", Content: q}}})
		if err != nil {
			t.Fatal(err)
		}
		if r.Text == "" || r.Usage.PromptTokens == 0 {
			t.Fatalf("回复不对：%+v", r)
		}
	}
	u := g.Usage("a-1")
	if u.LLMCalls != 2 || u.CachedTokens == 0 || u.CachedTokens >= u.PromptTokens {
		t.Fatalf("第二次调用应当有部分前缀命中：%+v", u)
	}
}
