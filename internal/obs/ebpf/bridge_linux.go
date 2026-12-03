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
	"sync"
	"time"

	"tianshu/internal/acb"
	"tianshu/internal/obs"
)

// Bridge 把已经由 tsbpf load 固定在 Pin 下的 eBPF 程序接到 tianshud 上（规划书 8.7 节「ring buffer 送到 tianshud」）：
//   - 每隔 Interval 对一次账：活着的 Agent 的 cgroup 加进两张 managed 表，终态的移出；
//   - 启动时把能力表 fs.never 里的路径填进 deny_inode，network.egress 里的地址解析成 IPv4 填进 allow_v4；
//   - 两个 ring buffer 里的事件翻译成 kernel.* 事件发到 Hub（cgroup id 换成 Agent ID）；
//     LSM 的拒绝设了 Audit 时经审计日志写下再广播；
//   - Watch 登记的工具调用 cgroup 也受管，其中的事件带上 Agent 和调用号（data.call），任务树据此认领进程。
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
	// Audit 设了时，LSM 的拒绝先写进审计日志再广播（obs.ToolAudit.RecordEvent），没设就只发到 Hub。
	Audit func(obs.Event) error

	mu         sync.Mutex
	owners     map[uint64]owner // cgroup id → 归属；Agent 退出、调用结束后保留，迟到的事件还能认出
	calls      map[string]uint64
	managed    *Map
	obsManaged *Map
}

// owner 是一个受管 cgroup 的归属：Agent 自己的 cgroup，或某次工具调用的 cgroup。
type owner struct{ agent, call string }

// Watch 把一次工具调用的 cgroup（绝对路径）加进受管表，其中进程的事件带上 agent 和 call。
func (b *Bridge) Watch(cgroupPath, agent, call string) error {
	id, err := CgroupID(cgroupPath)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.managed == nil {
		return errors.New("ebpf: Bridge 还没启动")
	}
	if err := b.managed.Update(u64(id), one); err != nil {
		return err
	}
	if err := b.obsManaged.Update(u64(id), one); err != nil {
		_ = b.managed.Delete(u64(id))
		return err
	}
	b.owners[id] = owner{agent, call}
	b.calls[call] = id
	return nil
}

// Unwatch 把调用的 cgroup 移出受管表（归属留着，给迟到的事件用）。
func (b *Bridge) Unwatch(call string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id, ok := b.calls[call]
	if !ok {
		return
	}
	delete(b.calls, call)
	_ = b.managed.Delete(u64(id))
	_ = b.obsManaged.Delete(u64(id))
}

func (b *Bridge) owner(cg uint64) owner {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.owners[cg]
}

func (b *Bridge) publish(e obs.Event, cg uint64, lsm bool) {
	o := b.owner(cg)
	e.Agent = o.agent
	if o.call != "" {
		e.Data["call"] = o.call
	}
	if lsm && b.Audit != nil {
		if err := b.Audit(e); err != nil {
			slog.Error("ebpf: 写审计日志", "err", err)
		}
		return
	}
	b.Hub.Publish(e)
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
	b.mu.Lock()
	b.owners, b.calls, b.managed, b.obsManaged = map[uint64]owner{}, map[string]uint64{}, managed, obsManaged
	b.mu.Unlock()
	go func() {
		defer closeAll()
		defer func() { _ = lsmRB.Close(); _ = obsRB.Close() }()
		owned := map[string]uint64{} // 已加进 managed 的 Agent
		next := time.Now()
		for ctx.Err() == nil {
			if time.Now().After(next) {
				b.reconcile(owned)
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
					b.publish(obs.Event{Kind: "kernel." + KindName(true, e.Kind), Data: data}, e.Cgroup, true)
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
					b.publish(obs.Event{Kind: "kernel." + KindName(false, e.Kind), Data: data}, e.Cgroup, false)
				}
			})
		}
	}()
	return nil
}

// reconcile 让 managed 表和 ACB 一致：活着的 Agent 加进来，终态的、消失的移出去。
func (b *Bridge) reconcile(owned map[string]uint64) {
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
		b.mu.Lock()
		if b.managed.Update(u64(id), one) == nil && b.obsManaged.Update(u64(id), one) == nil {
			owned[a.ID], b.owners[id] = id, owner{agent: a.ID}
		}
		b.mu.Unlock()
	}
	for agent, id := range owned {
		if !alive[agent] {
			b.mu.Lock()
			_ = b.managed.Delete(u64(id))
			_ = b.obsManaged.Delete(u64(id))
			b.mu.Unlock()
			delete(owned, agent) // owners 里的名字留着，迟到的事件还能认出是谁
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
