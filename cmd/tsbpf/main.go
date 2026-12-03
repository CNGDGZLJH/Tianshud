// tsbpf：加载 eBPF 拦截和观测程序、维护它们的表、看事件（规划书 8.3、8.7 节）。需要 root。
//
//	tsbpf load   [-objdir bpf/build]     加载并挂接 lsm_tianshu、obs 两个程序（先 make bpf）
//	tsbpf unload                         卸载
//	tsbpf manage   CGROUP_DIR...         让拦截和观测对这些 cgroup 生效（例如 /sys/fs/cgroup/tianshu/a-3）
//	tsbpf unmanage CGROUP_DIR...
//	tsbpf deny  PATH...                  受管 cgroup 里禁止打开这些文件（目录连同下面全部）
//	tsbpf allow IPv4...                  受管 cgroup 里允许连这些地址（其余 IPv4、全部 IPv6 都拒绝）
//	tsbpf watch [-for 10s]               每行一个 JSON 打印拒绝记录和观测事件，cgroup 换成 Agent ID
//
// 全局参数 -pin 指定 bpffs 目录（默认 /sys/fs/bpf/tianshu）。负责人：王浩（安南代为实现）。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"tianshu/internal/obs/ebpf"
)

var pin string

func main() {
	flag.StringVar(&pin, "pin", ebpf.DefaultPin, "bpffs 目录")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "用法: tsbpf [-pin DIR] load [-objdir bpf/build] | unload | manage|unmanage CGROUP... | deny PATH... | allow IPv4... | watch [-for 10s]")
	}
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(args[0], args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "tsbpf:", err)
		os.Exit(1)
	}
}

func lsmDir() string { return filepath.Join(pin, "lsm") }
func obsDir() string { return filepath.Join(pin, "obs") }

func openMap(dir, name string) (*ebpf.Map, error) {
	return (&ebpf.Program{Dir: dir}).Map(name)
}

func run(cmd string, args []string) error {
	switch cmd {
	case "load":
		fl := flag.NewFlagSet("load", flag.ExitOnError)
		objdir := fl.String("objdir", "bpf/build", "make bpf 生成的 .bpf.o 所在目录")
		_ = fl.Parse(args)
		if _, err := ebpf.Load(filepath.Join(*objdir, "lsm_tianshu.bpf.o"), lsmDir()); err != nil {
			return err
		}
		if _, err := ebpf.Load(filepath.Join(*objdir, "obs.bpf.o"), obsDir()); err != nil {
			_ = (&ebpf.Program{Dir: lsmDir()}).Unload()
			return err
		}
		fmt.Printf("已加载并挂接，固定在 %s\n", pin)
	case "unload":
		for _, d := range []string{lsmDir(), obsDir()} {
			if err := (&ebpf.Program{Dir: d}).Unload(); err != nil {
				return err
			}
		}
		_ = os.Remove(pin)
		fmt.Println("已卸载")
	case "manage", "unmanage":
		for _, d := range []string{lsmDir(), obsDir()} {
			m, err := openMap(d, "managed")
			if err != nil {
				return err
			}
			for _, cg := range args {
				if err := ebpf.Manage(m, cg, cmd == "manage"); err != nil {
					_ = m.Close()
					return err
				}
			}
			_ = m.Close()
		}
		fmt.Printf("%s %d 个 cgroup\n", cmd, len(args))
	case "deny":
		m, err := openMap(lsmDir(), "deny_inode")
		if err != nil {
			return err
		}
		defer func() { _ = m.Close() }()
		for _, p := range args {
			n, err := ebpf.Deny(m, p)
			if err != nil {
				return err
			}
			fmt.Printf("禁止 %s（%d 项）\n", p, n)
		}
	case "allow":
		m, err := openMap(lsmDir(), "allow_v4")
		if err != nil {
			return err
		}
		defer func() { _ = m.Close() }()
		for _, a := range args {
			ip := net.ParseIP(a)
			if ip == nil {
				return fmt.Errorf("%q 不是 IP 地址", a)
			}
			if err := ebpf.AllowV4(m, ip); err != nil {
				return err
			}
		}
		fmt.Printf("放行 %d 个地址\n", len(args))
	case "watch":
		fl := flag.NewFlagSet("watch", flag.ExitOnError)
		dur := fl.Duration("for", 0, "看多久，0 表示直到 Ctrl-C")
		_ = fl.Parse(args)
		return watch(*dur)
	default:
		flag.Usage()
		os.Exit(2)
	}
	return nil
}

// agentOf 把 cgroup id 换成 /sys/fs/cgroup/tianshu 下的目录名（Agent ID）。
func agentOf(cache map[uint64]string, id uint64) string {
	if a, ok := cache[id]; ok {
		return a
	}
	dirs, _ := filepath.Glob("/sys/fs/cgroup/tianshu/*")
	for _, d := range dirs {
		if cid, err := ebpf.CgroupID(d); err == nil {
			cache[cid] = filepath.Base(d)
		}
	}
	return cache[id]
}

func watch(dur time.Duration) error {
	open := func(dir, name string) (*ebpf.RingBuf, error) {
		m, err := openMap(dir, name)
		if err != nil {
			return nil, err
		}
		return ebpf.OpenRingBuf(m)
	}
	lsm, err := open(lsmDir(), "lsm_events")
	if err != nil {
		return err
	}
	defer func() { _ = lsm.Close() }()
	obs, err := open(obsDir(), "obs_events")
	if err != nil {
		return err
	}
	defer func() { _ = obs.Close() }()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	var end <-chan time.Time
	if dur > 0 {
		end = time.After(dur)
	}
	enc := json.NewEncoder(os.Stdout)
	cache := map[uint64]string{}
	emit := func(lsmEv bool, kind uint32, cg uint64, ev any) {
		_ = enc.Encode(map[string]any{"kind": ebpf.KindName(lsmEv, kind), "agent": agentOf(cache, cg), "event": ev})
	}
	for {
		select {
		case <-stop:
			return nil
		case <-end:
			return nil
		default:
		}
		if _, err := obs.Wait(200 * time.Millisecond); err != nil {
			return err
		}
		lsm.Drain(func(b []byte) {
			if e, err := ebpf.DecodeLSM(b); err == nil {
				emit(true, e.Kind, e.Cgroup, e)
			}
		})
		obs.Drain(func(b []byte) {
			if e, err := ebpf.DecodeObs(b); err == nil {
				emit(false, e.Kind, e.Cgroup, e)
			}
		})
	}
}
