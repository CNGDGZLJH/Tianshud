//go:build linux

package ebpf

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/obs"
)

// Bridge 把已经由 tsbpf load 固定在 Pin 下的 eBPF 程序接到 tianshud 上（规划书 8.7 节「ring buffer 送到 tianshud」）：
//   - 每隔 Interval 对一次账：活着的 Agent 的 cgroup 加进两张 managed 表，终态的移出；
//   - 启动时把能力表 fs.never 里的路径填进 deny_inode，network.egress 里的地址解析成 IPv4 填进 allow_v4；
//   - 两个 ring buffer 里的事件翻译成 kernel.* 事件发到 Hub（cgroup id 换成 Agent ID）。
//
// 表是全局的：deny_inode 和 allow_v4 取全部角色的并集（never 本来就是谁都不许，egress 放宽到任一角色允许的地址）。
type Bridge struct {
	Pin      string
	Hub      *obs.Hub
	List     func() ([]*acb.ACB, error) // 服务端的 ACB 列表
	Never    []string                   // 能力表 fs.never 的并集
	Egress   []string                   // 能力表 network.egress 的并集（主机名或 IPv4）
	Interval time.Duration
	Home     string // 展开 never 里的 ~，默认取 $HOME
}

// Start 打开表和 ring buffer，填好禁止、放行表，后台对账和转发事件，直到 ctx 结束。
func (b *Bridge) Start(ctx context.Context) error {
	lsm, obsP := &Program{Dir: filepath.Join(b.Pin, "lsm")}, &Program{Dir: filepath.Join(b.Pin, "obs")}
	var maps []*Map
	open := func(p *Program, name string) (*Map, error) {
		m, err := p.Map(name)
		if err == nil {
			maps = append(maps, m)
		}
		return m, err
	}
	closeAll := func() {
		for _, m := range maps {
			_ = m.Close()
		}
	}
	var err error
	var managed, obsManaged, deny, allow, lsmEv, obsEv *Map
	for _, x := range []struct {
		p    *Program
		name string
		dst  **Map
	}{{lsm, "managed", &managed}, {obsP, "managed", &obsManaged}, {lsm, "deny_inode", &deny},
		{lsm, "allow_v4", &allow}, {lsm, "lsm_events", &lsmEv}, {obsP, "obs_events", &obsEv}} {
		if *x.dst, err = open(x.p, x.name); err != nil {
			closeAll()
			return fmt.Errorf("ebpf: 打开 %s 下的表（先 tsbpf -pin %s load）: %w", b.Pin, b.Pin, err)
		}
	}
	lsmRB, err := OpenRingBuf(lsmEv)
	if err != nil {
		closeAll()
		return err
	}
	obsRB, err := OpenRingBuf(obsEv)
	if err != nil {
		_ = lsmRB.Close()
		closeAll()
		return err
	}
	if err := b.fillTables(deny, allow); err != nil {
		_ = lsmRB.Close()
		_ = obsRB.Close()
		closeAll()
		return err
	}
	if b.Interval <= 0 {
		b.Interval = 500 * time.Millisecond
	}
	go func() {
		defer closeAll()
		defer func() { _ = lsmRB.Close(); _ = obsRB.Close() }()
		cg := map[uint64]string{}    // cgroup id → Agent
		owned := map[string]uint64{} // 已加进 managed 的 Agent
		next := time.Now()
		for ctx.Err() == nil {
			if time.Now().After(next) {
				b.reconcile(managed, obsManaged, cg, owned)
				next = time.Now().Add(b.Interval)
			}
			if _, err := obsRB.Wait(100 * time.Millisecond); err != nil {
				slog.Warn("ebpf: 等观测事件", "err", err)
			}
			lsmRB.Drain(func(raw []byte) {
				if e, err := DecodeLSM(raw); err == nil {
					data := map[string]any{"pid": e.PID, "comm": e.Comm, "layer": "ebpf-lsm"}
					if e.Kind == LSMFile {
						data["dev"], data["ino"] = e.Dev, e.Ino
					} else {
						data["family"], data["addr"], data["port"] = e.Family, e.Addr, e.Port
					}
					b.Hub.Publish(obs.Event{Kind: "kernel." + KindName(true, e.Kind), Agent: cg[e.Cgroup], Data: data})
				}
			})
			obsRB.Drain(func(raw []byte) {
				if e, err := DecodeObs(raw); err == nil {
					data := map[string]any{"pid": e.PID, "comm": e.Comm}
					switch e.Kind {
					case ObsExec:
						data["path"] = e.Path
					case ObsExit:
						data["exit_code"], data["signal"] = e.Val>>8&0xff, e.Val&0x7f
					case ObsOpenWrite:
						data["path"], data["flags"] = e.Path, e.Val
					}
					b.Hub.Publish(obs.Event{Kind: "kernel." + KindName(false, e.Kind), Agent: cg[e.Cgroup], Data: data})
				}
			})
		}
	}()
	return nil
}

// reconcile 让 managed 表和 ACB 一致：活着的 Agent 加进来，终态的、消失的移出去。
func (b *Bridge) reconcile(managed, obsManaged *Map, cg map[uint64]string, owned map[string]uint64) {
	list, err := b.List()
	if err != nil {
		slog.Warn("ebpf: 读 Agent 列表", "err", err)
		return
	}
	alive := map[string]bool{}
	for _, a := range list {
		if a.CgroupPath == "" || a.State == acb.Exited || a.State == acb.Failed {
			continue
		}
		id, err := CgroupID(a.CgroupPath)
		if err != nil {
			continue // cgroup 还没建好或已删
		}
		alive[a.ID] = true
		if owned[a.ID] == id {
			continue
		}
		if managed.Update(u64(id), one) == nil && obsManaged.Update(u64(id), one) == nil {
			owned[a.ID], cg[id] = id, a.ID
		}
	}
	for agent, id := range owned {
		if !alive[agent] {
			_ = managed.Delete(u64(id))
			_ = obsManaged.Delete(u64(id))
			delete(owned, agent) // cg 里的名字留着，迟到的事件还能认出是谁
		}
	}
}

// fillTables 把 never 展开进 deny_inode，egress 解析进 allow_v4。glob（含 *）和不存在的路径跳过。
func (b *Bridge) fillTables(deny, allow *Map) error {
	home := b.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	denied := 0
	for _, p := range b.Never {
		if strings.Contains(p, "*") {
			continue // **/.env 这类按名字匹配的规则 inode 表表达不了，留给 Runtime 层和 L1
		}
		if rest, ok := strings.CutPrefix(p, "~"); ok {
			p = home + rest
		}
		if !filepath.IsAbs(p) {
			continue
		}
		n, err := Deny(deny, p)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		denied += n
	}
	allowed := 0
	for _, h := range b.Egress {
		ips, err := net.LookupIP(h)
		if err != nil {
			slog.Warn("ebpf: 解析出网地址", "host", h, "err", err)
			continue
		}
		for _, ip := range ips {
			if ip.To4() != nil && AllowV4(allow, ip) == nil {
				allowed++
			}
		}
	}
	slog.Info("ebpf: 已接上内核拦截与观测", "pin", b.Pin, "deny_inodes", denied, "allow_v4", allowed)
	return nil
}
