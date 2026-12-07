package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"tianshu/internal/acb"
	"tianshu/internal/ctxmgr"
	"tianshu/internal/obs"
	"tianshu/internal/policy"
	"tianshu/internal/sandbox"
)

// 规划书第 8 章验收第 2 条：Coder 调用不在白名单里的工具，返回清楚的拒绝理由，审计日志有记录（且在哈希链上）。
func TestCoderToolNotAllowed(t *testing.T) {
	s := newTestServer(t)
	group := "/sys/fs/cgroup/tianshu/a-1"
	if err := s.ST.PutACB(&acb.ACB{ID: "a-1", Role: "coder", State: acb.Ready, CgroupPath: group}); err != nil {
		t.Fatal(err)
	}
	dir, err := policy.LoadDir("../../policies")
	if err != nil {
		t.Fatal(err)
	}
	var audit bytes.Buffer
	s.Tools = &ToolService{Executor: &policy.Executor{Policies: dir,
		Tools: map[string]policy.ToolBuilder{"read_file": policy.BuildReadFile}, Runners: []sandbox.Runner{sandbox.ReadFileRunner{}}},
		Results: ctxmgr.NewManager(), Audit: obs.NewToolAudit(&audit, nil)}
	for _, tc := range []struct{ tool, reason string }{
		{"curl", "工具未列入允许清单"},       // 白名单之外
		{"http_post", "能力表明确禁止此工具"}, // 显式禁止
	} {
		req := httptest.NewRequest("POST", "/v1/agents/a-1/tool", strings.NewReader(`{"name":"`+tc.tool+`","args":{}}`))
		req.Header.Set("X-Agent-Id", "a-1")
		req = req.WithContext(context.WithValue(req.Context(), peerKey{}, peer{pid: 1, group: group}))
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		var body struct {
			Error string `json:"error"`
		}
		if rec.Code != 403 || json.Unmarshal(rec.Body.Bytes(), &body) != nil || !strings.Contains(body.Error, tc.reason) {
			t.Fatalf("%s：HTTP %d %s，应 403 并说明「%s」", tc.tool, rec.Code, rec.Body.String(), tc.reason)
		}
	}
	lines := strings.Split(strings.TrimSpace(audit.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("应有 2 条审计记录：%s", audit.String())
	}
	for i, tool := range []string{"curl", "http_post"} {
		var e obs.Event
		if err := json.Unmarshal([]byte(lines[i]), &e); err != nil {
			t.Fatal(err)
		}
		if e.Kind != "policy.deny" || e.Agent != "a-1" || e.Data["tool"] != tool || e.Data["role"] != "coder" ||
			e.Data["outcome"] != "denied" || e.Data["reason"] == "" {
			t.Fatalf("审计记录 %+v", e)
		}
	}
	if rep, err := obs.VerifyAuditLog(&audit); err != nil || rep.Records != 2 {
		t.Fatalf("审计哈希链：%+v %v", rep, err)
	}
}
