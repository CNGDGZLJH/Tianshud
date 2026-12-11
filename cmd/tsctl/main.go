// tsctl：天枢命令行客户端（规划 3.7：ps/kill/suspend/resume/tree + 第 1 周补充
// spawn/wait/tasks/task-add）。通过 unix socket 走 HTTP。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/config"
	"tianshu/internal/sched"
)

var sockPath string

func client() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.Dial("unix", sockPath)
			},
		},
		Timeout: 0, // wait 端点自带超时
	}
}

func do(method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://unix"+path, rd)
	if err != nil {
		return err
	}
	resp, err := client().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		var eb struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if json.Unmarshal(data, &eb) == nil && eb.Error != "" {
			if eb.Code != "" {
				return fmt.Errorf("%s: %s", eb.Code, eb.Error)
			}
			return fmt.Errorf("%s", eb.Error)
		}
		return fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func usage() {
	fmt.Fprint(os.Stderr, `用法: tsctl [-sock PATH] <子命令>
  spawn   --role R --cmd "argv..." [--parent ID] [--policy P] [--cpu-weight N] [--mem-max BYTES]
          [--sandbox 0..3]
  ps
  tree
  kill    ID [ID...]
  suspend ID
  resume  ID
  wait    ID [--state EXITED] [--timeout 30s]
  tasks
  task-add --role R [--id ID] [--deps A,B] [--est 4] [--cpu 1]
  ctx     ID                      列出 Agent 上下文视图里的段和引用计数
  chaos   kill|oom|hang|rmrf ID   故障注入（5.4.2 节，需要 root）；hang 加 --undo 解冻
  chaos   llm --error-rate 0.3 [--url http://127.0.0.1:8900]   模拟服务按比例返回 503
  chaos   daemon                  kill -9 掉 tianshud
  audit   verify [--config F] [--head H] [FILE]   校验工具审计日志的哈希链（不经 tianshud）
  policy  check [DIR]             按 tianshud 启动时的规则校验能力表（默认 policies）
`)
	os.Exit(2)
}

func main() {
	flag.StringVar(&sockPath, "sock", "", "tianshud unix socket（默认 TIANSHU_SOCK 或 "+config.DefaultSocket+"）")
	flag.Parse()
	if sockPath == "" {
		sockPath = os.Getenv("TIANSHU_SOCK")
	}
	if sockPath == "" {
		sockPath = config.DefaultSocket
	}
	args := flag.Args()
	if len(args) == 0 {
		usage()
	}
	var err error
	switch args[0] {
	case "spawn":
		err = cmdSpawn(args[1:])
	case "ps":
		err = cmdPS(args[1:])
	case "tree":
		err = cmdTree(args[1:])
	case "kill":
		err = cmdSignal("kill", args[1:])
	case "suspend":
		err = cmdSignal("suspend", args[1:])
	case "resume":
		err = cmdSignal("resume", args[1:])
	case "wait":
		err = cmdWait(args[1:])
	case "tasks":
		err = cmdTasks(args[1:])
	case "task-add":
		err = cmdTaskAdd(args[1:])
	case "ctx":
		err = cmdCtx(args[1:])
	case "chaos":
		err = cmdChaos(args[1:])
	case "audit":
		err = cmdAudit(args[1:], os.Stdout)
	case "policy":
		err = cmdPolicy(args[1:], os.Stdout)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "tsctl:", err)
		os.Exit(1)
	}
}

func cmdSpawn(args []string) error {
	fs := flag.NewFlagSet("spawn", flag.ExitOnError)
	role := fs.String("role", "worker", "角色")
	cmdline := fs.String("cmd", "", "argv（空格分隔）")
	parent := fs.String("parent", "", "父 Agent id")
	policy := fs.String("policy", "default", "策略名")
	cpuWeight := fs.Int("cpu-weight", 100, "cpu.weight")
	memMax := fs.Int64("mem-max", 0, "memory.max bytes（0=不限）")
	sandboxLevel := fs.Int("sandbox", 1, "沙箱级别 0 不隔离 / 1 进程级 / 2 容器 / 3 microVM（2、3 需要 microVM 后端）")
	_ = fs.Parse(args)
	if *cmdline == "" {
		return fmt.Errorf("spawn 需要 --cmd")
	}
	if *sandboxLevel < 0 || *sandboxLevel > 3 {
		return fmt.Errorf("spawn 的 --sandbox 只接受 0..3，收到 %d", *sandboxLevel)
	}
	var a acb.ACB
	body := map[string]any{
		"role":   *role,
		"cmd":    splitArgv(*cmdline),
		"quota":  map[string]any{"cpu_weight": *cpuWeight, "mem_max": *memMax},
		"policy": *policy,

		"sandbox_level": *sandboxLevel,
	}
	if *parent != "" {
		body["parent"] = *parent
	}
	if err := do("POST", "/v1/agents", body, &a); err != nil {
		return err
	}
	fmt.Printf("%s\t%s\t%s\tpid=%d\n", a.ID, a.Role, a.State, a.PID)
	return nil
}

// splitArgv 按 shell 规则切分 argv：尊重单/双引号与反斜杠转义。
// 不能用 strings.Fields——它纯按空白切，会把 `sh -c 'sleep 40 & wait'`
// 的引号拆碎，导致 sh -c 只拿到 "'sleep" 而语法错误退出（验收③曾因此
// 变成 crash 循环而非真正的进程树 kill）。
func splitArgv(s string) []string {
	var args []string
	var cur strings.Builder
	inWord := false
	var quote rune // 0、'\'' 或 '"'
	flush := func() {
		if inWord {
			args = append(args, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case quote == '\'': // 单引号内一切literal，直到下一个单引号
			if c == '\'' {
				quote = 0
			} else {
				cur.WriteRune(c)
			}
		case quote == '"': // 双引号内仅 \" 与 \\ 转义
			if c == '"' {
				quote = 0
			} else if c == '\\' && i+1 < len(rs) && (rs[i+1] == '"' || rs[i+1] == '\\') {
				i++
				cur.WriteRune(rs[i])
			} else {
				cur.WriteRune(c)
			}
		case c == '\'' || c == '"':
			quote = c
			inWord = true
		case c == '\\' && i+1 < len(rs):
			i++
			cur.WriteRune(rs[i])
			inWord = true
		case c == ' ' || c == '\t' || c == '\n':
			flush()
		default:
			cur.WriteRune(c)
			inWord = true
		}
	}
	flush()
	return args
}

func cmdPS(args []string) error {
	var list []*acb.ACB
	if err := do("GET", "/v1/agents", nil, &list); err != nil {
		return err
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "ID\tROLE\tSTATE\tPID\tCPU_USEC\tMEM_PEAK\tRESTARTS\tSANDBOX\tPOLICY")
	for _, a := range list {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t%d\tL%d\t%s\n",
			a.ID, a.Role, a.State, a.PID, a.Usage.CPUUsec, a.Usage.MemPeak,
			a.Restarts, a.Sandbox.Level, a.Policy)
	}
	return w.Flush()
}

func cmdTree(args []string) error {
	var list []*acb.ACB
	if err := do("GET", "/v1/agents", nil, &list); err != nil {
		return err
	}
	kids := map[string][]*acb.ACB{}
	var roots []*acb.ACB
	for _, a := range list {
		if a.Parent == "" {
			roots = append(roots, a)
		} else {
			kids[a.Parent] = append(kids[a.Parent], a)
		}
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].ID < roots[j].ID })
	var walk func(a *acb.ACB, depth int)
	walk = func(a *acb.ACB, depth int) {
		fmt.Printf("%s%s [%s] pid=%d\n", strings.Repeat("  ", depth), a.ID, a.State, a.PID)
		ks := kids[a.ID]
		sort.Slice(ks, func(i, j int) bool { return ks[i].ID < ks[j].ID })
		for _, k := range ks {
			walk(k, depth+1)
		}
	}
	for _, r := range roots {
		walk(r, 0)
	}
	return nil
}

func cmdSignal(sig string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("%s 需要至少一个 ID", sig)
	}
	for _, id := range args {
		var a acb.ACB
		if err := do("POST", "/v1/agents/"+id+"/signal", map[string]string{"signal": sig}, &a); err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		fmt.Printf("%s -> %s\n", id, a.State)
	}
	return nil
}

func cmdWait(args []string) error {
	fs := flag.NewFlagSet("wait", flag.ExitOnError)
	state := fs.String("state", "exited", "目标状态")
	timeout := fs.Duration("timeout", 30*time.Second, "超时")
	_ = fs.Parse(args)
	if fs.NArg() == 0 {
		return fmt.Errorf("wait 需要 ID")
	}
	var a acb.ACB
	q := fmt.Sprintf("/v1/agents/%s/wait?state=%s&timeout_s=%d",
		fs.Arg(0), *state, int(timeout.Seconds()))
	if err := do("GET", q, nil, &a); err != nil {
		return err
	}
	fmt.Printf("%s\t%s\texit=%d reason=%q\n", a.ID, a.State, a.ExitCode, a.ExitReason)
	return nil
}

func cmdTasks(args []string) error {
	var list []*sched.Task
	if err := do("GET", "/v1/tasks", nil, &list); err != nil {
		return err
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "ID\tROLE\tSTATE\tRANK\tDEPS\tAGENT")
	for _, t := range list {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%.2f\t%s\t%s\n",
			t.ID, t.Role, t.State, t.Rank, strings.Join(t.Deps, ","), t.AgentID)
	}
	return w.Flush()
}

func cmdTaskAdd(args []string) error {
	fs := flag.NewFlagSet("task-add", flag.ExitOnError)
	id := fs.String("id", "", "任务 id（缺省服务端生成）")
	role := fs.String("role", "worker", "角色")
	deps := fs.String("deps", "", "逗号分隔依赖 id")
	est := fs.Float64("est", 1, "预估时长秒")
	cpu := fs.Float64("cpu", 1, "CPU 需求（核）")
	_ = fs.Parse(args)
	body := map[string]any{"role": *role, "est": *est,
		"demand": map[string]any{"cpu": *cpu, "mem": 1e9}}
	if *id != "" {
		body["id"] = *id
	}
	if *deps != "" {
		body["deps"] = strings.Split(*deps, ",")
	}
	var t sched.Task
	if err := do("POST", "/v1/tasks", body, &t); err != nil {
		return err
	}
	fmt.Printf("%s\t%s\t%s\trank=%.2f\n", t.ID, t.Role, t.State, t.Rank)
	return nil
}

// cmdCtx：tsctl ctx ID，按拼 prompt 的顺序列出视图里的段（6.9 节验收：能看到引用计数）。
func cmdCtx(args []string) error {
	if len(args) != 1 {
		usage()
	}
	var v struct {
		Agent    string `json:"agent"`
		Version  int    `json:"version"`
		Budget   int    `json:"budget"`
		Tokens   int    `json:"tokens"`
		Blobs    int    `json:"blobs"`
		Segments []struct {
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Role   string `json:"role"`
			Owner  string `json:"owner"`
			Tokens int    `json:"tokens"`
			Refs   int    `json:"refs"`
			Taint  bool   `json:"taint"`
			Full   string `json:"full"`
		} `json:"segments"`
	}
	if err := do("GET", "/v1/agents/"+args[0]+"/ctx", nil, &v); err != nil {
		return err
	}
	budget := "不限"
	if v.Budget > 0 {
		budget = fmt.Sprint(v.Budget)
	}
	fmt.Printf("%s 的视图：版本 %d，%d 段，约 %d token，预算 %s（全局共 %d 份正文）\n",
		v.Agent, v.Version, len(v.Segments), v.Tokens, budget, v.Blobs)
	w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "SEG\tKIND\tROLE\tOWNER\tTOKENS\tREFS\tTAINT\tNOTE")
	short := func(id string) string { return id[:min(12, len(id))] }
	for _, s := range v.Segments {
		owner, note := s.Owner, ""
		if owner == "" {
			owner = "-"
		}
		if s.Full != "" {
			note = "存根 → " + short(s.Full)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%d\t%t\t%s\n",
			short(s.ID), s.Kind, s.Role, owner, s.Tokens, s.Refs, s.Taint, note)
	}
	return w.Flush()
}
