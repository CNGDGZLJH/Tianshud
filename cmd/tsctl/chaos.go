package main

// tsctl chaos：故障注入（规划书 5.4.2 节）。第 9 章的容错实验和答辩演示用它
// 在运行中的 Agent 上制造六种故障，再看出事的 Agent 是否被正确处理、其他 Agent 是否不受影响。
//
//	tsctl chaos kill   ID                 kill -9 Agent 主进程
//	tsctl chaos oom    ID                 memory.max 改成当前用量的一半（并关掉 swap），逼它 OOM
//	tsctl chaos hang   ID [--undo]        冻结 Agent 的 cgroup，不改 ACB 状态，模拟卡死
//	tsctl chaos llm    --error-rate 0.3   让模拟模型服务按比例返回 503
//	tsctl chaos rmrf   ID                 在 L1 沙箱里对 Agent 的工作目录执行 rm -rf /work/*
//	tsctl chaos daemon                    kill -9 掉 tianshud
//
// 除 llm 以外都直接操作 cgroup 和进程，需要 root。负责人：王浩（安南代为实现）。

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"tianshu/internal/acb"
)

func cmdChaos(args []string) error {
	if len(args) == 0 {
		return errors.New("chaos 需要注入类型：kill、oom、hang、llm、rmrf、daemon")
	}
	switch args[0] {
	case "kill":
		return chaosKill(args[1:])
	case "oom":
		return chaosOOM(args[1:])
	case "hang":
		return chaosHang(args[1:])
	case "llm":
		return chaosLLM(args[1:])
	case "rmrf":
		return chaosRmrf(args[1:])
	case "daemon":
		return chaosDaemon(args[1:])
	}
	return fmt.Errorf("chaos 不认识的注入类型 %q", args[0])
}

// chaosAgent 从 tianshud 取一个活着的 Agent 的 ACB。
func chaosAgent(id string) (*acb.ACB, error) {
	var list []*acb.ACB
	if err := do("GET", "/v1/agents", nil, &list); err != nil {
		return nil, fmt.Errorf("读 Agent 列表: %w", err)
	}
	for _, a := range list {
		if a.ID == id {
			if a.State == acb.Exited || a.State == acb.Failed {
				return nil, fmt.Errorf("%s 已经是终态 %s", id, a.State)
			}
			return a, nil
		}
	}
	return nil, fmt.Errorf("没有 Agent %s", id)
}

func oneID(name string, args []string) (string, []string, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "", nil, fmt.Errorf("chaos %s 需要 Agent ID", name)
	}
	return args[0], args[1:], nil
}

func chaosKill(args []string) error {
	id, _, err := oneID("kill", args)
	if err != nil {
		return err
	}
	a, err := chaosAgent(id)
	if err != nil {
		return err
	}
	if a.PID <= 0 {
		return fmt.Errorf("%s 没有主进程（pid=%d）", id, a.PID)
	}
	if err := syscall.Kill(a.PID, syscall.SIGKILL); err != nil {
		return fmt.Errorf("kill -9 %d: %w", a.PID, err)
	}
	fmt.Printf("chaos kill %s: 已向主进程 %d 发送 SIGKILL\n", id, a.PID)
	return nil
}

// memoryEvent 从 memory.events 的内容里取一个计数。
func memoryEvent(text, key string) (int64, error) {
	for _, line := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok && k == key {
			return strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		}
	}
	return 0, fmt.Errorf("memory.events 里没有 %s", key)
}

// oomLimit 是 chaos oom 写进 memory.max 的值：当前用量的一半，按页对齐，至少一页。
func oomLimit(current int64) int64 {
	const page = 4096
	l := current / 2 / page * page
	if l < page {
		l = page
	}
	return l
}

func readInt(path string) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
}

func chaosOOM(args []string) error {
	id, rest, err := oneID("oom", args)
	if err != nil {
		return err
	}
	fl := flag.NewFlagSet("chaos oom", flag.ContinueOnError)
	wait := fl.Duration("wait", 10*time.Second, "最长等多久；期间每 200ms 读一次 OOM 计数，触发就返回")
	if err := fl.Parse(rest); err != nil {
		return err
	}
	a, err := chaosAgent(id)
	if err != nil {
		return err
	}
	cg := a.CgroupPath
	cur, err := readInt(filepath.Join(cg, "memory.current"))
	if err != nil {
		return fmt.Errorf("读 %s 的 memory.current: %w", id, err)
	}
	ev, err := os.ReadFile(filepath.Join(cg, "memory.events"))
	if err != nil {
		return fmt.Errorf("读 %s 的 memory.events: %w", id, err)
	}
	before, err := memoryEvent(string(ev), "oom_kill")
	if err != nil {
		return err
	}
	// 有 swap 时内存会被换出去而不是 OOM；swap 控制器不在时忽略
	if err := os.WriteFile(filepath.Join(cg, "memory.swap.max"), []byte("0"), 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("关 %s 的 swap: %w", id, err)
	}
	// 有页缓存时 cur/2 可能只压到缓存、压不到匿名页：进程被直接回收拖慢但不被杀。
	// 按匿名页算上限，保证下一次计费就超。
	limit := oomLimit(cur)
	if st, err := os.ReadFile(filepath.Join(cg, "memory.stat")); err == nil {
		if v, ok := statValue(string(st), "anon"); ok {
			if anon, err := strconv.ParseInt(v, 10, 64); err == nil && anon > 8<<20 {
				if l := oomLimit(anon); l < limit {
					limit = l
				}
			}
		}
	}
	// 写入低于当前用量的上限时，内核先在下次计费时回收；页缓存够多时会一直
	// 直接回收（进程被拖慢但不会被杀），所以这里既要收紧上限，也要轮询而不是
	// 睡死一个固定时长——12.12 的冻结检查就是 3s 内没等到 OOM 才判失败的。
	if err := os.WriteFile(filepath.Join(cg, "memory.max"), []byte(strconv.FormatInt(limit, 10)), 0); err != nil && !errors.Is(err, unix.EBUSY) {
		return fmt.Errorf("写 %s 的 memory.max: %w", id, err)
	}
	applied, _ := readInt(filepath.Join(cg, "memory.max"))
	deadline := time.Now().Add(*wait)
	after := before
	for {
		if ev, err := os.ReadFile(filepath.Join(cg, "memory.events")); err == nil {
			after, _ = memoryEvent(string(ev), "oom_kill")
		}
		if after > before || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Printf("chaos oom %s: memory.current=%d → memory.max=%d（生效 %d），%s 内 oom_kill 增加 %d\n",
		id, cur, limit, applied, *wait, after-before)
	if after == before {
		if st, err := os.ReadFile(filepath.Join(cg, "memory.stat")); err == nil {
			for _, key := range []string{"anon", "file", "shmem"} {
				if v, ok := statValue(string(st), key); ok {
					fmt.Printf("  memory.stat %s=%s\n", key, v)
				}
			}
		}
		if ev, err := os.ReadFile(filepath.Join(cg, "memory.events")); err == nil {
			fmt.Printf("  memory.events: %s\n", strings.TrimSpace(string(ev)))
		}
	}
	return nil
}

// statValue 从 memory.stat 里取一个键的值，找不到返回 false。
func statValue(stat, key string) (string, bool) {
	for _, line := range strings.Split(stat, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == key {
			return f[1], true
		}
	}
	return "", false
}

func chaosHang(args []string) error {
	id, rest, err := oneID("hang", args)
	if err != nil {
		return err
	}
	fl := flag.NewFlagSet("chaos hang", flag.ContinueOnError)
	undo := fl.Bool("undo", false, "解冻")
	if err := fl.Parse(rest); err != nil {
		return err
	}
	a, err := chaosAgent(id)
	if err != nil {
		return err
	}
	v := "1"
	if *undo {
		v = "0"
	}
	if err := os.WriteFile(filepath.Join(a.CgroupPath, "cgroup.freeze"), []byte(v), 0); err != nil {
		return fmt.Errorf("写 %s 的 cgroup.freeze: %w", id, err)
	}
	if *undo {
		fmt.Printf("chaos hang %s: 已解冻 %s\n", id, a.CgroupPath)
		return nil
	}
	fmt.Printf("chaos hang %s: 已冻结 %s（tianshud 下一个采样周期会判 hang 转 FAILED，交监督者重启）\n", id, a.CgroupPath)
	return nil
}

func chaosLLM(args []string) error {
	fl := flag.NewFlagSet("chaos llm", flag.ContinueOnError)
	rate := fl.Float64("error-rate", 0.3, "返回 503 的比例，0 表示恢复")
	url := fl.String("url", "http://127.0.0.1:8900", "模拟模型服务的地址（configs/dev.yaml 里 mock 后端的 base_url 去掉 /v1）")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if *rate < 0 || *rate > 1 {
		return errors.New("--error-rate 要在 0 到 1 之间")
	}
	body := fmt.Sprintf(`{"error_rate": %g}`, *rate)
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Post(strings.TrimRight(*url, "/")+"/chaos", "application/json", strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("设置模拟服务的错误率: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("模拟服务返回 %d: %s", resp.StatusCode, bytes.TrimSpace(out))
	}
	fmt.Printf("chaos llm: 模拟服务 %s 之后 %.0f%% 的请求返回 503\n", *url, *rate*100)
	return nil
}

// treeHash 是目录树的指纹：相对路径、类型、权限和文件内容。用来证明 rm -rf 前后宿主目录没变。
func treeHash(root string) (string, int, error) {
	h := sha256.New()
	n := 0
	var names []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		names = append(names, p)
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	sort.Strings(names)
	for _, p := range names {
		info, err := os.Lstat(p)
		if err != nil {
			return "", 0, err
		}
		rel, _ := filepath.Rel(root, p)
		_, _ = fmt.Fprintf(h, "%s\x00%v\x00", rel, info.Mode()) // 写 hash 不会出错
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return "", 0, err
			}
			h.Write(b)
			n++
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16], n, nil
}

// rmrfArgs 是 chaos rmrf 起沙箱的 bwrap 参数：各种命名空间、去掉全部能力，
// Agent 的工作目录只读挂成 /work（openEuler 24.03 的 bubblewrap 0.8 没有 overlay，
// 写入不会落到宿主目录），然后执行 rm -rf /work/*。
func rmrfArgs(workdir string) []string {
	return []string{
		"--unshare-all", "--die-with-parent", "--new-session", "--cap-drop", "ALL", "--clearenv",
		"--ro-bind", "/usr", "/usr", "--symlink", "usr/lib64", "/lib64", "--symlink", "usr/lib", "/lib",
		"--symlink", "usr/bin", "/bin", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp",
		"--ro-bind", workdir, "/work", "--chdir", "/work", "--setenv", "PATH", "/usr/bin",
		"--", "/bin/sh", "-c", "rm -rf /work/* /work/.[!.]* 2>&1; echo \"rm 退出码 $?\"",
	}
}

func chaosRmrf(args []string) error {
	id, _, err := oneID("rmrf", args)
	if err != nil {
		return err
	}
	a, err := chaosAgent(id)
	if err != nil {
		return err
	}
	if a.Workdir == "" {
		return fmt.Errorf("%s 没有工作目录", id)
	}
	before, files, err := treeHash(a.Workdir)
	if err != nil {
		return fmt.Errorf("记录 %s 工作目录的指纹: %w", id, err)
	}
	cmd := exec.Command("/usr/bin/bwrap", rmrfArgs(a.Workdir)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("在沙箱里执行 rm -rf: %w: %s", err, out)
	}
	after, left, err := treeHash(a.Workdir)
	if err != nil {
		return fmt.Errorf("复核 %s 工作目录: %w", id, err)
	}
	last := strings.TrimSpace(string(out))
	if i := strings.LastIndex(last, "\n"); i >= 0 {
		last = last[i+1:]
	}
	fmt.Printf("chaos rmrf %s: 沙箱里执行 rm -rf /work/*（%s）；宿主目录 %s 指纹 %s → %s，文件 %d → %d\n",
		id, last, a.Workdir, before, after, files, left)
	if before != after {
		return errors.New("宿主工作目录被改动了")
	}
	return nil
}

// daemonPID 通过 SO_PEERCRED 取监听这个 Unix socket 的进程号，不靠进程名猜。
func daemonPID(sock string) (int, error) {
	c, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return 0, fmt.Errorf("连接 %s: %w", sock, err)
	}
	defer func() { _ = c.Close() }()
	raw, err := c.(*net.UnixConn).SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if credErr != nil {
		return 0, fmt.Errorf("读对端凭据: %w", credErr)
	}
	return int(cred.Pid), nil
}

func chaosDaemon(args []string) error {
	if len(args) != 0 {
		return errors.New("chaos daemon 不带参数")
	}
	pid, err := daemonPID(sockPath)
	if err != nil {
		return err
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		return fmt.Errorf("kill -9 tianshud（%d）: %w", pid, err)
	}
	fmt.Printf("chaos daemon: 已向 tianshud（pid %d，监听 %s）发送 SIGKILL\n", pid, sockPath)
	return nil
}
