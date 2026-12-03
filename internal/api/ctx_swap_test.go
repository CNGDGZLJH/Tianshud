package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tianshu/internal/acb"
	"tianshu/internal/ctxmgr"
	"tianshu/internal/obs"
	"tianshu/internal/policy"
)

// 6.9 节第 4 步走一遍 HTTP：50 KB 的工具输出只给存根，ctx_read 换入需要的几行；
// 别的 Agent 读不到（403）；tsctl ctx 用的查看视图接口能列出段和引用计数。
func TestSwapOutThroughAPI(t *testing.T) {
	s := newTestServer(t)
	for _, id := range []string{"a-1", "a-2"} {
		if err := s.ST.PutACB(&acb.ACB{ID: id, Role: "tester", State: acb.Ready, CgroupPath: "/sys/fs/cgroup/tianshu/" + id}); err != nil {
			t.Fatal(err)
		}
	}
	m := ctxmgr.NewManager()
	var audit bytes.Buffer
	s.Tools = &ToolService{Executor: &policy.Executor{}, Results: m, Audit: obs.NewToolAudit(&audit, nil)}
	s.LLM = &LLMService{Ctx: m}

	// 模拟一次 bash 的大输出（执行器由王浩的沙箱负责，这里直接走 Results）
	var b strings.Builder
	for i := 1; b.Len() < 50<<10; i++ {
		fmt.Fprintf(&b, "line %05d ok\n", i)
	}
	stub, swapped := m.PutToolResult("a-1", "bash", b.String())
	if !swapped {
		t.Fatal("50 KB 应当换出")
	}
	rec := agentReq(s, "POST", "/v1/agents/a-1/ctx", "a-1", `{"op":"map","refs":["`+stub+`"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("映射存根失败：%d %s", rec.Code, rec.Body)
	}
	full, _ := m.Get(stub)

	call := func(agent string, args map[string]any) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"name": "ctx_read", "args": args})
		return agentReq(s, "POST", "/v1/agents/"+agent+"/tool", agent, string(body))
	}
	rec = call("a-1", map[string]any{"id": full.Full, "start": 100, "end": 102})
	var res struct {
		Handle  string `json:"handle"`
		Swapped bool   `json:"swapped"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &res) != nil || res.Swapped {
		t.Fatalf("ctx_read 失败：%d %s", rec.Code, rec.Body)
	}
	if rec := agentReq(s, "POST", "/v1/agents/a-1/ctx", "a-1", `{"op":"map","refs":["`+res.Handle+`"]}`); rec.Code != http.StatusOK {
		t.Fatalf("映射 ctx_read 的结果失败：%d", rec.Code)
	}
	rec = agentReq(s, "GET", "/v1/ctx/segments/"+res.Handle, "a-1", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "101: line 00101 ok") {
		t.Fatalf("没读到第 101 行：%d %s", rec.Code, rec.Body)
	}
	// 完整段不在视图里，但它是视图里存根换出的，能直接 GET
	if rec := agentReq(s, "GET", "/v1/ctx/segments/"+full.Full, "a-1", ""); rec.Code != http.StatusOK {
		t.Fatalf("存根换出的完整段应当能读：%d", rec.Code)
	}
	// a-2 视图里没有这个存根：403，并且审计里记下 denied
	if rec := call("a-2", map[string]any{"id": full.Full}); rec.Code != http.StatusForbidden {
		t.Fatalf("a-2 读 a-1 的日志应当 403，实际 %d", rec.Code)
	}
	if rec := agentReq(s, "GET", "/v1/ctx/segments/"+full.Full, "a-2", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("a-2 直接 GET 也应当 403，实际 %d", rec.Code)
	}
	if !strings.Contains(audit.String(), "denied") {
		t.Fatalf("拒绝要进审计：%s", audit.String())
	}
	for args, code := range map[string]int{`{}`: 400, `{"id":"不存在"}`: 404} {
		var a map[string]any
		_ = json.Unmarshal([]byte(args), &a)
		if rec := call("a-1", a); rec.Code != code {
			t.Fatalf("%s 应当返回 %d，实际 %d", args, code, rec.Code)
		}
	}

	// 运维客户端（root、不带 X-Agent-Id）查看视图：段按拼 prompt 的顺序，带引用计数和存根指向
	req := httptest.NewRequest("GET", "/v1/agents/a-1/ctx", nil)
	req = req.WithContext(context.WithValue(req.Context(), peerKey{}, peer{uid: 0}))
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	var view struct {
		Version  int `json:"version"`
		Segments []struct {
			ID   string `json:"id"`
			Refs int    `json:"refs"`
			Full string `json:"full"`
		} `json:"segments"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &view) != nil || len(view.Segments) != 2 ||
		view.Segments[0].ID != stub || view.Segments[0].Full != full.Full || view.Segments[0].Refs != 1 {
		t.Fatalf("查看视图不对：%d %s", rec.Code, rec.Body)
	}
	// 别的 Agent 不能看 a-1 的视图
	if rec := agentReq(s, "GET", "/v1/agents/a-1/ctx", "a-2", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("a-2 看 a-1 的视图应当 403，实际 %d", rec.Code)
	}
	// unmap 以后存根不在视图里，ctx_read 也读不到了
	if rec := agentReq(s, "POST", "/v1/agents/a-1/ctx", "a-1", `{"op":"unmap","refs":["`+stub+`"]}`); rec.Code != http.StatusOK {
		t.Fatalf("unmap 失败：%d", rec.Code)
	}
	if rec := call("a-1", map[string]any{"id": full.Full}); rec.Code != http.StatusForbidden {
		t.Fatalf("unmap 以后应当读不到，实际 %d", rec.Code)
	}
}
