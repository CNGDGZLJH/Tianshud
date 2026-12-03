# bpf

eBPF 程序（C，CO-RE）。调度策略 `sched_tianshu.bpf.c` 归刘金河（第 4 章），观测探针和 LSM 归王浩（第 8 章）。
只能使用 `docs/kernel-helpers.txt` 里列出的辅助函数。

## 编译和加载

- `make bpf`（`make build` 会先跑它）：用 `bpftool btf dump` 生成 `bpf/build/vmlinux.h`，`clang -target bpf` 把每个
  `*.bpf.c` 编成 `bpf/build/*.bpf.o`。缺 clang、bpftool 或读不了 `/sys/kernel/btf/vmlinux`（例如开发机上的普通用户）时跳过，
  只影响 eBPF 功能。`bpf/build/` 不进仓库。
- 不引入 cilium/ebpf 和 bpf2go：程序由系统自带的 bpftool 加载、挂接并固定在 bpffs 上
  （`bpftool prog loadall OBJ DIR/progs pinmaps DIR/maps autoattach`），Go 侧 `internal/obs/ebpf` 只用 `x/sys/unix`
  发 bpf(2) 写表、mmap 读 ring buffer。openEuler 24.03 没有 libbpf-devel，`tianshu_bpf.h` 里自己声明了用到的那几个辅助函数。
- 命令行 `bin/tsbpf`（root）：`load`、`unload`、`manage CGROUP`、`deny PATH`、`allow IPv4`、`watch`，见 `cmd/tsbpf/main.go`。

## 程序

| 文件 | 挂在哪 | 做什么 |
|---|---|---|
| `lsm_tianshu.bpf.c` | `lsm/file_open` | `managed` 里的 cgroup 打开 `deny_inode` 里的文件（按设备号加 inode 认）→ EPERM |
| | `lsm/socket_connect` | `managed` 里的 cgroup 连 IPv4 地址不在 `allow_v4` 里、或者连任何 IPv6 → EPERM；Unix socket 放行 |
| `obs.bpf.c` | `tp_btf/sched_process_exec`、`sched_process_exit` | 起了哪些程序、退出码（只记线程组组长） |
| | `tracepoint/syscalls/sys_enter_openat` | 带写标志的打开 |
| | `tp_btf/mark_victim` | OOM 选中了谁（按被选中进程的 cgroup 过滤） |

两张 `managed` 表（两个目标文件各一张）的键都是 cgroup id，也就是 cgroup v2 目录的 inode 号；拒绝记录写进 `lsm_events`，
观测事件写进 `obs_events`，记录布局和 `internal/obs/ebpf` 的 `DecodeLSM`、`DecodeObs` 逐字节对应。

## 验证（openEuler 24.03 LTS SP3，内核 6.6.0-132.0.0.111.oe2403sp3，root）

```bash
make build
TIANSHU_TEST_BPF=1 go test -count=1 -v ./internal/obs/ebpf   # 真加载：读禁文件、连没放行的地址被拒，exec/写打开/退出码都记下
sudo scripts/bpf-demo.sh                                      # 第 8 章验收第 3 条：Agent 不在沙箱里，eBPF LSM 照样挡住读 ~/.ssh
sudo scripts/bpf-overhead.sh                                  # 第 8 章验收第 6 条：开关探针的开销
```

结果见 `docs/notes/2026-12-03-ebpf.md`。

## 限制

- `managed` 只认 Agent 自己的 cgroup，不认它下面再建的子 cgroup（工具调用的子 cgroup 要另外 `manage`）。
- `deny_inode` 按加入那一刻的 inode 认：文件被删掉重建会换 inode，要重新 `deny`；目录只在加入时展开一次。
- 只拦 `connect`：UDP 的 `sendto` 不经过 `socket_connect`，没有拦。
- tianshud 还没有自动接上：派生 Agent 时自动 `manage`、按能力表 `fs.never` 和 `network.egress` 填表、把事件并进审计和面板，
  都还要在 `cmd/tianshud`（刘金河）里接，现在靠 `tsbpf` 手工做。
