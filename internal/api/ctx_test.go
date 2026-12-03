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
)

func agentReq(s *Server, method, path, agent, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Agent-Id", agent)
	req = req.WithContext(context.WithValue(req.Context(), peerKey{}, peer{pid: 1, group: "/sys/fs/cgroup/tianshu/" + agent}))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestContextEndpoints(t *testing.T) {
	s := newTestServer(t)
	for _, id := range []string{"a-1", "a-2"} {
		if err := s.ST.PutACB(&acb.ACB{ID: id, State: acb.Ready, CgroupPath: "/sys/fs/cgroup/tianshu/" + id}); err != nil {
			t.Fatal(err)
		}
	}
	if rec := agentReq(s, "POST", "/v1/ctx/segments", "a-1", `{}`); rec.Code != http.StatusNotImplemented {
		t.Fatalf("没装上下文管理器时应当返回 501，实际 %d", rec.Code)
	}
	s.LLM = &LLMService{Ctx: ctxmgr.NewManager()}

	rec := agentReq(s, "POST", "/v1/ctx/segments", "a-1", `{"role":"user","content":"修一下 bug"}`)
	var seg struct {
		ID     string `json:"id"`
		Tokens int    `json:"tokens"`
	}
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &seg) != nil || seg.ID == "" || seg.Tokens == 0 {
		t.Fatalf("新建段失败：%d %s", rec.Code, rec.Body)
	}
	// 还没映射进视图：读不到
	if rec := agentReq(s, "GET", "/v1/ctx/segments/"+seg.ID, "a-1", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("不在视图里的段应当返回 403，实际 %d", rec.Code)
	}
	rec = agentReq(s, "POST", "/v1/agents/a-1/ctx", "a-1", `{"op":"map","refs":["`+seg.ID+`"]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), seg.ID) {
		t.Fatalf("映射失败：%d %s", rec.Code, rec.Body)
	}
	rec = agentReq(s, "GET", "/v1/ctx/segments/"+seg.ID, "a-1", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "修一下 bug") || !strings.Contains(rec.Body.String(), `"kind":"history"`) {
		t.Fatalf("读段失败：%d %s", rec.Code, rec.Body)
	}
	// 别的 Agent 读不到 a-1 的私有段，也不能改 a-1 的视图
	if rec := agentReq(s, "GET", "/v1/ctx/segments/"+seg.ID, "a-2", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("别的 Agent 读私有段应当返回 403，实际 %d", rec.Code)
	}
	if rec := agentReq(s, "POST", "/v1/agents/a-1/ctx", "a-2", `{"op":"map","refs":[]}`); rec.Code != http.StatusForbidden {
		t.Fatalf("改别人的视图应当返回 403，实际 %d", rec.Code)
	}
	for body, code := range map[string]int{
		`{"op":"map","refs":["不存在"]}`: http.StatusNotFound,
		`{"op":"fork"}`:               http.StatusNotImplemented,
	} {
		if rec := agentReq(s, "POST", "/v1/agents/a-1/ctx", "a-1", body); rec.Code != code {
			t.Fatalf("%s 应当返回 %d，实际 %d", body, code, rec.Code)
		}
	}
	if rec := agentReq(s, "POST", "/v1/ctx/segments", "a-1", `{"role":"user","content":"x","kind":"乱写"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("未知 kind 应当返回 400，实际 %d", rec.Code)
	}
}

func TestBusGrantsOnlyReceivedRefs(t *testing.T) {
	s, _ := newBusServer(t)
	s.LLM = &LLMService{Ctx: ctxmgr.NewManager()}
	for _, id := range []string{"sender", "receiver", "other"} {
		if err := s.ST.PutACB(&acb.ACB{ID: id, State: acb.Ready, CgroupPath: "/sys/fs/cgroup/tianshu/" + id}); err != nil {
			t.Fatal(err)
		}
	}
	ref := s.LLM.Ctx.Put(ctxmgr.Task, "user", "sender", "plan")
	if _, err := s.LLM.Ctx.AppendTo("sender", ref); err != nil {
		t.Fatal(err)
	}
	mapBody := `{"op":"map","refs":["` + ref + `"]}`
	send := `{"from":"sender","to":"receiver","refs":["` + ref + `"]}`
	check := func(agent, method, path, body string, want int) {
		t.Helper()
		rec := agentReq(s, method, path, agent, body)
		if rec.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
	}
	check("receiver", "POST", "/v1/agents/receiver/ctx", mapBody, 403)
	check("other", "POST", "/v1/bus/send", send, 403)
	check("sender", "POST", "/v1/bus/send", send, 200)
	check("other", "GET", "/v1/bus/recv?agent=receiver", "", 403)
	check("receiver", "GET", "/v1/bus/recv?agent=receiver", "", 200)
	check("receiver", "POST", "/v1/agents/receiver/ctx", mapBody, 200)
	check("other", "POST", "/v1/agents/other/ctx", mapBody, 403)
}
