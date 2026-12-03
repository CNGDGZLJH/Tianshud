package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"tianshu/internal/acb"
	"tianshu/internal/ctxmgr"
	"tianshu/internal/gateway"
)

// 模型调用前视图超预算：先经网关摘要（6.9 节第 5 步的提示词）压到预算以内，再拼 prompt 调用。
func TestLLMCallSummarizesWhenOverBudget(t *testing.T) {
	s := newTestServer(t)
	group := "/sys/fs/cgroup/tianshu/a-1"
	if err := s.ST.PutACB(&acb.ACB{ID: "a-1", Role: "coder", State: acb.Thinking, CgroupPath: group}); err != nil {
		t.Fatal(err)
	}
	srv, got := llmFake(t, "试过改 number.py 的第 3 行，测试还挂着。", "接着改。")
	gw, err := gateway.NewWithLanes("mock", 0, nil, gateway.LaneConfig{Backend: &gateway.OpenAIBackend{BackendName: "mock", BaseURL: srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	cm := ctxmgr.NewManager()
	cm.Policy.Summarize = true
	s.LLM = &LLMService{Gateway: gw, Ctx: cm}
	if _, err := cm.Map("a-1", cm.Put(ctxmgr.System, "system", "", "你是 Coder。")); err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		h := cm.Put(ctxmgr.History, "user", "a-1", fmt.Sprintf("第 %d 步：", i)+strings.Repeat("改了又测", 60))
		if _, err := cm.Map("a-1", h); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cm.SetBudget("a-1", 1500); err != nil {
		t.Fatal(err)
	}
	if rec := llmPost(s, group, "a-1", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("调用失败：%d %s", rec.Code, rec.Body)
	}
	if len(*got) != 2 {
		t.Fatalf("应当先调一次摘要、再调一次正式请求，实际 %d 次", len(*got))
	}
	sumReq, call := (*got)[0], (*got)[1]
	if sumReq[0].Content != ctxmgr.SummaryPrompt || !strings.Contains(sumReq[1].Content, "第 0 步") {
		t.Fatalf("摘要请求不对：%+v", sumReq)
	}
	if call[0].Content != "你是 Coder。" || !strings.Contains(call[1].Content, "【之前工作的摘要】") ||
		!strings.Contains(call[1].Content, "第 3 行") {
		t.Fatalf("正式请求应当带着摘要：%+v", call[:2])
	}
	if v := cm.ViewOf("a-1"); cm.Tokens(v) > 1500 {
		t.Fatalf("压缩后应当在预算内：%d", cm.Tokens(v))
	}
}
