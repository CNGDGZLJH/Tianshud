# 多系统兼容性

天枢的平台是 **openEuler 24.03 LTS SP3**，判定“通过”以 openEuler 上的结果为准（见 `AGENTS.md`「测试平台」）。
本表记录在其他 Linux 发行版上的验证结果，作为附加的可移植性证据。每次在某个系统上重跑，就更新对应的一行，写明日期和提交号。

## 环境

| 系统 | 角色 | 内核 | Go | Python | bubblewrap | 机器 |
|---|---|---|---|---|---|---|
| openEuler 24.03 LTS SP3 | 主平台 | 6.6.0-132.0.0.111.oe2403sp3 | 1.27.4 | 3.11.6 | 0.8.0 | 安南开发机上的 KVM 虚拟机（8 vCPU / 12G），root |
| Ubuntu 24.04.5 LTS | 兼容性验证 | 7.0.0-42-generic | 1.27.4 | 3.12.3 | 0.9.0 | 安南的开发机，普通用户 |

## 结果

| 项目 | openEuler | Ubuntu 24.04 | 记录 |
|---|---|---|---|
| `make check`（普通用户） | 通过（12.03，`8841346`） | 通过：golangci-lint 0 项，pytest 112 通过、2 跳过（12.03，`ce7b186`） | `docs/notes/2026-12-03-main复验.md`，#11 |
| `go test -tags itest ./...`（root） | 通过：142 PASS，Firecracker 两项按开关跳过（12.03，`8841346`） | 未测 | `docs/notes/2026-12-03-main复验.md` |
| `TestM1RoleWorkspace`，普通用户、`umask 0002` | 通过（12.03，`0c88341`） | 默认 SKIP；设 `TIANSHU_TEST_BWRAP=1` 时失败，见下面差异 1 | !43、#10、#11 |
| 第 6 章验收 `bench/accept/ch6.py` | 第 1–4 条通过；第 5 条等 !19 合入后重跑 | 未测（要 root 和 tianshud） | `docs/notes/2026-12-03-main复验.md` |
| 场景二天枢版 5 个任务、场景三、观测面板、框架适配器（真 tianshud） | 通过（12.03） | 未测 | `docs/notes/2026-12-03-main复验.md`、`docs/notes/2026-12-03-补测.md` |

## 系统差异与处理

1. **Ubuntu 24.04 的 AppArmor 不允许普通用户的 bubblewrap 建网络命名空间**（#11）。
   - 现象：`bwrap: loopback: Failed RTM_NEWADDR: Operation not permitted`；`bwrap --ro-bind / / --unshare-net true` 同样失败。
   - 原因：Ubuntu 24.04 默认 `kernel.apparmor_restrict_unprivileged_userns = 1`；`internal/sandbox/workspace_linux.go` 用 `--unshare-all`，一定会建网络命名空间。openEuler 没有这个限制。
   - 处理：真跑 bubblewrap 的测试要设 `TIANSHU_TEST_BWRAP=1` 才跑（`fc8a0ef`），Ubuntu 上默认跳过并写明原因；正式运行时 tianshud 以 root 启动，不受影响，没有为此改正式代码。
