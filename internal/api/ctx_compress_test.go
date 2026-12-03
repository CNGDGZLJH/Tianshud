package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"tianshu/internal/acb"
	"tianshu/internal/ctxmgr"
	"tianshu/internal/obs"
)

// 改预算到超了的程度：马上按算法 6.1 压缩，返回压缩后的视图，并发出 ctx.compressed 事件。
func TestBudgetCompressesAndEmitsEvent(t *testing.T) {
	s := newTestServer(t)
	if err := s.ST.PutACB(&acb.ACB{ID: "a-1", State: acb.Ready, CgroupPath: "/sys/fs/cgroup/tianshu/a-1"}); err != nil {
		t.Fatal(err)
	}
	m := ctxmgr.NewManager()
	s.LLM = &LLMService{Ctx: m}
	s.Events = obs.NewHub()
	events, cancel := s.Events.Subscribe(8)
	defer cancel()
	for i := range 4 {
		out, _ := m.PutToolResult("a-1", "bash", strings.Repeat(string(rune('a'+i))+" ok\n", 1500)) // 约 1500 token
		if _, err := m.Map("a-1", out); err != nil {
			t.Fatal(err)
		}
	}
	rec := agentReq(s, "POST", "/v1/agents/a-1/ctx", "a-1", `{"op":"budget","budget":3000}`)
	var v struct {
		Budget int `json:"budget"`
		Tokens int `json:"tokens"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &v) != nil || v.Budget != 3000 || v.Tokens > 2100 {
		t.Fatalf("改预算后应当压到预算的 70%% 以下：%d %s", rec.Code, rec.Body)
	}
	select {
	case e := <-events:
		if e.Kind != "ctx.compressed" || e.Agent != "a-1" || e.Data["before"].(int) <= e.Data["after"].(int) {
			t.Fatalf("事件不对：%+v", e)
		}
	default:
		t.Fatal("应当发出 ctx.compressed 事件")
	}
	// 没超预算时 compress 什么也不做
	if rec := agentReq(s, "POST", "/v1/agents/a-1/ctx", "a-1", `{"op":"compress"}`); rec.Code != http.StatusOK {
		t.Fatalf("compress 失败：%d", rec.Code)
	}
	select {
	case e := <-events:
		t.Fatalf("没超预算不该再压缩：%+v", e)
	default:
	}
	for body, code := range map[string]int{`{"op":"budget"}`: 400, `{"op":"budget","budget":-1}`: 400} {
		if rec := agentReq(s, "POST", "/v1/agents/a-1/ctx", "a-1", body); rec.Code != code {
			t.Fatalf("%s 应当返回 %d，实际 %d", body, code, rec.Code)
		}
	}
}
