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

func TestToolDecisions(t *testing.T) {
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
	for _, tc := range []struct {
		label, group, header, body, outcome string
		status                              int
	}{
		{"无凭据", "", "a-1", "{}", "denied", 403},
		{"其他组", group + "0", "a-1", "{}", "denied", 403},
		{"头部不匹配", group, "a-2", "{}", "denied", 403},
		{"无效请求", group, "a-1", "{", "invalid", 400},
		{"显式拒绝", group, "a-1", `{"name":"git_push","role":"admin","args":{"key":"SECRET"}}`, "denied", 403},
		{"快照执行器未就绪", group, "a-1", `{"name":"bash"}`, "unavailable", 503},
		{"非法路径", group, "a-1", `{"name":"read_file","args":{"path":"../SECRET"}}`, "invalid", 400},
		{"未分配", group, "a-1", `{"name":"read_file","args":{"path":"SECRET"}}`, "denied", 403},
	} {
		t.Run(tc.label, func(t *testing.T) {
			audit.Reset()
			req := httptest.NewRequest("POST", "/v1/agents/a-1/tool", strings.NewReader(tc.body))
			req.Header.Set("X-Agent-Id", tc.header)
			if tc.group != "" {
				req = req.WithContext(context.WithValue(req.Context(), peerKey{}, peer{pid: 1, group: tc.group}))
			}
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			var e obs.Event
			if err := json.Unmarshal(audit.Bytes(), &e); err != nil || tc.status != rec.Code ||
				e.Data["outcome"] != tc.outcome || strings.Contains(audit.String()+rec.Body.String(), "SECRET") || s.Tools.Results.Len() != 0 {
				t.Fatalf("HTTP %d %s，审计 %s，解析 %v", rec.Code, rec.Body.String(), &audit, err)
			}
		})
	}
}
