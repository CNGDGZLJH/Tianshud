package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// VMPool 是 L3 的快照池（规划书 5.3 节、5.5 节第 7 步）：冷启动一台 VM，等 tsagent 就绪后打「金快照」；
// 之后每台 VM 都用新的 Firecracker 进程从金快照恢复，各有自己的目录、API 套接字和 vsock
// （恢复时用 vsock_override 换掉快照里的 vsock 路径，不需要 jailer）。后台按 Size 把池补满，
// Acquire 优先拿池里已恢复好的，池空时现场从快照恢复，不再冷启动。
//
// 根盘只读、所有 VM 共用；guest 的 /work 和 /tmp 是 tmpfs（tsagent 作 PID 1 时挂上），
// 写入都在 guest 内存里，所以 VM 快照就是完整的检查点，回滚用 Rollback。
type VMPool struct {
	Firecracker string // firecracker 二进制的绝对路径
	Kernel      string // guest 内核 vmlinux 的绝对路径
	RootFS      string // make rootfs 做的只读根盘的绝对路径
	Dir         string // 宿主私有的工作目录：金快照和每台 VM 的目录都放在这下面
	Size        int    // 池里常备几台已恢复的 VM，0 表示不预热
	MemMiB      int    // 默认 256
	VCPUs       int    // 默认 1
	BootArgs    string // 默认见 defaultBootArgs

	golden  string
	ready   chan *VM
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	seq     atomic.Int64
	started bool

	ColdBoots, Restores, Hits, Misses atomic.Int64 // 统计：冷启动、从快照恢复、池命中、池空现场恢复的次数
}

const defaultBootArgs = "console=ttyS0 reboot=k panic=1 pci=off root=/dev/vda ro init=/sbin/tsagent"

// VM 是池里的一台 microVM。VSock 是宿主连 tsagent 用的 Unix 套接字，回滚后路径不变。
type VM struct {
	Dir      string
	API      FirecrackerAPI
	VSock    string
	Snap     *GuestSnapshots // 这台 VM 的执行前快照，交给 GuestExecRunner.Snapshots
	Restored bool            // 从快照恢复的（否则是冷启动）
	Ready    time.Duration   // 从起 Firecracker 到 tsagent 应答 ping

	bin  string // firecracker 二进制
	cmd  *exec.Cmd
	done chan error
}

// ColdBoot 用配置文件冷启动一台 VM，等到 tsagent 应答。
func (p *VMPool) ColdBoot(ctx context.Context) (*VM, error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	vm, err := p.newVM()
	if err != nil {
		return nil, err
	}
	mem, cpus, args := p.MemMiB, p.VCPUs, p.BootArgs
	if mem <= 0 {
		mem = 256
	}
	if cpus <= 0 {
		cpus = 1
	}
	if args == "" {
		args = defaultBootArgs
	}
	cfg := map[string]any{
		"boot-source":    map[string]any{"kernel_image_path": p.Kernel, "boot_args": args},
		"drives":         []map[string]any{{"drive_id": "root", "path_on_host": p.RootFS, "is_root_device": true, "is_read_only": true}},
		"machine-config": map[string]int{"vcpu_count": cpus, "mem_size_mib": mem},
		"vsock":          map[string]any{"guest_cid": 3, "uds_path": vm.VSock},
	}
	data, err := json.Marshal(cfg)
	if err == nil {
		err = os.WriteFile(filepath.Join(vm.Dir, "boot.json"), data, 0o600)
	}
	if err != nil {
		_ = vm.Stop()
		return nil, fmt.Errorf("sandbox: 写 VM 配置: %w", err)
	}
	start := time.Now()
	if err := vm.launch("--config-file", filepath.Join(vm.Dir, "boot.json")); err != nil {
		_ = vm.Stop()
		return nil, err
	}
	if err := vm.waitReady(ctx); err != nil {
		_ = vm.Stop()
		return nil, err
	}
	vm.Ready = time.Since(start)
	p.ColdBoots.Add(1)
	return vm, nil
}

// BuildGolden 冷启动一台 VM，tsagent 就绪后暂停、打完整快照作金快照，然后关掉这台 VM。
func (p *VMPool) BuildGolden(ctx context.Context) error {
	vm, err := p.ColdBoot(ctx)
	if err != nil {
		return fmt.Errorf("sandbox: 冷启动金快照用的 VM: %w", err)
	}
	defer func() { _ = vm.Stop() }()
	if err := vm.API.Pause(ctx); err != nil {
		return fmt.Errorf("sandbox: 暂停金快照 VM: %w", err)
	}
	dir, err := vm.API.SavePaused(ctx, p.Dir)
	if err != nil {
		return fmt.Errorf("sandbox: 保存金快照: %w", err)
	}
	p.golden = dir
	return nil
}

// Golden 是金快照的目录，还没做时为空。
func (p *VMPool) Golden() string { return p.golden }

// Restore 起一个新的 Firecracker 进程，从快照目录恢复一台 VM，等到 tsagent 应答。
func (p *VMPool) Restore(ctx context.Context, snapshot string) (*VM, error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	vm, err := p.newVM()
	if err != nil {
		return nil, err
	}
	start := time.Now()
	if err := vm.restoreFrom(ctx, snapshot); err != nil {
		_ = vm.Stop()
		return nil, err
	}
	vm.Ready = time.Since(start)
	vm.Restored = true
	p.Restores.Add(1)
	return vm, nil
}

// Start 做金快照（还没做时），再起后台补池。ctx 取消或 Close 时停止补池。
func (p *VMPool) Start(ctx context.Context) error {
	if p.started {
		return errors.New("sandbox: 快照池已经启动")
	}
	if p.golden == "" {
		if err := p.BuildGolden(ctx); err != nil {
			return err
		}
	}
	p.started = true
	p.ready = make(chan *VM, max(p.Size, 0))
	if p.Size <= 0 {
		return nil
	}
	ctx, p.cancel = context.WithCancel(ctx)
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		for ctx.Err() == nil {
			vm, err := p.Restore(ctx, p.golden)
			if err != nil {
				if ctx.Err() == nil {
					fmt.Fprintf(os.Stderr, "sandbox: 补池时恢复 VM 失败: %v\n", err)
					time.Sleep(time.Second)
				}
				continue
			}
			select {
			case p.ready <- vm:
			case <-ctx.Done():
				_ = vm.Stop()
			}
		}
	}()
	return nil
}

// Acquire 拿一台可用的 VM：池里有就直接给（命中），池空就现场从金快照恢复（未命中）。用完调 Release。
func (p *VMPool) Acquire(ctx context.Context) (*VM, error) {
	if !p.started {
		return nil, errors.New("sandbox: 快照池还没启动")
	}
	select {
	case vm := <-p.ready:
		p.Hits.Add(1)
		return vm, nil
	default:
	}
	p.Misses.Add(1)
	return p.Restore(ctx, p.golden)
}

// Release 销毁一台 VM（规划书：用完就扔，不复用）。
func (p *VMPool) Release(vm *VM) error { return vm.Stop() }

// Rollback 把 VM 换回某个快照（通常是 GuestExecRunner 执行前打的那个）：关掉原来的 Firecracker，
// 用新进程从快照恢复，API 套接字和 vsock 路径不变，原来登记的执行器照常可用。
func (p *VMPool) Rollback(ctx context.Context, vm *VM, snapshot string) error {
	vm.kill()
	if err := vm.restoreFrom(ctx, snapshot); err != nil {
		return fmt.Errorf("sandbox: 回滚到 %s: %w", snapshot, err)
	}
	vm.Snap.mu.Lock()
	vm.Snap.resumeError = nil
	vm.Snap.mu.Unlock()
	return nil
}

// Close 停止补池并销毁池里还没被拿走的 VM。
func (p *VMPool) Close() error {
	if p.cancel != nil {
		p.cancel()
	}
	p.wg.Wait()
	var errs []error
	if p.ready != nil {
		for {
			select {
			case vm := <-p.ready:
				errs = append(errs, vm.Stop())
				continue
			default:
			}
			break
		}
	}
	return errors.Join(errs...)
}

func (p *VMPool) check() error {
	for _, f := range []string{p.Firecracker, p.Kernel, p.RootFS, p.Dir} {
		if !filepath.IsAbs(f) {
			return errors.New("sandbox: 快照池需要 Firecracker、内核、根盘和工作目录的绝对路径")
		}
	}
	return nil
}

func (p *VMPool) newVM() (*VM, error) {
	dir := filepath.Join(p.Dir, "vm-"+strconv.FormatInt(p.seq.Add(1), 10))
	if err := os.MkdirAll(filepath.Join(dir, "snapshots"), 0o700); err != nil {
		return nil, fmt.Errorf("sandbox: 建 VM 目录: %w", err)
	}
	vm := &VM{Dir: dir, API: FirecrackerAPI{Socket: filepath.Join(dir, "api.sock")}, VSock: filepath.Join(dir, "v.sock"), bin: p.Firecracker}
	vm.Snap = &GuestSnapshots{API: vm.API, Directory: filepath.Join(dir, "snapshots")}
	return vm, nil
}

// launch 起 Firecracker 进程，串口输出写进 console.log。
func (vm *VM) launch(args ...string) error {
	for _, s := range []string{vm.API.Socket, vm.VSock} {
		if err := os.Remove(s); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("sandbox: 清理旧套接字: %w", err)
		}
	}
	log, err := os.OpenFile(filepath.Join(vm.Dir, "console.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("sandbox: 打开串口日志: %w", err)
	}
	defer func() { _ = log.Close() }()
	cmd := exec.Command(vm.bin, append([]string{"--api-sock", vm.API.Socket}, args...)...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = vm.Dir, log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("sandbox: 启动 Firecracker: %w", err)
	}
	vm.cmd, vm.done = cmd, make(chan error, 1)
	go func(c *exec.Cmd, done chan error) { done <- c.Wait() }(cmd, vm.done)
	return nil
}

// restoreFrom 起一个只带 API 套接字的 Firecracker，加载快照并把 vsock 换成这台 VM 自己的路径。
func (vm *VM) restoreFrom(ctx context.Context, snapshot string) error {
	if err := vm.launch(); err != nil {
		return err
	}
	if err := vm.waitAPI(ctx); err != nil {
		return err
	}
	if err := vm.API.RestoreWithVSock(ctx, snapshot, vm.VSock); err != nil {
		return err
	}
	return vm.waitReady(ctx)
}

func (vm *VM) waitAPI(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		if c, err := net.Dial("unix", vm.API.Socket); err == nil {
			return c.Close()
		}
		select {
		case err := <-vm.done:
			vm.done <- err
			return fmt.Errorf("sandbox: Firecracker 提前退出: %v", err)
		case <-ctx.Done():
			return fmt.Errorf("sandbox: 等 Firecracker API 套接字: %w", ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// waitReady 反复 ping tsagent，直到应答或超时（20 秒）。
func (vm *VM) waitReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		one, stop := context.WithTimeout(ctx, time.Second)
		err := GuestPing(one, vm.VSock)
		stop()
		if err == nil {
			return nil
		}
		select {
		case e := <-vm.done:
			vm.done <- e
			return fmt.Errorf("sandbox: VM 在 tsagent 就绪前退出（%v），见 %s", e, filepath.Join(vm.Dir, "console.log"))
		case <-ctx.Done():
			return fmt.Errorf("sandbox: 等 tsagent 就绪: %w（最后一次：%v），见 %s", ctx.Err(), err, filepath.Join(vm.Dir, "console.log"))
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// kill 结束 Firecracker 进程并等它退出，不删目录。
func (vm *VM) kill() {
	if vm.cmd == nil || vm.cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-vm.cmd.Process.Pid, syscall.SIGKILL)
	exitErr := <-vm.done // 被 SIGKILL 结束时 Wait 必然报 signal: killed，不用看
	vm.cmd = nil
	_ = exitErr
}

// Stop 结束 VM 并删掉它的目录（含它的执行前快照）。
func (vm *VM) Stop() error {
	vm.kill()
	if err := os.RemoveAll(vm.Dir); err != nil {
		return fmt.Errorf("sandbox: 删除 VM 目录: %w", err)
	}
	return nil
}

// Idle 是池里已恢复好、还没被拿走的 VM 台数。
func (p *VMPool) Idle() int { return len(p.ready) }

// PID 是这台 VM 的 Firecracker 进程号（量内存用），没在运行时为 0。
func (vm *VM) PID() int {
	if vm.cmd == nil || vm.cmd.Process == nil {
		return 0
	}
	return vm.cmd.Process.Pid
}
