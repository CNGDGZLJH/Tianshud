package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tianshu/internal/acb"
	"tianshu/internal/ctxmgr"
	"tianshu/internal/obs"
	"tianshu/internal/policy"
	"tianshu/internal/sandbox"
)

// 能力表 audit: deny_only（8.3.1 节）：跑完的调用只进事件流、不落审计日志；拒绝照样落盘，哈希链完整。
// audit: full（缺省）的角色每次调用都落盘。
func TestToolAuditDenyOnly(t *testing.T) {
	s := newTestServer(t)
	pdir := t.TempDir()
	for role, mode := range map[string]string{"quiet": "deny_only", "loud": "full"} {
		yaml := "role: " + role + "\nsandbox: {default: 1}\ntools: {allow: [run], deny: [push]}\naudit: " + mode + "\n"
		if err := os.WriteFile(filepath.Join(pdir, role+".yaml"), []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := policy.LoadDir(pdir)
	if err != nil {
		t.Fatal(err)
	}
	build := func(*policy.Capability, map[string]any) (sandbox.Spec, error) {
		return sandbox.Spec{Cmd: []string{"ok"}}, nil
	}
	hub := obs.NewHub()
	events, cancel := hub.Subscribe(16)
	defer cancel()
	var audit strings.Builder
	s.Tools = &ToolService{Executor: &policy.Executor{Policies: dir, Tools: map[string]policy.ToolBuilder{"run": build},
		Runners: []sandbox.Runner{taintRunner{}}}, Results: ctxmgr.NewManager(), Audit: obs.NewToolAudit(&audit, hub)}
	call := func(id, role, tool string) int {
		group := "/sys/fs/cgroup/tianshu/" + id
		if err := s.ST.PutACB(&acb.ACB{ID: id, Role: role, State: acb.Ready, CgroupPath: group}); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/v1/agents/"+id+"/tool", strings.NewReader(`{"name":"`+tool+`","args":{}}`))
		req.Header.Set("X-Agent-Id", id)
		req = req.WithContext(context.WithValue(req.Context(), peerKey{}, peer{pid: 1, group: group}))
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec.Code
	}
	if c := call("a-1", "quiet", "run"); c != 200 {
		t.Fatalf("deny_only 角色放行的调用应 200，得 %d", c)
	}
	if c := call("a-1", "quiet", "push"); c != 403 {
		t.Fatalf("显式禁止应 403，得 %d", c)
	}
	if c := call("a-2", "loud", "run"); c != 200 {
		t.Fatalf("full 角色放行的调用应 200，得 %d", c)
	}
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(audit.String()), "\n") {
		var e obs.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("审计行 %q: %v", line, err)
		}
		got = append(got, e.Agent+" "+e.Kind+" "+e.Data["outcome"].(string))
	}
	if want := "a-1 policy.deny denied|a-2 tool.call ok"; strings.Join(got, "|") != want {
		t.Fatalf("审计日志应为 %q，得 %q", want, strings.Join(got, "|"))
	}
	if rep, err := obs.VerifyAuditLog(strings.NewReader(audit.String())); err != nil || rep.Records != 2 {
		t.Fatalf("审计哈希链：%+v %v", rep, err)
	}
	// 三次调用都进了事件流（观测面板、任务树照常看得到）。
	for i, want := range []string{"a-1 ok", "a-1 denied", "a-2 ok"} {
		e := <-events
		if got := e.Agent + " " + e.Data["outcome"].(string); got != want || e.Seq != uint64(i+1) {
			t.Fatalf("第 %d 条事件 %q seq=%d，应为 %q", i+1, got, e.Seq, want)
		}
	}
}
