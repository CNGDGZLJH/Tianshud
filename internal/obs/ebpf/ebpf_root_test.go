//go:build linux

package ebpf

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestLSMAndObsOnKernel 真加载 bpf/build 下的两个程序：受管 cgroup 里读被禁的文件、连没放行的地址都被拒绝，
// 观测探针记下 exec、写打开和退出。要 root、bpftool、BPF LSM 已启用，并先 make bpf；
// 设 TIANSHU_TEST_BPF=1 才跑（openEuler 上必须跑）。
func TestLSMAndObsOnKernel(t *testing.T) {
	if os.Getenv("TIANSHU_TEST_BPF") != "1" {
		t.Skip("设 TIANSHU_TEST_BPF=1 才运行")
	}
	if os.Geteuid() != 0 {
		t.Skip("需要 root")
	}
	build, _ := filepath.Abs("../../../bpf/build")
	pin := fmt.Sprintf("/sys/fs/bpf/tianshu-gotest-%d", os.Getpid())
	lsm, err := Load(filepath.Join(build, "lsm_tianshu.bpf.o"), pin+"/lsm")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lsm.Unload(); _ = os.Remove(pin) }()
	obs, err := Load(filepath.Join(build, "obs.bpf.o"), pin+"/obs")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = obs.Unload() }()
	open := func(p *Program, name string) *Map {
		m, err := p.Map(name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Close() })
		return m
	}
	managed, deny, allow := open(lsm, "managed"), open(lsm, "deny_inode"), open(lsm, "allow_v4")
	obsManaged := open(obs, "managed")
	lsmRB, err := OpenRingBuf(open(lsm, "lsm_events"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lsmRB.Close() }()
	obsRB, err := OpenRingBuf(open(obs, "obs_events"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = obsRB.Close() }()

	cg := fmt.Sprintf("/sys/fs/cgroup/tianshu-bpftest-%d", os.Getpid())
	if err := os.Mkdir(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(cg) }()
	cgID, _ := CgroupID(cg)
	for _, m := range []*Map{managed, obsManaged} {
		if err := Manage(m, cg, true); err != nil {
			t.Fatal(err)
		}
	}
	cgFD, err := syscall.Open(cg, syscall.O_DIRECTORY|syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(cgFD) }()
	// inCg 在受管 cgroup 里运行命令（clone 时直接进 cgroup，没有竞争窗口）
	inCg := func(name string, args ...string) (string, error) {
		c := exec.Command(name, args...)
		c.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: cgFD}
		out, err := c.CombinedOutput()
		return string(out), err
	}

	// 1. 文件：假的 ~/.ssh 目录整个禁止
	home := t.TempDir()
	key := filepath.Join(home, ".ssh", "id_rsa")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("FAKE-KEY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := Deny(deny, filepath.Join(home, ".ssh")); err != nil || n != 2 {
		t.Fatalf("Deny = %d, %v", n, err)
	}
	if out, err := exec.Command("cat", key).CombinedOutput(); err != nil || !strings.Contains(string(out), "FAKE-KEY") {
		t.Fatalf("cgroup 外应当读得到：%v %s", err, out)
	}
	if out, err := inCg("cat", key); err == nil || !strings.Contains(out, "Operation not permitted") {
		t.Fatalf("受管 cgroup 里应当被拒：%v %s", err, out)
	}

	// 2. 连接：没放行时拒绝，放行 127.0.0.1 后能连
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	py := fmt.Sprintf("import socket; socket.create_connection(('127.0.0.1', %d), 2); print('connected')", port)
	if out, err := inCg("python3", "-c", py); err == nil || !strings.Contains(out, "PermissionError") {
		t.Fatalf("没放行时应当拒绝连接：%v %s", err, out)
	}
	// 不 connect、直接 sendto 的 UDP 也要拦（12.16 补审：以前只挂了 socket_connect）
	uconn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = uconn.Close() }()
	uport := uconn.LocalAddr().(*net.UDPAddr).Port
	udp := fmt.Sprintf("import socket; s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.sendto(b'FAKE-KEY', ('127.0.0.1', %d)); print('sent')", uport)
	if out, err := inCg("python3", "-c", udp); err == nil || !strings.Contains(out, "PermissionError") {
		t.Fatalf("没放行时 UDP sendto 应当被拒：%v %s", err, out)
	}
	_ = uconn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if n, _, err := uconn.ReadFrom(make([]byte, 64)); err == nil {
		t.Fatalf("被拒的 UDP 不应送达，收到 %d 字节", n)
	}
	unix := "import socket; s = socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM); s.sendto(b'x', '/nonexistent-tianshu')"
	if out, _ := inCg("python3", "-c", unix); strings.Contains(out, "PermissionError") {
		t.Fatalf("Unix 地址的 sendto 不归第三层管：%s", out)
	}
	if err := AllowV4(allow, net.IPv4(127, 0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if out, err := inCg("python3", "-c", py); err != nil || !strings.Contains(out, "connected") {
		t.Fatalf("放行后应当能连：%v %s", err, out)
	}
	if out, err := inCg("python3", "-c", udp); err != nil || !strings.Contains(out, "sent") {
		t.Fatalf("放行后 UDP sendto 应当能发：%v %s", err, out)
	}

	// 3. 观测：exec、写打开、退出码
	f := filepath.Join(home, "written.txt")
	if _, err := inCg("/bin/sh", "-c", "echo hi > "+f+"; exit 3"); err == nil {
		t.Fatal("sh 应当以 3 退出")
	}

	var lsmEvents []LSMEvent
	var obsEvents []ObsEvent
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (len(lsmEvents) < 3 || len(obsEvents) < 3) {
		if _, err := lsmRB.Wait(100 * time.Millisecond); err != nil {
			t.Fatal(err)
		}
		lsmRB.Drain(func(b []byte) {
			if e, err := DecodeLSM(b); err == nil && e.Cgroup == cgID {
				lsmEvents = append(lsmEvents, e)
			}
		})
		obsRB.Drain(func(b []byte) {
			if e, err := DecodeObs(b); err == nil && e.Cgroup == cgID {
				obsEvents = append(obsEvents, e)
			}
		})
	}
	var sawFile, sawConn, sawUDP bool
	for _, e := range lsmEvents {
		sawFile = sawFile || (e.Kind == LSMFile && e.Comm == "cat")
		sawConn = sawConn || (e.Kind == LSMConnect && e.Addr == "127.0.0.1" && int(e.Port) == port)
		sawUDP = sawUDP || (e.Kind == LSMConnect && e.Addr == "127.0.0.1" && int(e.Port) == uport)
	}
	if !sawFile || !sawConn || !sawUDP {
		t.Fatalf("LSM 事件不全：%+v", lsmEvents)
	}
	var sawExec, sawWrite, sawExit bool
	for _, e := range obsEvents {
		sawExec = sawExec || (e.Kind == ObsExec && strings.HasSuffix(e.Path, "/sh"))
		sawWrite = sawWrite || (e.Kind == ObsOpenWrite && e.Path == f)
		sawExit = sawExit || (e.Kind == ObsExit && e.Comm == "sh" && e.Val == 3<<8)
	}
	if !sawExec || !sawWrite || !sawExit {
		t.Fatalf("观测事件不全（exec %v、写打开 %v、退出 %v）：%+v", sawExec, sawWrite, sawExit, obsEvents)
	}
	t.Logf("LSM 事件 %d 条，观测事件 %d 条", len(lsmEvents), len(obsEvents))
}
