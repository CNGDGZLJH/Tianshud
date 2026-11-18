# 天枢 TianShu：给 AI 编码助手的项目说明

`CLAUDE.md` 是指向本文件的链接。每次干活前先读完本文件。

## 这是什么

面向多智能体的操作系统级执行时。守护进程 `tianshud`（Go）运行在 openEuler 上，Agent 通过 Unix socket 上的 HTTP 接口请求模型调用、工具调用、通信；`tianshud` 把这些请求落到 cgroup v2、eBPF、KVM 上。设计主线：Agent 即进程，上下文即内存，工具调用即系统调用，模型即设备。

## 硬性规矩

- **不要修改接口**：`internal/api/`（路由表和请求/响应类型）、`internal/acb/`（ACB 字段和状态机）、`docs/api.md`。需要改就停下来问人。
- 所有 ACB 状态修改只能通过 `lifecycle.Transit`，不能直接写 `acb.State`。
- **只改任务涉及的目录**。目录负责人见 `.gitlab/CODEOWNERS`；要动别人的目录，先停下来说明。
- 新代码必须带测试；需要 root 的测试放在 `//go:build itest` 文件里，并在 `os.Geteuid() != 0` 时 `t.Skip`。
- eBPF 代码只能使用 `docs/kernel-helpers.txt` 里列出的辅助函数（该内核版本实际可用的）。
- 不要引入新的第三方依赖；确实需要时先说明理由。现有 Go 依赖只有 `gopkg.in/yaml.v3`，Python SDK 只用标准库。
- 错误不能吞掉：Go 里用 `fmt.Errorf("做什么: %w", err)` 带上下文返回；Python 里不写 `except: pass`。
- 不要编造外部 API（Firecracker 的请求字段、sched_ext 的函数名、cgroup 文件名、vLLM 的指标名）：对着官方文档原文和本机实际文件核对，拿不准就问。
- 写最简单能通过测试的实现，不要过度设计。
- 密钥只放环境变量，不写进代码和配置文件。
- 注释和文档用中文。

## 目录

```
cmd/tianshud/ cmd/tsctl/   守护进程、命令行（刘金河）
internal/
  api/       HTTP 接口：路由表、请求/响应类型（刘金河，冻结）
  acb/       ACB 与状态机（刘金河，冻结）
  lifecycle/ 创建、挂起、恢复、监督树（刘金河）
  sched/     DAG 调度、准入、Enforcer（刘金河）
  cgroup/    cgroup v2 封装（刘金河）
  bus/       信箱、发布订阅、黑板（刘金河）
  store/     SQLite 封装（刘金河）
  config/    配置文件（刘金河）
  sandbox/   进程级沙箱、Firecracker（王浩）
  policy/    能力表、审计（王浩）
  obs/       事件、eBPF 观测加载（王浩）
  ctxmgr/    上下文段、视图、压缩（安南）
  gateway/   模型网关（安南）
bpf/         eBPF 程序
guest/tsagent/  microVM 里的小代理（王浩）
sdk/python/tianshu/  Python SDK（安南）
adapters/    LangGraph、AutoGen 适配（安南）
scenarios/   三个应用场景（安南）
bench/       实验脚本与出图（安南）
tools/       模拟模型服务、故障注入
policies/    各角色的能力表 YAML（王浩）
configs/     配置；dev.yaml 是开发配置
scripts/     体检、开发环境、git 钩子、部署
web/         观测面板（安南）
docs/        接口文档、设计文档、环境记录、决策记录、踩坑记录
```

## 常用命令

```bash
make build    # 编译到 bin/
make test     # 不需要 root 的单元测试（go test + pytest）
make check    # 格式、静态检查、测试；推送前必须通过
make fmt      # 自动格式化
make run      # 起模拟模型服务和 tianshud（不需要 root）
make itest    # 需要 root 的集成测试
make bench    # 跑实验
```

开发和测试一律用模拟模型服务（`tools/mock_llm.py`），不要调真模型。

## 干完活以后

告诉人：改了哪些文件、怎么验证的（贴 `make check` 的结果）、有哪些不确定的地方。
