package api

import (
	"context"
	"encoding/json"
	"errors"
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

// fakeRunner 按命令名给出预设结果，用来检查 HTTP 层怎么处理退出码。
type fakeRunner struct{}

func (fakeRunner) Level() sandbox.Level { return sandbox.L1 }

func (fakeRunner) Run(_ context.Context, s sandbox.Spec) (sandbox.Result, error) {
	switch s.Cmd[0] {
	case "fail":
		return sandbox.Result{ExitCode: 3, Stdout: []byte("1 failed\n"), Stderr: []byte("AssertionError\n")}, nil
	case "broken":
		return sandbox.Result{}, errors.New("沙箱起不来")
	case "warn": // L3 的 guest 把两路分开交回
		return sandbox.Result{Stdout: []byte("1 passed\n"), Stderr: []byte("DeprecationWarning\n")}, nil
	}
	return sandbox.Result{Stdout: []byte("1 passed\n")}, nil
}

func TestToolExitCode(t *testing.T) {
	s := newTestServer(t)
	group := "/sys/fs/cgroup/tianshu/a-1"
	if err := s.ST.PutACB(&acb.ACB{ID: "a-1", Role: "tester", State: acb.Ready, CgroupPath: group}); err != nil {
		t.Fatal(err)
	}
	pdir := t.TempDir()
	yaml := "role: tester\nsandbox: {default: 1}\ntools: {allow: [run]}\n"
	if err := os.WriteFile(filepath.Join(pdir, "tester.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	dir, err := policy.LoadDir(pdir)
	if err != nil {
		t.Fatal(err)
	}
	var audit strings.Builder
	build := func(_ *policy.Capability, args map[string]any) (sandbox.Spec, error) {
		return sandbox.Spec{Cmd: []string{args["cmd"].(string)}}, nil
	}
	s.Tools = &ToolService{Executor: &policy.Executor{Policies: dir,
		Tools: map[string]policy.ToolBuilder{"run": build}, Runners: []sandbox.Runner{fakeRunner{}}},
		Results: ctxmgr.NewManager(), Audit: obs.NewToolAudit(&audit, nil)}
	for _, tc := range []struct {
		cmd, outcome, content string
		status, exit          int
	}{
		{"ok", "ok", "1 passed\n", 200, 0},
		{"fail", "nonzero", "1 failed\nAssertionError\n", 200, 3},
		{"broken", "error", "", 500, 0},
		{"warn", "ok", "1 passed\nDeprecationWarning\n", 200, 0},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			audit.Reset()
			req := httptest.NewRequest("POST", "/v1/agents/a-1/tool", strings.NewReader(`{"name":"run","args":{"cmd":"`+tc.cmd+`"}}`))
			req.Header.Set("X-Agent-Id", "a-1")
			req = req.WithContext(context.WithValue(req.Context(), peerKey{}, peer{pid: 1, group: group}))
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			var e obs.Event
			if err := json.Unmarshal([]byte(audit.String()), &e); err != nil || rec.Code != tc.status || e.Data["outcome"] != tc.outcome {
				t.Fatalf("HTTP %d %s，审计 %s", rec.Code, rec.Body.String(), audit.String())
			}
			if tc.status != 200 {
				return
			}
			var body struct {
				Handle   string `json:"handle"`
				ExitCode *int   `json:"exit_code"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.ExitCode == nil || *body.ExitCode != tc.exit {
				t.Fatalf("回复 %s, %v", rec.Body.String(), err)
			}
			seg, ok := s.Tools.Results.Get(body.Handle)
			if !ok || seg.Blob != tc.content {
				t.Fatalf("段内容 %+v, %v", seg, ok)
			}
		})
	}
}
