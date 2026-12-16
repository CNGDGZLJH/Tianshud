//go:build linux && itest

package main

// M2 组合验收：第 3（生命周期/监督）、4（调度准入）、5（沙箱）、6（上下文）、
// 7（通信）章装在一起用一遍。
//
// 单测证明的是“每个零件对”，这里证明“装在一起还对”：真实 tianshud 进程、真实
// Unix socket、真实 cgroup、真实 bwrap、真实 SQLite；Agent 用仓库里的 Python SDK
// 走 HTTP 接口，所以对端身份校验、上下文授权、信箱背压都是真的；故障从外面注入
// （kill -9、写 cgroup.freeze），daemon 重启后看收养与未投递消息恢复。
//
//	需要 root：sudo go test -tags itest -count=1 -v ./cmd/tianshud -run '^TestM2'
//
// 不覆盖的部分写在 docs/notes/2026-12-12-m2-combination-tests.md 里：L3 microVM
// 的冷启动/快照/池由 internal/sandbox 的 TestVMPoolL3 与 scripts/l3-accept.py 覆盖；
// PSI 的真实压力由 TestCloseoutRealPSI 覆盖。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"tianshu/internal/sandbox"
)

// m2Daemon 是一台真的 tianshud：独立 socket、独立数据目录、独立 cgroup 根。
type m2Daemon struct {
	t      *testing.T
	dir    string
	sock   string
	cfg    string
	cgName string
	client *http.Client
	cancel context.CancelFunc
	done   chan error
}

func startM2Daemon(t *testing.T) *m2Daemon {
	t.Helper()
	return startM2DaemonWith(t, nil)
}

// startM2DaemonWith 同 startM2Daemon，extra 里的顶层配置项覆盖默认配置。
func startM2DaemonWith(t *testing.T, extra map[string]any) *m2Daemon {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("需要 root 创建测试 cgroup")
	}
	t.Setenv("TIANSHU_SOCK", "")
	// 打开 Agent 退出轨迹：失败时能看到每一代是正常退出还是被信号带走。
	t.Setenv("TIANSHU_M1_TRACE", "1")
	// 被派生的 Agent 继承这里的 PYTHONPATH，从而 import 仓库里的 SDK。
	sdk, err := filepath.Abs("../../sdk/python")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PYTHONPATH", sdk)

	// experiment.cgroup 必须是 tianshu-bench-<8 位小写字母数字>（cmd/tianshud/experiment.go:11）。
	// 每个用例一份独立的根：用例之间共用会让上个用例没退干净的 Agent 被下一个收养。
	name := fmt.Sprintf("tianshu-bench-%08x", crc32.ChecksumIEEE([]byte(t.Name()+strconv.Itoa(os.Getpid()))))
	root := filepath.Join("/sys/fs/cgroup", name)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(root, e.Name())
			_ = os.WriteFile(filepath.Join(p, "cgroup.kill"), []byte("1"), 0o600)
			_ = os.Remove(p)
		}
		_ = os.Remove(root)
	})

	dir := t.TempDir()
	t.Setenv("M2_OUT", dir)
	policies, err := filepath.Abs("../../policies")
	if err != nil {
		t.Fatal(err)
	}
	d := &m2Daemon{
		t: t, dir: dir, sock: filepath.Join(dir, "m2.sock"), cgName: name,
		cfg: filepath.Join(dir, "config.json"),
	}
	cfg := map[string]any{
		"socket":       d.sock,
		"data_dir":     filepath.Join(dir, "data"),
		"policies_dir": policies,
		"enforcer":     "cgroup",
		"experiment": map[string]any{
			"cgroup": name, "order": "fifo", "admission": true, "memory_mib": 512,
		},
		"context": map[string]any{"budget": 4000},
		"gateway": map[string]any{
			"default": "mock",
			"backends": []any{map[string]any{
				"name": "mock", "base_url": "http://127.0.0.1:1/v1", "model": "mock",
			}},
		},
	}
	for k, v := range extra {
		cfg[k] = v
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.cfg, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", d.sock)
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	d.client = &http.Client{Transport: tr, Timeout: 10 * time.Second}
	d.start()
	t.Cleanup(func() { d.stop() })
	return d
}

func (d *m2Daemon) start() {
	d.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	d.cancel = cancel
	d.done = make(chan error, 1)
	go func() { d.done <- runContext(ctx, d.cfg, nil) }()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-d.done:
			d.done <- err // 留给 stop 收尾
			d.t.Fatalf("tianshud 启动失败：%v", err)
		default:
		}
		if c, err := net.DialTimeout("unix", d.sock, 200*time.Millisecond); err == nil {
			_ = c.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	d.t.Fatalf("tianshud 没起来（socket %s）", d.sock)
}

func (d *m2Daemon) stop() {
	d.t.Helper()
	if d.cancel == nil {
		return
	}
	d.cancel()
	select {
	case err := <-d.done:
		if err != nil {
			d.t.Logf("tianshud 退出：%v", err)
		}
	case <-time.After(10 * time.Second):
		d.t.Log("tianshud 10 秒未退出")
	}
	d.cancel = nil
}

// restart 模拟 daemon 崩溃重启：同一个数据目录与 cgroup 根，换一个进程重新收养。
func (d *m2Daemon) restart() {
	d.t.Helper()
	d.stop()
	d.start()
}

func (d *m2Daemon) do(method, path string, body any) (int, map[string]any) {
	d.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			d.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, "http://unix"+path, rd)
	if err != nil {
		d.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		d.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return resp.StatusCode, out
}

func (d *m2Daemon) spawn(role string, program []string) string {
	d.t.Helper()
	code, out := d.do("POST", "/v1/agents", map[string]any{"role": role, "program": program})
	if code != http.StatusCreated {
		d.t.Fatalf("spawn %s: %d %v", role, code, out)
	}
	id, _ := out["id"].(string)
	if id == "" {
		d.t.Fatalf("spawn 返回没有 id：%v", out)
	}
	return id
}

func (d *m2Daemon) agent(id string) map[string]any {
	d.t.Helper()
	code, out := d.do("GET", "/v1/agents/"+id, nil)
	if code != http.StatusOK {
		d.t.Fatalf("读 Agent %s 失败：%d %v", id, code, out)
	}
	return out
}

// waitAgent 等到状态满足条件；返回最后一次读到的 ACB。
func (d *m2Daemon) waitAgent(id string, timeout time.Duration, ok func(map[string]any) bool) map[string]any {
	d.t.Helper()
	deadline := time.Now().Add(timeout)
	var last map[string]any
	for time.Now().Before(deadline) {
		last = d.agent(id)
		if ok(last) {
			return last
		}
		time.Sleep(100 * time.Millisecond)
	}
	d.t.Fatalf("等待 Agent %s 超时，最后：%v", id, last)
	return nil
}

func num(a map[string]any, k string) float64 {
	v, _ := a[k].(float64)
	return v
}

func str(a map[string]any, k string) string {
	s, _ := a[k].(string)
	return s
}

// waitFile 等到文件出现（Agent 写完是异步的），返回路径本身。
func waitFile(t *testing.T, path string, limit time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return path
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("等文件超时：%s", path)
	return path
}

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 %s: %v", path, err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("解析 %s: %v", path, err)
	}
	return out
}

func viewHas(view map[string]any, id string) bool {
	segs, _ := view["segments"].([]any)
	for _, s := range segs {
		m, _ := s.(map[string]any)
		if str(m, "id") == id {
			return true
		}
	}
	return false
}

// TestM2CombinationContextBusRecovery：上下文 fork/隔离、信箱背压、黑板 CAS、daemon 重启恢复。
func TestM2CombinationContextBusRecovery(t *testing.T) {
	d := startM2Daemon(t)

	planner, err := filepath.Abs("testdata/m2/planner.py")
	if err != nil {
		t.Fatal(err)
	}
	// 计划者：建段 → 派生 coder（fork 视图）→ 发带句柄的消息 → 退出。
	p := d.spawn("planner", []string{"python3", planner})
	final := d.waitAgent(p, 60*time.Second, func(a map[string]any) bool {
		st := str(a, "state")
		return st == "EXITED" || st == "FAILED"
	})
	if str(final, "state") != "EXITED" {
		t.Fatalf("planner 没有正常退出：%v", final)
	}

	plan := readJSONFile(t, filepath.Join(d.dir, "plan.json"))
	segID, _ := plan["seg"].(string)
	privID, _ := plan["private"].(string)
	coderID, _ := plan["coder"].(string)
	if segID == "" || privID == "" || coderID == "" {
		t.Fatalf("planner 结果不全：%v", plan)
	}
	if segID == privID {
		t.Fatal("task 段与私有 history 段不该是同一个 ID")
	}

	// 上下文 fork：coder 的视图里应该有父 Agent 的段（按引用继承，正文只存一份）。
	code, view := d.do("GET", "/v1/agents/"+coderID+"/ctx", nil)
	if code != http.StatusOK {
		t.Fatalf("读 coder 视图失败：%d %v", code, view)
	}
	if !viewHas(view, segID) {
		t.Fatalf("coder 视图里没有继承来的段 %s：%v", segID, view["segments"])
	}
	if blobs := num(view, "blobs"); blobs < 1 {
		t.Fatalf("视图 blob 计数不对：%v", view)
	}

	// 收到的消息与段句柄都要落到位；继承视图里读共享段是允许的。
	got := readJSONFile(t, waitFile(t, filepath.Join(d.dir, "coder.json"), 60*time.Second))
	if text, _ := got["text"].(string); text != "请处理" {
		t.Fatalf("coder 收消息内容不对：%v", got)
	}
	refs, _ := got["refs"].([]any)
	if len(refs) != 1 || refs[0] != segID {
		t.Fatalf("coder 收到的段句柄不对：%v", got)
	}
	if content, _ := got["shared_content"].(string); !strings.Contains(content, "M2 组合") {
		t.Fatalf("共享段读回内容不对：%q", content)
	}

	// 隔离：coder 派生一个不继承视图的子 Agent，它读同一私有段必须 403。
	probe := readJSONFile(t, waitFile(t, filepath.Join(d.dir, "probe.json"), 60*time.Second))
	if code := num(probe, "private_status"); code != http.StatusForbidden {
		t.Fatalf("不继承视图的子 Agent 读私有段应 403，得到 %v", probe)
	}
	if code := num(probe, "shared_status"); code != http.StatusForbidden {
		t.Fatalf("不继承视图的子 Agent 读共享段也应 403（没有句柄），得到 %v", probe)
	}

	// 黑板：CAS 成功、旧版本冲突带回当前版本、读回最新。
	if code, out := d.do("PUT", "/v1/board/m2", map[string]any{"version": 0, "value": map[string]any{"k": 1}}); code != http.StatusOK {
		t.Fatalf("黑板首次写应 200，得到 %d %v", code, out)
	}
	code, out := d.do("PUT", "/v1/board/m2", map[string]any{"version": 0, "value": map[string]any{"k": 2}})
	if code != http.StatusConflict || num(out, "version") != 1 {
		t.Fatalf("旧版本写应 409 并带回版本 1，得到 %d %v", code, out)
	}
	if code, out := d.do("PUT", "/v1/board/m2", map[string]any{"version": 1, "value": map[string]any{"k": 2}}); code != http.StatusOK {
		t.Fatalf("正确版本写应 200，得到 %d %v", code, out)
	}
	if code, out := d.do("GET", "/v1/board/m2", nil); code != http.StatusOK || num(out, "version") != 2 {
		t.Fatalf("黑板读回不对：%d %v", code, out)
	}

	// 背压：信箱容量 64，填满后第 65 条必须 429；两个旁观 Agent 不受影响。
	idleA := d.spawn("coder", []string{"sleep", "300"})
	idleB := d.spawn("coder", []string{"sleep", "300"})
	d.waitAgent(idleB, 5*time.Second, func(a map[string]any) bool { return num(a, "pid") > 0 })
	for i := 0; i < 64; i++ {
		if code, out := d.do("POST", "/v1/bus/send", map[string]any{
			"from": idleA, "to": idleB, "kind": "notify", "text": fmt.Sprintf("fill-%d", i),
		}); code != http.StatusOK {
			t.Fatalf("第 %d 条应成功，得到 %d %v", i+1, code, out)
		}
	}
	if code, out := d.do("POST", "/v1/bus/send", map[string]any{
		"from": idleA, "to": idleB, "kind": "notify", "text": "overflow",
	}); code != http.StatusTooManyRequests {
		t.Fatalf("信箱满后应 429，得到 %d %v", code, out)
	}
	for _, id := range []string{idleA, idleB} {
		a := d.agent(id)
		if st := str(a, "state"); st == "EXITED" || st == "FAILED" {
			t.Fatalf("旁观 Agent %s 被影响了：%v", id, a)
		}
	}

	// 未投递消息活过 daemon 重启：storelog 恢复 + cgroup 收养。
	before := d.agent(idleB)
	if num(before, "pid") <= 0 {
		t.Fatalf("旁观 Agent 没有 pid：%v", before)
	}
	d.restart()
	after := d.agent(idleB)
	// pid 在 JSON 里是数字（decode 成 float64），不能用 str() 取。
	if num(after, "pid") != num(before, "pid") {
		t.Fatalf("重启后没有收养原进程：重启前 pid=%v，重启后 pid=%v", num(before, "pid"), num(after, "pid"))
	}
	if st := str(after, "state"); st == "EXITED" || st == "FAILED" {
		t.Fatalf("收养后状态不对：%v", after)
	}
	code, msg := d.do("GET", "/v1/bus/recv?agent="+idleB+"&timeout_s=1", nil)
	if code != http.StatusOK {
		t.Fatalf("重启后取不到未投递消息：%d %v", code, msg)
	}
	if text, _ := msg["text"].(string); !strings.HasPrefix(text, "fill-") && text != "会活过重启" {
		t.Fatalf("恢复出来的消息不对：%v", msg)
	}
}

// TestM2CombinationFaultSupervision：kill -9、外部冻结、任务超时，都只影响受害者。
func TestM2CombinationFaultSupervision(t *testing.T) {
	d := startM2Daemon(t)

	victim := d.spawn("coder", []string{"sleep", "300"})
	bystander := d.spawn("coder", []string{"sleep", "300"})
	v := d.waitAgent(victim, 5*time.Second, func(a map[string]any) bool { return num(a, "pid") > 0 })
	b := d.waitAgent(bystander, 5*time.Second, func(a map[string]any) bool { return num(a, "pid") > 0 })
	vpid := int(num(v, "pid"))
	bpid := int(num(b, "pid"))

	// 1) 崩溃：外部 kill -9，监督者应在窗口内重启它，且 pid 变了。
	t.Logf("%s 外部 SIGKILL 受害 pid=%d", time.Now().Format("15:04:05.000"), vpid)
	if err := syscall.Kill(vpid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	restarted := d.waitAgent(victim, 20*time.Second, func(a map[string]any) bool {
		return num(a, "restarts") >= 1 && int(num(a, "pid")) != vpid
	})
	if int(num(restarted, "pid")) == 0 {
		t.Fatalf("重启后没有新 pid：%v", restarted)
	}

	// 2) hang：外部冻结 cgroup，采样协程应识别为 hang → FAILED → 监督者再重启一次。
	cg := filepath.Join("/sys/fs/cgroup", d.cgName, victim)
	t.Logf("%s 写 cgroup.freeze=1 到 %s", time.Now().Format("15:04:05.000"), cg)
	if err := os.WriteFile(filepath.Join(cg, "cgroup.freeze"), []byte("1"), 0o600); err != nil {
		t.Skipf("当前环境不能写 cgroup.freeze：%v", err)
	}
	hung := d.waitAgent(victim, 15*time.Second, func(a map[string]any) bool {
		return str(a, "state") == "FAILED" && str(a, "exit_reason") == "hang"
	})
	if str(hung, "exit_reason") != "hang" {
		t.Fatalf("没有识别为 hang：%v", hung)
	}
	again := d.waitAgent(victim, 20*time.Second, func(a map[string]any) bool {
		return num(a, "restarts") >= 2 && str(a, "state") != "FAILED"
	})
	if num(again, "restarts") < 2 {
		t.Fatalf("hang 之后没有重启：%v", again)
	}

	// 3) 任务超时：作业自己超时，连带 Agent 一起回收，任务与 ACB 都要收敛。
	if code, out := d.do("POST", "/v1/tasks", map[string]any{
		"id": "m2-timeout", "role": "coder", "program": []string{"sleep", "60"},
		"timeout_s": 2, "demand": map[string]any{"mem": 64 << 20},
	}); code != http.StatusOK && code != http.StatusCreated && code != http.StatusAccepted {
		t.Fatalf("提交超时任务失败：%d %v", code, out)
	}
	deadline := time.Now().Add(30 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		code, out := d.do("GET", "/v1/tasks/m2-timeout", nil)
		last = out
		if code == http.StatusOK {
			state := str(out, "state")
			aid := str(out, "agent_id")
			if (state == "FAILED" || state == "DONE") && aid != "" {
				a := d.agent(aid)
				if st := str(a, "state"); st != "EXITED" && st != "FAILED" {
					t.Fatalf("超时任务的 Agent 没有回收：%v", a)
				}
				if reason := str(a, "exit_reason"); reason != "timeout" {
					t.Fatalf("超时任务的退出原因应为 timeout，实际 %q", reason)
				}
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if st := str(last, "state"); st != "FAILED" && st != "DONE" {
		t.Fatalf("超时任务没有收尾：%v", last)
	}

	// 旁观者全程不被连坐：pid 不变、restarts 仍为 0。
	after := d.agent(bystander)
	if int(num(after, "pid")) != bpid || num(after, "restarts") != 0 {
		t.Fatalf("旁观者被连坐了：重启前 %v，现在 %v", b, after)
	}
}

// TestM2CombinationL1Sandbox：L1 文件边界（bwrap）与执行前快照/回滚，走真实的 BashRunner。
func TestM2CombinationL1Sandbox(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("缺少 bwrap")
	}
	workroot := t.TempDir()
	work := filepath.Join(workroot, "repo")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".env"), []byte("TOKEN=should-be-hidden\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	probeDir := t.TempDir()
	probe := filepath.Join(probeDir, "host-only.txt")
	if err := os.WriteFile(probe, []byte("host\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "out.txt"), []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 破坏性判定要求快照里至少有 4 个文件，且删掉超过一半（checkpoint_linux.go:98-106）。
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"} {
		if err := os.WriteFile(filepath.Join(work, name), []byte("keep\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	r := &sandbox.BashRunner{
		Root:         workroot,
		Lookup:       func(string) (string, error) { return work, nil },
		SnapshotRoot: filepath.Join(workroot, "snap"),
		Keep:         3,
	}
	spec := func(cmd string) sandbox.Spec {
		return sandbox.Spec{
			Agent: "a-1", Level: sandbox.L1, Dir: work, Policy: "coder",
			Cmd: []string{"bash", cmd, "rw"}, Hide: []string{".env"},
		}
	}

	// 1) 工作目录可写。
	res, err := r.Run(context.Background(), spec("echo ok >> out.txt && tail -1 out.txt"))
	if err != nil {
		t.Fatalf("bash 执行失败：%v", err)
	}
	if res.ExitCode != 0 || !strings.Contains(string(res.Stdout), "ok") {
		t.Fatalf("工作目录不可写：%+v", res)
	}
	// 2) 工作目录外的宿主文件与 /etc/shadow 不可见；fs.never 的文件被盖住。
	if res, _ = r.Run(context.Background(), spec("cat /etc/shadow")); res.ExitCode == 0 {
		t.Fatal("L1 里读到了宿主的 /etc/shadow")
	}
	if res, _ = r.Run(context.Background(), spec("cat /work/repo/.env")); res.ExitCode == 0 && strings.Contains(string(res.Stdout), "TOKEN=") {
		t.Fatal("fs.never 的文件没有被盖住")
	}
	if res, _ = r.Run(context.Background(), spec("cat "+probe)); res.ExitCode == 0 && strings.Contains(string(res.Stdout), "host") {
		t.Fatal("L1 里读到了工作目录外的宿主文件")
	}
	// 3) 破坏性删除：执行前快照 + 自动回滚，宿主的文件必须回来。
	res, err = r.RunWithSnapshot(context.Background(), spec("rm -f /work/repo/*.txt && echo gone"))
	if err != nil {
		t.Fatal(err)
	}
	if !res.RolledBack {
		t.Fatalf("批量删除没有触发自动回滚：%+v", res)
	}
	raw, err := os.ReadFile(filepath.Join(work, "out.txt"))
	if err != nil || !strings.HasPrefix(string(raw), "original\n") {
		t.Fatalf("回滚后 out.txt 没恢复：%q err=%v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(work, "e.txt")); err != nil {
		t.Fatalf("回滚后 e.txt 没恢复：%v", err)
	}
	// 4) 显式回滚：改坏之后用 RunWithSnapshot 的句柄恢复原样。
	res, err = r.RunWithSnapshot(context.Background(), spec("echo hacked > out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if res.SnapshotDir == "" {
		t.Fatal("没有生成执行前快照")
	}
	if err := r.Rollback("a-1", res.SnapshotDir); err != nil {
		t.Fatalf("回滚失败：%v", err)
	}
	raw, err = os.ReadFile(filepath.Join(work, "out.txt"))
	if err != nil || strings.Contains(string(raw), "hacked") {
		t.Fatalf("显式回滚没有恢复原内容：%q err=%v", raw, err)
	}
}
