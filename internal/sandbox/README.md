# L1 的第一条工具路径：read_file

此实现只读已分配的普通文件，不是通用命令沙箱。Linux 上需有
`/usr/bin/bwrap`、`/usr/bin/head`、宿主进程可访问的 `/proc/self/fd` 和可用的用户命名空间。
缺少前提就报错，不会改用 L0。

守护进程接入时：

1. 从已验证的连接取得 Agent 身份，从服务端记录取角色；请求只提供工具名和参数。
2. 分配任务时，把可信输入的**只读文件句柄**按 Agent 和工作区相对路径登记到
   `ReadFileRunner.Inputs`。映射必须与实际获准的文件一致；不能把请求路径直接拼到宿主目录上打开。
   运行期间不修改映射、不关闭句柄；任务结束且在途读取完成后由分配方关闭。
3. 在 `policy.Executor` 登记 `"read_file": policy.BuildReadFile` 和这个 L1 执行器。
   例如参数 `{"path":"src/main.go"}` 表示能力表中的 `/work/repo/src/main.go`。
   角色准读和 Agent 已获分配缺一不可。HTTP 入口把成功结果写入上下文段，向 SDK 返回句柄。

执行器只挂载固定程序和系统运行库，把本次文件作为只读标准输入交给沙箱。
每次读取都有独立的文件位置，分配后改名或替换同名文件不影响已分配的句柄。
单次上限为 1 MiB、5 秒；不接收自选命令、环境、工作目录或 cgroup。
这条路径未实现通用 Landlock/seccomp 策略、cgroup 资源执行或 L3 快照。

在目标机仓库根目录，以运行服务的普通用户验证，无需 sudo：

```bash
bwrap --version
TIANSHU_TEST_BWRAP=1 go test -count=1 -v ./internal/policy -run '^TestReadFileL1$'
```

### M1 的只读工具与工作目录交接

`list_dir` 在该 Agent 已分配的逻辑文件名中列出直接子项，目录以 `/` 结尾。
`grep` 在同一范围内对 Python 源文件做固定文本搜索，输出相对路径、行号和内容。
二者默认从 `.` 开始，并逐文件执行角色读取检查。可用
`TIANSHU_TEST_BWRAP=1 go test -count=1 ./cmd/tianshud -run '^TestScenarioReadTools$'`
验证正式注册入口、角色与 Agent 之间的隔离，以及真实文件搜索。

**待联调的工作目录约定。** MR !17 将任务工作目录传入 Agent 进程。工具侧仍需
运行时在可信任务提交时固定目录句柄，把经 Unix 对端认证的父子 Agent 绑定到同一任务。
宿主程序的选择和运行身份也须由服务端限制。仅检查 ACB 里的路径或父 ID 不能证明目录授权。

**M1 受限执行方案（待实现）。** 场景脚本实际需要 Coder 应用补丁、读取差异，以及
Tester 在同一版本运行 Python 检查。建议保持通用 `bash` 的 L3 快照策略，给受信任务单独
启用这三种操作：由服务端解析场景命令格式，补丁和检查脚本走标准输入。Coder 只写任务
副本中授权的源码，Git 元数据由宿主管理；Tester 只读该副本，临时文件放独立的 tmpfs。
在独立用户、挂载、PID 和网络命名空间执行，去除能力、宿主环境和守护进程套接字，
包住整棵进程树的内存、进程数、输出和时间上限。运行时需要分别记录退出状态、
超时以及工具专属 cgroup 的 OOM 事件增量。验收时应证明其他任务不可见，并让
Tester 的输出和库外隐藏测试都对应 Coder 刚修改的同一份文件。

### 11 月 29 日首版演示：SDK 工具调用、实时事件和审计

在 openEuler 仓库根目录执行下面的命令。编译使用当前用户；只有创建临时
cgroup、在组内启动普通用户客户端这一步需要 root。用例自行回收 cgroup 与套接字。

```bash
(
  set -e
  dir=$(mktemp -d)
  trap 'rm -f -- "$dir/tianshud.test"; rmdir -- "$dir"' EXIT
  go test -c -o "$dir/tianshud.test" ./cmd/tianshud
  cd cmd/tianshud
  sudo env TIANSHU_TEST_BWRAP=1 "$dir/tianshud.test" -test.v -test.run '^TestSDKToolUnixRoundTrip$'
)
```

用例先从测试 Agent 的 cgroup 内订阅 `GET /v1/events`，再经同一 Unix socket 发起三次 SDK 调用。
看到 `--- PASS: TestSDKToolUnixRoundTrip` 表示下表中的调用、实时事件和磁盘审计都已核对。

| 调用 | SDK 结果 | 事件种类与结论 |
| --- | --- | --- |
| `read_file(path="src/demo")` | 返回句柄，服务端核对结果段、文件原文和所属 Agent | `tool.call` / `ok` |
| `git_push` | HTTP 403，角色能力表明确禁止 | `policy.deny` / `denied` |
| `bash(cmd="true")` | HTTP 503，此服务未配置 L3 执行器 | `tool.call` / `unavailable` |

在已分配的 Agent 进程环境中，也可用第二条连接观察实时输出：

```bash
curl -N --unix-socket "$TIANSHU_SOCK" -H "X-Agent-Id: $TIANSHU_AGENT_ID" http://localhost/v1/events
```

订阅身份由 Unix 对端与 ACB 的 cgroup 共同确认，每个 Agent 只能收到自己的事件。
SSE 从连接建立时开始，慢订阅者可能漏收。现场核对历史记录时读取宿主的
`data_dir/tool-audit.jsonl`。同一进程内，实时事件与对应日志行的序号、时间和结论一致；
守护进程重启后序号重新计数。审计只记录调用元数据，请求参数和文件原文留在日志之外。

**运行时派生的 Agent 读任务工作目录（#8）。** Agent 没有任何 `-tool-input` 分配时，
`read_file`、`list_dir`、`grep` 改从它 ACB 里的任务工作目录取输入：逻辑路径 `x` 对应
`<工作目录>/x`（能力表里的 `/work/repo/x`）。工作目录只有本机 root 操作员提交任务时能指定，
子 Agent 继承父 Agent 的，请求方没有改写入口。读取规则：

- 工作目录本身不能是符号链接，必须归 tianshud 的有效用户所有，组和其他用户不可写（开发机 umask 是 002 时注意）；
- 用 `openat2` 加 `RESOLVE_BENEATH|RESOLVE_NO_SYMLINKS|RESOLVE_NO_MAGICLINKS|RESOLVE_NO_XDEV` 逐层打开，
  不跟随任何符号链接、不越出工作目录、不跨挂载点；只读单链接的普通文件（硬链接、FIFO、设备一律当未分配）；
- `list_dir`、`grep` 遍历时按能力表剪掉不可读的路径（如 `**/.git`），最多 16 层、访问 16384 个目录项、列出 4096 个文件；
- 文件在每次调用时打开，不像 `-tool-input` 那样在启动时固定句柄：任务运行中改了工作目录里的文件，Agent 读到的是新内容。

单元测试 `go test ./internal/sandbox -run Workdir`；起 bubblewrap 的 `TestWorkdirReadAndGrepBwrap` 要设 `TIANSHU_TEST_BWRAP=1`，在 openEuler 上跑。

调试时仍可为同一数据库中已有的活动 Agent 添加参数
`-tool-input 'a-7:src/demo=/srv/tianshu/fixtures/demo.txt'`（可重复）。
先核对实际 Agent ID，将宿主路径指向运维控制的普通文件。分配在本次启动期间有效；
有分配的 Agent 只看分配表、不再读工作目录，未分配的逻辑路径返回 403。调用进程需要拥有 socket 的连接权限，并位于
该 Agent 的 cgroup 中。身份检查使用 Unix 对端凭据及 `SO_PEERPIDFD`；
内核不能确认对端身份时拒绝调用。SDK 收到的结果段保存在本次进程的内存中。

### 审计日志的哈希链（8.5 节，P2）

`data_dir/tool-audit.jsonl` 每行除了事件本身，还带 `prev`：上一行原始字节的 SHA-256，第一行是 64 个 0。
改、删、插任何一行，下一行的 `prev` 就对不上。tianshud 重启后从文件最后一行接着续链；上次写到一半退出留下的残行
会先补上换行单独成行，校验时报出来。加链以前写的旧记录（没有 `prev`）只允许整段出现在文件开头。
`prev` 只写进磁盘，SSE 推给订阅者的事件不带它。

最后一行没有后继，改了它链上看不出来。所以 tianshud 启动时把当前末端写进服务日志（`审计链末端 head=...`），
需要确认最后一行时拿它对照。校验不经过 tianshud，守护进程没起也能查：

```bash
bin/tsctl audit verify --config configs/dev.yaml            # 读 data_dir/tool-audit.jsonl
bin/tsctl audit verify --head <服务日志里的末端> run/data/tool-audit.jsonl
```

链完整时输出记录数和末端哈希，断了就以非 0 退出并指出第几行。哈希链只能发现改动，不能阻止；
能写这个文件的人（root、运行 tianshud 的用户）可以把整条链重算一遍，要防这种情况得把末端哈希定期送到别处留底。

### 能力表的校验

tianshud 启动时按 `policy.Load` 校验 `policies_dir` 下的每份能力表，有一份不合格就拒绝启动，日志里写明哪个文件哪个字段：
字段名拼错（严格解码）、`sandbox.default` 和 `by_tool` 不在 1 到 3、`by_tool`、`snapshot_before`、`approve_if_tainted`
里的工具没列进 `allow`、`snapshot_before` 的工具不在 L3（L1 的 `bash` 除外，它用目录检查点）、`allow` 和 `deny` 重叠、`mem_max` 写法不对、
`fs.ro`、`fs.rw` 不是绝对路径、`network.egress` 写成了网址、`audit` 不是 `full` 或 `deny_only`、文件名和 `role` 不一致。
改能力表以后先离线查一遍：

```bash
bin/tsctl policy check              # 默认 policies/
bin/tsctl policy check configs/m1-policies
```

## Firecracker 实机验收

x86_64 Linux 主机需要 KVM、Go、`mke2fs`，并由运行测试的用户访问 `/dev/kvm`。
测试从仓库源码构建 guest 的 PID 1，在临时目录创建只读测试盘，等串口中的计数确认 guest 已经运行。
本机 openEuler 用户目录已备好以下资产：

| 文件 | 官方来源 | 本次使用的 SHA-256 |
| --- | --- | --- |
| Firecracker 发布压缩包 | [v1.18.0 x86_64](https://github.com/firecracker-microvm/firecracker/releases/download/v1.18.0/firecracker-v1.18.0-x86_64.tgz) | `1ac8eec866dd5eea14efecf6323e22b23eea24054545338a5b34bc5bca6623cd` |
| guest 内核 | [CI vmlinux-6.1.155](https://s3.amazonaws.com/spec.ccfc.min/firecracker-ci/v1.15/x86_64/vmlinux-6.1.155) | `e20e46d0c36c55c0d1014eb20576171b3f3d922260d9f792017aeff53af3d4f2` |

本机从 PowerShell 启动 Ubuntu 使 WSL 加载 KVM，再在 openEuler 中打开仅本次附加设备组的普通用户 shell：

```powershell
wsl -d Ubuntu -- bash -c 'for i in {1..20}; do test -c /dev/kvm && exit 0; sleep 0.2; done; exit 1'
wsl -d TianShu-openEuler-2403SP3 -u root -- sh -c 'set -eu; test -c /dev/kvm; g=$(stat -c %g /dev/kvm); test "$g" -ne 0; exec setpriv --reuid=tianshu --regid=tianshu --groups="$g" --no-new-privs --reset-env /bin/bash -l'
```

在这个 shell 中运行：

```bash
cd ~/tianshu
assets="$HOME/.local/share/tianshu/firecracker-v1.18.0"
export TIANSHU_TEST_FIRECRACKER="$assets/firecracker-v1.18.0-x86_64"
export TIANSHU_TEST_KERNEL="$assets/vmlinux-6.1.155"
go test -count=1 -v ./internal/sandbox -run '^TestFirecracker'
```

`TestFirecrackerSnapshotRoundTrip` 通过角色策略在读取前暂停 guest，保存完整快照，
确认原 VM 能继续运行，再结束原 VMM。新 VMM 加载快照后，测试核对同一启动标识与递增计数。
快照只保存设备状态与内存，恢复期间须保留同一路径下的外部磁盘。本用例的磁盘为只读。

守护进程接入时，由 VM 所有者串行调用 `Pause`、`SavePaused`、`Resume`。
保存失败时，调用方仍负责恢复或关闭已暂停的 VM。只有服务端创建和保管的快照目录才可传给 `Restore`。
接口依据为 [Firecracker v1.18.0 的快照文档](https://github.com/firecracker-microvm/firecracker/blob/v1.18.0/docs/snapshotting/snapshot-support.md)。

### 确认 guest 代理就绪

在 Linux amd64 或 arm64 guest 内启动 `tsagent`。它在 vsock 端口 10789 监听，
向来自宿主 CID 2 的连接发送协议标识和构建版本。宿主调用
`sandbox.GuestVersion(ctx, udsPath)`，其中绝对路径取自服务端为这台 VM 配置的 vsock 设备。
该方法每次新建连接，一次探测最多等待 3 秒，并响应调用方取消。

恢复到另一 VMM 时，`RestoreWithVSock(ctx, snapshotDir, newUDSPath)` 可指定新实例专用的套接字。
恢复成功后，用新路径重新探测代理。上述冷启动与恢复测试会构建真实的 `tsagent`，
并核对从两个套接字返回的构建版本。
宿主握手及恢复字段见 [Firecracker v1.18.0 vsock 文档](https://github.com/firecracker-microvm/firecracker/blob/v1.18.0/docs/vsock.md)。

### 在 L3 内读取已分配的文件

服务端给每个 Agent 单独分配一台 VM，把本次分配的普通文件放在 guest 的只读
目录 `/work/repo` 内。制镜方负责保证目录只包含该 Agent 获准的输入。vsock 的宿主目录应仅由服务端控制。
在 `policy.Executor` 中注册 `policy.BuildReadFile` 和 `sandbox.GuestReadFileRunner`，
后者的 `Sockets` 映射由服务端按已验证的 Agent 身份填写。角色能力表把
`read_file` 指定为 L3 时，执行器才会被选中。仓库的 `coder` 策略默认选 L1。

一次握手后只处理一次读取。路径相对该输入目录，guest 逐层拒绝符号链接，
文件上限为 1 MiB，宿主最多等待 5 秒。取消或回复中途断开时，调用方拿不到部分内容。
向新 VMM 恢复时，先结束在途调用，再用新套接字注册执行器。

按上面的命令运行 Firecracker 测试。冷启动和恢复两个用例都从
`policy.Executor.RunTool` 发起读取，逐字节核对测试盘内容，并检查角色越权、
Agent 未分配 VM 和文件不存在时的结果。

### 按工具策略保存执行前快照

当角色把工具列入 `tools.snapshot_before` 时，`Executor.RunTool` 在校验参数后调用
L3 执行器的 `RunWithSnapshot`。当前可用工具为 `read_file`。为演示这条路径，
实机测试给专用的 reader 角色配置了 `snapshot_before: [read_file]`。

服务端在 `GuestReadFileRunner.Snapshots` 中以 guest 的 vsock 路径为键，登记同一台
运行中 VM 的 `*GuestSnapshots`，其中 `API.Socket` 指向其 Firecracker 控制套接字，
`Directory` 指向宿主私有的快照父目录。同一台 VM 的所有工具请求共用这份登记。
从暂停到工具结束期间，重叠请求会收到 VM 正忙的错误。调用方取消时，已发出的
Firecracker 状态变更会等到响应或单次请求的 30 秒超时，执行器随后尝试恢复运行。若恢复运行失败，执行器会继续
拒绝使用该 VM，直到所有者处置故障并重新登记健康实例。

服务端从 `Result.SnapshotDir` 取得已完成快照的目录。工具执行或恢复运行报错时也要检查
该字段。它仅供宿主恢复及回收使用，序列化结果时会省略。每次快照都会保存完整内存，
部署方需为目录分配磁盘预算，并在回滚窗口结束后回收对应快照。实机验收使用只读外部磁盘。

## 通用 bash：L1 受限执行（issue #7 第 2 块，规划书 5.2 节）

`BashRunner`（`bash_linux.go`）接在 `policy.BuildBash` 后面。M1 白名单里的场景命令（coder 的 `git diff`、
`git apply <<'EOF'`，tester 的 `python3 - <<'EOF'`）照旧交给 `WorkspaceRunner`；其余命令在 L1 里执行：

- **命名空间**：bwrap 新建挂载、PID、网络、IPC、UTS 命名空间，网络里只有回环网卡；去掉全部能力，清空环境变量。
- **文件视图**：只挂只读的 `/usr` 和这个 Agent 的工作目录（`/work/repo`），宿主家目录、`/root`、`/etc`、守护进程 socket 都看不见。
  能力表 `fs.rw` 含 `/work/repo` 时工作目录可写，否则只读；`fs.never` 里 `**/名字` 形式的条目在工作目录里任意深度盖住（例如 `.git`、`sub/.env`），写成绝对路径、落在工作目录里的条目也盖住（目录换成只读空 tmpfs，文件换成 `/dev/null`），不依赖 eBPF LSM；工作目录本身在某个 `fs.never` 路径下面时整个工作目录不让看。工作目录外的宿主文件（`~/.ssh`、`/etc/shadow`）L1 的文件视图里本来就没有。
- **seccomp**：不引入 libseccomp，直接拼经典 BPF 交给 `bwrap --seccomp`；黑名单照代码 5.1，另加 `kexec_file_load`、
  `open_by_handle_at`、`userfaultfd`，以及带新建命名空间标志位的 `clone`。
- **资源**：以 root 运行时每次调用单独建工具 cgroup（`/sys/fs/cgroup/tianshu/tools/...`），默认内存 1 GiB、进程 256；
  默认超时 60 秒（最长 10 分钟），输出上限 1 MiB；结束后读 OOM 次数、回收 cgroup。
- **检查点与回滚**（定义 5.1）：能力表 `snapshot_before` 里有 `bash` 时，执行前把工作目录复制到
  `data_dir/l1-snapshots/<Agent>/<序号>`（`cp -a --reflink=auto`）；执行后发现大面积删除就自动回滚，并在输出末尾告诉 Agent。
  规划书写的是 overlay 上层目录；openEuler 24.03 的 bubblewrap 0.8 没有 overlay，目录副本效果相同。
- **记录**：每次执行追加一行到 `data_dir/bash-exec.jsonl`：退出码、超时、OOM 次数、快照、是否回滚、耗时；命令原文不记，只记长度。

**没有做到的**：openEuler 24.03 的内核没启用 Landlock，文件边界靠「只挂需要的目录」，不是代码 5.1 的 Landlock；
L1 一律没有网络，`network.egress` 白名单留给 L3。快照目录目前不自动回收，长跑实验要留意 `data_dir` 的磁盘。

验证（openEuler，root，先 `make build`）：

```bash
TIANSHU_TEST_BWRAP=1 go test -count=1 ./internal/sandbox ./internal/policy ./cmd/tianshud
sudo .venv/bin/python bench/accept/bash_l1.py --out /tmp/bash-l1   # 真 tianshud 上 9 项检查
```

## L3 快照池与通用命令执行（12.03，安南代王浩推进）

规划书 5.3 节、5.5 节第 5 到 8 步。

- **根盘**：`make rootfs`（`scripts/make-rootfs.sh`）在 openEuler 上用宿主的 dnf 源把 bash、coreutils、python3、pytest、git 装进临时目录，放入静态编译的 `tsagent` 作 `/sbin/tsagent`，打成只读 ext4（约 490 MB，下载约 50 MB）。内核参数 `init=/sbin/tsagent`：tsagent 作 PID 1 时挂 `/proc`、`/sys`、`/dev`，`/work` 和 `/tmp` 是 tmpfs。guest 没有网卡。
- **tsagent 协议**：问候帧之后一个请求。除原来的 `read_file` 外新增 `exec`（argv、工作目录、环境、标准输入、超时；新进程组，超时杀整组，两路输出各截到 1 MiB）、`put`、`get`（只限 `/work`、`/tmp` 下的规范路径，不跟符号链接）、`ping`，正文 JSON（`guest/protocol/tool.go`）。宿主侧 `sandbox.GuestExec`、`GuestPut`、`GuestGet`、`GuestPing`。
- **L3 执行器** `sandbox.GuestExecRunner`：每个 Agent 一台 VM，命令在 VM 里执行；能力表 `snapshot_before` 里的工具执行前给同一台 VM 打完整快照，快照目录交给调用方。
- **快照池** `sandbox.VMPool`：冷启动一台 VM，tsagent 就绪后打金快照；每台 VM 用新的 Firecracker 进程从金快照恢复，各有自己的目录、API 套接字和 vsock（`vsock_override`，不需要 jailer）；后台补池到 `Size`；`Acquire` 池空时现场从快照恢复，不冷启动；`Rollback` 换回任意快照，套接字路径不变；`Release` 销毁。根盘只读、所有 VM 共用，写入都在 guest 内存里，VM 快照就是完整检查点。

实机验收（openEuler 24.03 LTS SP3 虚拟机，内核 6.6.0-132.0.0.111.oe2403sp3，嵌套 KVM，root）：

```bash
make rootfs                                      # 或 sudo scripts/make-rootfs.sh /root/.local/share/tianshu/rootfs.ext4
a=/root/.local/share/tianshu
export TIANSHU_TEST_FIRECRACKER=$a/firecracker-v1.18.0/release-v1.18.0-x86_64/firecracker-v1.18.0-x86_64
export TIANSHU_TEST_KERNEL=$a/firecracker-v1.18.0/vmlinux-6.1.155 TIANSHU_TEST_ROOTFS=$a/rootfs.ext4
TIANSHU_BENCH_OUT=/tmp/E3-L3.csv go test -count=1 -v ./internal/sandbox -run ^TestVMPool
```

| 项 | 结果 |
|---|---|
| L3 冷启动（起 Firecracker 到 tsagent 应答，5 次中位） | 881.4 ms，Firecracker RSS 60.8 MB |
| L3 快照恢复（5 次中位） | 25.6 ms，RSS 18.9 MB（内存按需从快照文件换入） |
| 连续 20 次 `Acquire`（池 4 台） | 池命中 12、池空现场恢复 8、**冷启动 0**；命中约 0 ms，现场恢复 21–33 ms |
| microVM 里 `python3 -m pytest` | 通过（233 ms） |
| 经 `policy.Executor`：`bash` 执行前快照 → `rm -rf --no-preserve-root /` → `Rollback` | `/work` 被清空；回滚 60.3 ms，文件回来，pytest 照常通过 |

这台机器的 openEuler 虚拟机是嵌套虚拟化，冷启动比物理机慢；第 9 章的正式数字要在实验室物理机上再测。
Firecracker v1.18.0 和 CI 内核的 SHA-256 与上文资产表一致；oe 连不上 s3.amazonaws.com，内核是在 3090 上下载后拷进去的。

### 接进 tianshud（12.03）

配置里写 `l3` 一节（`configs/dev.yaml` 末尾有注释掉的示例）就打开：tianshud 启动时起快照池（目录 `data_dir/l3/pool`，启动时清空），
能力表里列为 L3 的工具交给 `PoolRunner`（`fcpool_runner_linux.go`）：Agent 第一次调 L3 工具时从池里分到一台独占的 VM，
建好 `/work/repo`，有工作目录就把普通文件拷进去（跳过隐藏项，总量 64 MiB 以内）；之后这个 Agent 的 L3 调用都在这台 VM 里排队执行，
Agent 退出后 5 秒内回收。没有专门构造器时 `bash` 用 `policy.BuildShell`（`{"cmd": ...}` 交给 `/bin/bash -c`，只在 L3 执行）。
`snapshot_before` 里的工具执行前打 VM 快照（每台留最近 `keep_snapshots` 个）；执行后 `/work/repo` 一半以上的文件没了、或者 guest 不再应答，
就自动回滚到执行前快照，并在输出末尾告诉 Agent（和 L1 的 `BashRunner` 同一条规则）。

真 tianshud 上的验收（openEuler 24.03 SP3 虚拟机，root，嵌套 KVM）：`sudo scripts/l3-accept.sh`，连跑 3 次都通过：

| 项 | 结果 |
|---|---|
| coder 的 bash 在哪执行 | `uname -r` 是 guest 内核 `6.1.155+`；VM 里看不到宿主的 `/root/.ssh`、`/run/tianshu` |
| microVM 里跑 pytest | `2 passed` |
| `rm -rf --no-preserve-root /` | `/work/repo` 被清空（11 个文件），自动回滚到执行前快照；接着 `ls` 文件都在，pytest 照常 `2 passed` |
| 连续派生 20 个 coder，各调一次 bash（池 4 台） | 20/20 成功；冷启动只有金快照那 1 次，其余全部从快照恢复（池空现场恢复 0–1 次）；每次分配 27–470 ms |

快照目录放在磁盘上：每个 Agent 第一次调 bash 都写一份 256 MiB 的完整内存快照，20 个并发放在 tmpfs 的 /tmp 上会把它写满（第一次试跑就是这样失败的）。

还没做：`tsctl spawn --sandbox 3`（让 Agent 进程本身跑在 microVM 里）没有做；现在是按能力表把工具调用送进 microVM，
API 里已有的 `sandbox_level` 只记进 ACB，不影响工具走哪一级。回滚后的 ACB 与上下文视图版本（定义 5.1 的另两部分）还没串起来；
回滚只有自动这一种入口（没有给运维的接口，加接口要改 API）；差量快照是 P2。
