# bpf

eBPF 程序（C，CO-RE）。调度策略 `sched_tianshu.bpf.c` 归刘金河（第 4 章），观测探针和 LSM 归王浩（第 8 章）。
只能使用 `docs/kernel-helpers.txt` 里列出的辅助函数。

## sched_tianshu（第 4 章，`make scx`）

| 文件 | 说明 |
| --- | --- |
| `sched_tianshu.bpf.c` | struct_ops 策略：三个 DSQ（关键/普通/后台），按 cgroup 类别入队 |
| `scx_tianshu.c` | 用户态加载器，产物 `bin/scx_tianshu` |
| `vmlinux.h` `*.bpf.o` `*.skel.h` | `make scx` 生成，不进仓库（见 `.gitignore`） |

```bash
make scx                       # 生成 vmlinux.h → 编 .o → 生成骨架 → 编加载器
sudo bin/scx_tianshu           # 挂上（需要 root）；Ctrl-C 退出并切回默认调度器
```

- 编译时要 `-D__TARGET_ARCH_x86`、`-I bpf`；`bpftool` 在 openEuler 上位于 `/usr/sbin`。
- 本机把 `cg_class` 钉在 `/sys/fs/bpf/tianshu/cg_class`，tianshud 的 `ScxEnforcer` 往里写「cgroup inode → 类别」。
- 6.18 的 `vmlinux.h` 不带 `scx_bpf_*` 原型，使用前要自己写 `extern ... __ksym;`（见 `sched_tianshu.bpf.c` 顶部）。`scx_bpf_select_cpu_dfl` 在 6.18 已删除。
- 设计说明与真机验证步骤见 `docs/notes/2026-12-04-第3周scx.md`。

## 观测探针和 LSM（第 8 章，`make bpf`）

### 编译和加载

- `make bpf`（`make build` 会先跑它）：用 `bpftool btf dump` 生成 `bpf/build/vmlinux.h`，`clang -target bpf` 把每个
  `*.bpf.c` 编成 `bpf/build/*.bpf.o`。缺 clang、bpftool 或读不了 `/sys/kernel/btf/vmlinux`（例如开发机上的普通用户）时跳过，
  只影响 eBPF 功能。`bpf/build/` 不进仓库。
- 不引入 cilium/ebpf 和 bpf2go：程序由系统自带的 bpftool 加载、挂接并固定在 bpffs 上
  （`bpftool prog loadall OBJ DIR/progs pinmaps DIR/maps autoattach`），Go 侧 `internal/obs/ebpf` 只用 `x/sys/unix`
  发 bpf(2) 写表、mmap 读 ring buffer。openEuler 24.03 没有 libbpf-devel，`tianshu_bpf.h` 里自己声明了用到的那几个辅助函数。
- 接上 tianshud：运维 `sudo bin/tsbpf load` 以后，tianshud 带环境变量 `TIANSHU_BPF_PIN=/sys/fs/bpf/tianshu` 启动，
  就会每 0.5 秒把活着的 Agent 的 cgroup 加进受管表（终态的移出），启动时按全部能力表的 `fs.never` 填禁止表、
  `network.egress` 解析成 IPv4 填放行表，内核事件发成 `kernel.*`（`GET /v1/events`、观测面板可见，带 Agent ID）。
  不设这个变量时 tianshud 和原来完全一样，自己也不需要 bpftool。代码 `internal/obs/ebpf/bridge_linux.go`、`cmd/tianshud/bpf.go`。
  LSM 的拒绝写进 `tool-audit.jsonl`；事件按任务 → Agent → 步骤 → 工具调用 → 进程存进 `data_dir/trace.db`（`internal/obs/trace.go`，演示 `scripts/trace-demo.sh`，说明见 `docs/notes/2026-12-03-ebpf.md` 第 5 节）。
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
- `deny_inode`、`allow_v4` 是全局表：取全部角色 `fs.never`、`network.egress` 的并集；`**/.env` 这类通配规则表达不了，跳过（留给 Runtime 层和 L1）。
- 拒绝事件现在只发到事件流，还没写进 `tool-audit.jsonl`。
