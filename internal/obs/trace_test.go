package obs

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 一条完整的链：任务 → Agent → 两个步骤；第 1 步里一次工具调用，调用 cgroup 里的进程 exec 后被 LSM 拒绝再退出；
// Agent 自己的进程（不带 call）挂在当前步骤下。
func TestTracerTree(t *testing.T) {
	hub := NewHub()
	path := filepath.Join(t.TempDir(), "trace.db")
	tr, err := OpenTracer(path, hub, func(agent string) (string, string, bool) {
		if agent == "a-1" {
			return "t-1", "", true
		}
		return "", "a-1", true // a-2 没有任务，挂在父 Agent 下
	})
	if err != nil {
		t.Fatal(err)
	}
	wait := func() { time.Sleep(150 * time.Millisecond) }
	hub.Publish(Event{Kind: "llm.call", Agent: "a-1", Data: map[string]any{"prompt_tokens": 10}})
	wait()
	call, done := tr.ToolStart("a-1", "coder", "bash")
	wait()
	hub.Publish(Event{Kind: "kernel.proc.exec", Agent: "a-1", Data: map[string]any{"pid": 7, "comm": "cat", "path": "/usr/bin/cat", "call": call}})
	hub.Publish(Event{Kind: "kernel.lsm.file_denied", Agent: "a-1", Data: map[string]any{"pid": 7, "comm": "cat", "ino": 42, "call": call}})
	hub.Publish(Event{Kind: "kernel.proc.exit", Agent: "a-1", Data: map[string]any{"pid": 7, "comm": "cat", "exit_code": 1, "call": call}})
	wait()
	done(1, false, errors.New("exit 1"))
	wait()
	hub.Publish(Event{Kind: "tool.call", Agent: "a-1", Data: map[string]any{"tool": "bash", "outcome": "error"}})
	hub.Publish(Event{Kind: "kernel.proc.exec", Agent: "a-1", Data: map[string]any{"pid": 9, "comm": "python3", "path": "/usr/bin/python3"}})
	hub.Publish(Event{Kind: "llm.call", Agent: "a-1"})
	hub.Publish(Event{Kind: "llm.call", Agent: "a-2"})
	wait()
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	// 每个节点打印成「层级路径」，按 id 排
	rows, err := db.Query(`WITH RECURSIVE p(id, path) AS (
		SELECT id, kind || ':' || name FROM spans WHERE parent IS NULL
		UNION ALL SELECT s.id, p.path || ' / ' || s.kind || ':' || s.name FROM spans s JOIN p ON s.parent = p.id)
		SELECT path FROM p ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		got = append(got, s)
	}
	want := []string{
		"task:t-1",
		"task:t-1 / agent:a-1",
		"task:t-1 / agent:a-1 / step:步骤 1",
		"task:t-1 / agent:a-1 / step:步骤 1 / tool:bash",
		"task:t-1 / agent:a-1 / step:步骤 1 / tool:bash / proc:/usr/bin/cat",
		"task:t-1 / agent:a-1 / step:步骤 1 / proc:/usr/bin/python3",
		"task:t-1 / agent:a-1 / step:步骤 2",
		"task:t-1 / agent:a-1 / agent:a-2",
		"task:t-1 / agent:a-1 / agent:a-2 / step:步骤 1",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("树不对：\n%s\n想要：\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// 事件挂在对的节点上
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM events e JOIN spans s ON e.span = s.id WHERE s.kind = 'proc' AND s.name = '/usr/bin/cat'`).Scan(&n)
	if n != 3 {
		t.Errorf("cat 节点上应有 exec、拒绝、退出 3 条事件，实际 %d", n)
	}
	var kind string
	_ = db.QueryRow(`SELECT s.kind FROM events e JOIN spans s ON e.span = s.id WHERE e.kind = 'tool.call'`).Scan(&kind)
	if kind != "tool" {
		t.Errorf("tool.call 审计事件应挂在工具调用节点上，实际挂在 %q", kind)
	}
	var attrs, end string
	_ = db.QueryRow(`SELECT attrs, end FROM spans WHERE kind = 'tool'`).Scan(&attrs, &end)
	var m map[string]any
	_ = json.Unmarshal([]byte(attrs), &m)
	if m["exit_code"] != float64(1) || m["error"] != "exit 1" || m["role"] != "coder" || end == "" {
		t.Errorf("工具节点属性不对：%s end=%q", attrs, end)
	}
	_ = db.QueryRow(`SELECT attrs FROM spans WHERE kind = 'proc' AND name = '/usr/bin/cat'`).Scan(&attrs)
	if !strings.Contains(attrs, `"exit_code":1`) {
		t.Errorf("进程节点应记下退出码：%s", attrs)
	}
}

// LSM 拒绝经 RecordEvent 写进审计日志，和工具调用记录同一份文件、同一套序号。
func TestRecordEvent(t *testing.T) {
	var buf bytes.Buffer
	hub := NewHub()
	ch, cancel := hub.Subscribe(4)
	defer cancel()
	a := NewToolAudit(&buf, hub)
	if err := a.Record("a-1", "coder", "bash", "denied", "no"); err != nil {
		t.Fatal(err)
	}
	e := Event{Kind: "kernel.lsm.file_denied", Agent: "a-1", Data: map[string]any{"pid": 7, "ino": 42, "layer": "ebpf-lsm"}}
	if err := a.RecordEvent(e); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], `"kind":"kernel.lsm.file_denied"`) || !strings.Contains(lines[1], `"seq":2`) {
		t.Fatalf("审计日志：%q", buf.String())
	}
	<-ch
	if got := <-ch; got.Kind != "kernel.lsm.file_denied" || got.Seq != 2 {
		t.Fatalf("广播：%+v", got)
	}
}
