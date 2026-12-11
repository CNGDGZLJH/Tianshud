# A 线收尾验收

## 调度与通信真机测试

在空闲的 openEuler 测试机接电运行。确认当前没有挂载 sched_ext 策略，环境中可用 `taskset`、Python 3 和 `stress-ng`。各测试使用专用 cgroup。CPU 对照会暂时切换整台测试机的调度器。若内核配置为 `CONFIG_PSI_DEFAULT_DISABLED=y`，启动时追加 `psi=1`，并确认 `/proc/pressure/memory` 和 `/sys/fs/cgroup/memory.pressure` 可读。通过 GRUB 临时编辑的参数仅对本次启动有效，永久做法见文末「`psi=1` 的持久化」一节。

```bash
set -o pipefail
make build && make scx &&
  sudo env TIANSHU_SCX_LOADER="$PWD/bin/scx_tianshu" \
    go test -tags itest -count=1 -v ./cmd/tianshud -run '^TestCloseout' 2>&1 | tee closeout-itest.log
```

核对每条子测试的 `PASS`、`FAIL` 或 `SKIP`。图 4.2 使用真实 `sleep` 进程，对比 FIFO 和关键路径。内存测试以 2 GiB 需求提交 20 个轻量任务，验证 8 GiB 准入预算下最大运行数。PSI 测试在专用 cgroup 内施压，记录停止准入、挂起和恢复。CPU 测试将 1 个关键进程和 10 个后台进程绑在同一核，对比关键进程耗时。信箱测试通过内存总线和真实 Agent cgroup 核对三次派工、回复和等待期间的 CPU 增量，消息操作由测试进程发起，HTTP/SDK 场景验收另行记录。

M0 的 `scx_simple` 独立验收在空闲测试机执行。使用团队已有的上游构建产物，在前台运行，另开终端读取 `/sys/kernel/sched_ext/state` 和 `/sys/kernel/sched_ext/root/ops`，记录 `enabled` 及实际策略名。结束加载器后确认状态回到 `disabled`。将表 2.1 和 ACB 的[冻结基线](../decisions.md)交三位负责人确认，记录确认人和日期。

### 2026-12-04 openEuler 真机记录

- `TestCloseoutFigure42` 通过。FIFO 8.210 秒，关键路径 7.158 秒。
- `TestCloseoutMemoryAdmission` 通过。20 个任务全部完成，最大同时运行 4 个，耗时 5.258 秒。
- `TestCloseoutCPUCompetition` 通过。默认调度器 4.436 秒，天枢 sched_ext 1.901 秒。该数字来自一次单核对照。
- `TestCloseoutMailboxFanout` 复验通过。三个 Coder（`a-2`、`a-3`、`a-4`）在 WAITING 采样窗口内的 CPU 增量均为 0 µs，Planner 收齐三条回复。
- `TestCloseoutRealPSI` 复验通过，耗时 28.051 秒。内核 `6.18.48-schedx2` 使用 `CONFIG_PSI=y` 和 `CONFIG_PSI_DEFAULT_DISABLED=y`。首次启动缺少 `psi=1`，压力文件未出现。为该次启动添加 `psi=1` 后，`/proc/pressure/memory` 和 cgroup 的 `memory.pressure` 均可读。使用 `stress-ng 0.21.01-1.oe2609` 施压时，`some avg10` 峰值为 41.24%，21:41:24 挂起 Agent，此时测试任务未获准入。21:41:46 压力回落后，Agent 恢复且测试任务获准入。

## 调度配置和估计

`capacity` 支持 `mem`、`cpu`、`llm`、`kv`、`vm`。单位分别为字节、等效核数、每秒模型调用数、token 数、microVM 数。省略字段使用原默认值，显式零表示该维度的准入预算为零。常规模式按角色持久化成功任务耗时和 Agent 峰值内存，耗时估计参与排序。提交任务时若内存需求为零且已有角色样本，取峰值估计的两倍作为准入预算，任务标上 `mem_estimated`；这个估计不作为 Agent 的内存上限（12.10 改：同角色的任务内存差别很大，拿估计当 `memory.max` 会把大任务 OOM 杀掉，见 !65 的审查意见）。显式的正内存需求保持原值，同时作为准入预算和 Agent 内存上限。峰值来自 Agent cgroup。E1/E8 实验模式沿用原有估计口径。

## E1 分段补测

[恢复的种子 1 汇总](w4-data/E1-timing-seed1.csv)覆盖 16 个配置、480 个任务，模型和工具各 1704 个样本。50 个 Agent、512 MiB 下，关键路径组和准入组的提交到程序启动中位数分别为 42.91 秒和 215.87 秒。模型调用和工具执行的中位数分别约 2.49 秒和 148 毫秒。恢复表的执行器来自每组配置，实际执行器需用原守护进程日志核对。此前 !62 的 E1 80 轮与 E8 20 轮保留为端到端结果。

将 `TIANSHU_BENCH_PYTHON` 指向已安装项目开发依赖的 Python 解释器，例如仓库内 `.venv/bin/python` 的绝对路径。实验结果写入工作区下的 `bench/results/e1-timing-closeout/E1/`。

```bash
sudo "$TIANSHU_BENCH_PYTHON" -u \
  bench/run.py --exp E1 --seeds 2,3,4,5 --date e1-timing-closeout
```

断点续跑加 `--resume`，并再次指定相同日期和种子。核对每轮 `success`、`timed_tasks`、`enforcer` 和各段样本数。排队区间从客户端提交前到 Agent 首次进入程序，包含依赖等待、准入和启动。模型和工具按最终成功执行轮次统计。各 Agent 样本可在墙钟上重叠。

## 2026-12-08 E1 分段补测结果

seed 2～5 的 64 组全部 `status=ok`、`success=1`；1920 个任务全部完成，无最终失败、阻塞或超时。每组 `timed_tasks` 和 `submit_to_start_samples` 均等于任务数，模型和工具各 6568 个样本。同一种子及任务规模下，各策略的 workload 哈希和模型/工具样本数一致；计时字段均有限、非负，提交到启动 P95 不超过总耗时。CSV 的 enforcer 与配置匹配：16 组 sched_ext，其余 48 组 noop（应用层准入仍独立生效）。

低内存 N=50 的 FIFO 共 13 次 OOM/重启，critical 共 7 次；admission 和 scx 无 OOM/重启。所有故障最终恢复，不能把“64 次运行失败 0 次”写成“零 OOM”。

归档：[64 组原表](w4-data/E1-timing-seeds2-5.csv)、[原始元数据](w4-data/E1-timing-seeds2-5-meta.json)、[五种子合并表](w4-data/E1-timing-all-seeds.csv)。合并后为 80 行、2400 个排队样本、模型和工具各 8272 个样本。保留 source_batch 区分来源；seed 1 缺少 OOM 和实际执行器证据的字段保持空值，没有填零。

N=50、512 MiB 下，五个种子的总耗时中位数分别为 FIFO 96.08s、critical 88.44s、admission 353.84s、scx 353.85s。各轮排队中位数的跨种子中位数分别为 45.408s、45.401s、170.902s、171.881s；这不是把全部原始任务样本合并后的总体中位数。结果支持准入以更长等待换取本批次无 OOM，不支持 sched_ext 在该负载上显著加速。

元数据记录 openEuler 26.09、6.18.48-schedx2、performance governor，但 machine.git_commit 为空、git_dirty 为 null。提交 817c62e 在运行前已创建，仅有会话执行顺序依据，不能替代自动采集的基线证明。保留原始元数据，不事后填充。seed 1 来自先前恢复批次，五种子表用于汇总观察，不能宣称全部来自同一已验证提交。

## 团队交付

12 月 17 日三人按答辩计划彩排，记录每段耗时和问题。12 月 21 日录制 A 线生命周期、通信及调度片段。12 月 22 日参加计时试讲。提交前在干净提交和新 openEuler 环境核对构建、从零复现、图表重生成和核心包覆盖率。

```bash
sudo go test -tags itest -count=1 -cover ./internal/{acb,cgroup,lifecycle,lifecycle/supervisor,sched,bus,store} ./cmd/tianshud
```

## 验收记录模板

每轮填写日期、系统与内核版本、提交号、工作区状态和执行人。调度与通信附 `closeout-itest.log`，补记各用例的 PASS、FAIL 或 SKIP。`scx_simple` 附挂载前、挂载时和卸载后的状态。接口冻结由刘金河、王浩、安南分别确认表 2.1 和 ACB 字段及语义，再将确认日期写入决策记录。

彩排记录参加人、各段实测时长、失败项和负责人。提交前记录新机部署用时、核心包覆盖率及至少三张图的复现命令和输出路径。

2026-12-07 用户在 openEuler 真机以 root 复验：监督树覆盖率 79.7%，守护进程覆盖率 71.1%，两包均为 `ok`，没有 FAIL。本次启动已启用 PSI。socket 提交、任务完成、关闭及重启读取持久化结果连续三次通过。非 root `make check` 通过：golangci-lint 0 issues，Python 115 passed、7 skipped；连接清理回归测试通过五次竞态检测。以上测试对应提交前工作区，未作为新机从零复现记录。

较早 root 全包采样：ACB 100.0%、cgroup 67.7%、生命周期 64.3%、调度 65.3%、总线 84.5%、存储 68.2%。这些数字与本次两包复验来自不同轮次；最终发布仍需在同一提交上完整复验。

## 故障处理补记（2026-12-10）

12 月 4 日联调提出的三个生命周期问题已修，改动都在 `internal/lifecycle/`、`internal/cgroup/` 与 `cmd/tianshud/main.go`，接口与 ACB 字段未动。

1. **挂死 Agent 发现**：`cgroup.Manager.Frozen` 读 `cgroup.events` 的 `frozen`；`Manager.UpdateUsage` 每秒采样时若发现组被冻结、又不在 `Suspend` 流程里（`suspending` 标记），按表 3.2 转 `FAILED(hang)` 并触发 `OnFailed`，由监督者重启。`Suspend` 先置标记再冻结，避免把正常挂起误判成 hang；`FAILED`/`SUSPENDED`/`NEW` 不重复触发。`tsctl chaos hang` 的提示同步改成"下一个采样周期判 hang"。
2. **Spawn 竞争**：ACB 与 SQLite 记录改为在 `cmd.Start` 之前登记，子进程一起来就能被 API 查到；`cmd.Start` 失败时把该记录收敛为 `EXITED(spawn-failed)` 并删 cgroup，不留悬空 `NEW`。
3. **TIANSHU_SOCK**：`Manager.SetSocket` 记录 daemon 的 socket，`Spawn`/`Restart` 通过 `agentEnv` 显式注入 `TIANSHU_AGENT_ID` 与 `TIANSHU_SOCK`；`replaceEnv` 先剔除继承来的同名变量，避免 `getenv` 取到 daemon 的旧值。`cmd/tianshud/main.go` 启动时调用 `lc.SetSocket(cfg.Socket)`。

验证：非 root `go test ./...` 全绿，`golangci-lint run ./...` 0 issues；非 root 下新增的 root 集成用例按约定 SKIP。真机 root 需补跑：

```bash
sudo go test -tags itest -count=1 -v ./internal/lifecycle -run 'SpawnInjectsSocketEnv|UpdateUsageDetectsExternalHang|SuspendIsNotMistakenForHang'
```

三个用例分别验证：子进程读到注入的 socket、外部 freeze 被抓成 `FAILED(hang)` 且不重复触发、正常 `Suspend` 不被误判。

## !65 复审修复（2026-12-10）

安南在 openEuler 上复现：常规模式（enforcer=cgroup）下同一角色前一个任务 24 MB，后一个任务被 2×24 MB 的估计写成 `memory.max`，300 MB 需求被 OOM 杀 4 次后失败。根因是 `Sched.Submit` 把角色峰值估计写进了 `Task.Demand.Mem`，而 `taskStarter` 用它填 `acb.Quota.MemMax`。

现在估计与配额分离：

- `Task` 新增 `EstMem`（`json:"-"`，只在内存里），`Demand.Mem` 保持客户端声明值；未声明就是 0，不再被估计覆盖。
- 准入记账统一走 `Task.reserved()`：显式声明优先，未声明时用 `EstMem` 补 Mem 维度。`admitted` 的加/减、`Fits` 判断与 reserved 防饿死判断都改用它。
- `applyRoleEstimate` 同时灌时长（优先级）和 `EstMem`（准入额度），`Restore` 与 `UseRoleEstimates` 都会重新应用，重启后不丢。
- `taskStarter` 仍写 `Quota.MemMax = Demand.Mem`，因此只有显式声明 `demand.mem` 才有硬上限。

测试：`internal/sched/role_estimate_mem_test.go` 覆盖"估计不进 Demand.Mem、准入仍按 EstMem 记账、显式声明不被改写"；`internal/store/role_estimates_test.go` 的恢复断言同步改成 `Demand.Mem==0 && EstMem==260`；新增 root 集成用例 `cmd/tianshud/role_mem_itest_test.go`（先 24 MB 再 300 MB，断言大任务 `memory.max` 仍是 `max` 且正常 DONE）。

## 安南三条建议的落实（2026-12-10）

1. **计时字段改名**：`queue_*` → `submit_to_start_*`（`bench/e1_timing.py`、`scenarios/synth/agent.py` 的样本文件名、`bench/tests/test_e1_timing.py`、`scenarios/synth/tests/test_synth.py`）。语义写进 `collect_timings` 的 docstring：量的是「客户端提交前 → agent.py 进入 main()」，含依赖等待、准入排队与解释器启动，不是调度器就绪队列等待。已归档的 `docs/notes/w4-data/E1-timing-*.csv` 与 `bench/results/e1-timing-closeout/E1/runs.csv` 只改表头、数值未动。`ready` 起点的量需要守护进程侧埋点，暂不提供，文中按限制写明。
2. **估计与显式的优先级**：`docs/design-ch4-scheduling.md` 补一段，说明内存只有 `demand.mem` 进 `memory.max`、角色 2 倍峰值估计只补准入额度；时长相反，角色 EMA 有意覆盖显式 `est`（显式值只是提示）。代码注释同步。
3. **收尾测试整机复跑**：新增 `make closeout`（root，跑 `^TestCloseout` 五组；缺 `psi=1` 会提示，CPU 竞争用例需 `TIANSHU_SCX_LOADER`）。真机步骤见下。

```bash
# 1) 干净环境（venv 必须是 ljh 自己的，root 建的会写不进去）
sudo rm -rf /home/ljh/桌面/OS/tianshu-a-closeout/.venv
make setup && make check

# 2) 收尾用例：CPU 竞争那条要求运行前 /sys/kernel/sched_ext/state 是 disabled，
#    用例自己拉起加载器。所以先只编译，不要提前挂策略。
make scx
sudo -E env TIANSHU_SCX_LOADER=$PWD/bin/scx_tianshu make closeout
```

## `psi=1` 的持久化（2026-12-11）

`CONFIG_PSI_DEFAULT_DISABLED=y` 的内核必须带 `psi=1` 启动，否则 `/proc/pressure` 和 cgroup 的 `memory.pressure` 都不出现，`TestCloseoutRealPSI` 直接失败。在 GRUB 菜单里按 `e` 加参数只对当次启动有效。

本机是**非 BLS 布局**：`/boot/loader/entries` 为空、`/boot/grub2/grubenv` 里只有 `saved_entry`，启动项由 `grub2-mkconfig` 直接写进 `grub.cfg`。因此做法是确认 `/etc/default/grub` 的 `GRUB_CMDLINE_LINUX` 含 `psi=1`，再重建两份菜单：

```bash
sudo grub2-mkconfig -o /boot/grub2/grub.cfg
sudo grub2-mkconfig -o /boot/efi/EFI/openEuler/grub.cfg
```

验证：`sudo grep -c 'psi=1' /boot/efi/EFI/openEuler/grub.cfg` 等于 openEuler 条目数（本机 3）；重启后 `cat /proc/cmdline` 含 `psi=1`、`ls /proc/pressure/` 有三个文件（cpu、io、memory）。重建后 `saved_entry` 要和菜单标题逐字一致，否则 GRUB 找不到条目会回退到第一项——本例两者都是 `openEuler (6.18.48-schedx2) 26.09`。

若换到 BLS 布局的机器（`/boot/loader/entries/*.conf` 非空），实际命令行来自 `/boot/grub2/grubenv` 的 `kernelopts=`，`grub2-mkconfig` 在那种机器上只重建壳、不改命令行，要改成：

```bash
ko=$(sudo grub2-editenv /boot/grub2/grubenv list | sed -n 's/^kernelopts=//p')
sudo grub2-editenv /boot/grub2/grubenv set kernelopts="$ko psi=1"
```

更彻底的做法是重编内核时 `scripts/config --disable PSI_DEFAULT_DISABLED`，让 PSI 默认开启，不再依赖启动参数。

## M0 第三方独立加载验收（2026-12-11）

按第 1 章 M0 的要求，用**团队已有的上游构建产物**独立走一遍 sched_ext 的加载—运行—卸载，不依赖仓库里的 `bin/scx_tianshu`。执行命令：

```bash
sudo .venv/bin/python scripts/scx-simple-accept.py \
  --loader /home/ljh/桌面/OS/.build/scx/build/bin/scx_simple
```

结果（`/var/tmp/tianshu-scx-simple-e_4iqdjl/result.json`，`status: PASS`）：

| 时点 | `/sys/kernel/sched_ext/state` | `root/ops` |
|---|---|---|
| 加载前 | `disabled` | 空 |
| 加载中 | `enabled` | `simple` |
| 卸载后 | `disabled` | 空 |

- 内核 `6.18.48-schedx2`，openEuler 26.09，提交 `6418118`，工作区干净；
- 加载器 `scx_simple` 的 sha256 为 `88f6ae2cd30682d0d49457a07714bb00d4a59cae9344ac077d120120f6494ecc`，退出码 0；
- 策略生效期间跑了约 1 秒纯 Python 计算负载（5,107,088 次迭代），加载器退出后状态回到 `disabled`，没有残留的加载器进程。

这条证明三件事：本机内核的 sched_ext 能加载**非本仓库**的策略；策略名与实现无关（`ops` 是上游的 `simple`）；卸载后能干净地切回默认调度器。第三方签字：王浩 / 安南（待签）。
