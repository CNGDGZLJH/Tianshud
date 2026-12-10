package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"tianshu/internal/acb"
	"tianshu/internal/obs"
	"tianshu/internal/policy"
	"tianshu/internal/sandbox"
	"tianshu/internal/store"
)

// 验证 daemon 接线把工具结果关联到持久化任务，并在关闭时刷盘。
func TestTraceWiringPersistsToolResult(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.PutACB(&acb.ACB{ID: "trace-agent", TaskID: "trace-task"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	executor := &policy.Executor{}
	stop := openTrace(dir, "", st, obs.NewHub(), executor, nil)
	if executor.Trace == nil {
		stop()
		t.Fatal("未安装 trace 钩子")
	}
	cg, done := executor.Trace("trace-agent", "tester", "bash")
	if cg != "" {
		t.Fatalf("无 BPF 不应创建 cgroup: %q", cg)
	}
	done(sandbox.Result{ExitCode: 7, TimedOut: true}, errors.New("测试超时"))
	_, unknownDone := executor.Trace("unknown", "tester", "read_file")
	unknownDone(sandbox.Result{}, nil)
	stop()
	db, err := sql.Open("sqlite", filepath.Join(dir, "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM spans WHERE kind='task' AND name='trace-task'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("任务关联 count=%d err=%v", count, err)
	}
	var attrs, end string
	if err := db.QueryRow("SELECT attrs,end FROM spans WHERE kind='tool' AND name='bash'").Scan(&attrs, &end); err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(attrs), &data); err != nil {
		t.Fatal(err)
	}
	if end == "" || data["exit_code"] != float64(7) || data["timed_out"] != true || data["error"] != "测试超时" {
		t.Fatalf("结束记录缺失: %s end=%s", attrs, end)
	}
}
