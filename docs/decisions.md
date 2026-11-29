# 决策记录

重要的技术决定记在这里：日期、决定、理由、谁定的。改决定时不删旧条目，加一条新的。

## 2026-11-18 仓库与工程基建（安南）

- **托管**：官方分配的 eduxiji GitLab 项目，不另开 GitHub/Gitee。项目可见性暂时保持现状；规划书 PDF 不进仓库（写在 `.gitignore`）。
- **许可证**：木兰宽松许可证第 2 版（MulanPSL-2.0），和“基于国产开源操作系统”的定位一致。
- **Go 模块名**：`tianshu`；`go.mod` 写 `go 1.22`（规划书定的最低版本），开发机可以用更新的 Go。
- **依赖**：Go 只用 `gopkg.in/yaml.v3`；Python SDK 只用标准库；开发依赖锁版本，见 `requirements-dev.txt`。
- **socket 路径**：`/run/tianshu/tianshud.sock`（2.5 节），开发配置也用它；`make run` 在目录不可写时用 sudo 建一次。环境变量 `TIANSHU_SOCK` 优先。
- **分支缩写**：安南 `an/`、刘金河 `ljh/`、王浩 `wh/`。
- **CI**：项目没有可用的 Runner，先用本地 `pre-push` 钩子跑 `make check`；`.gitlab-ci.yml` 已写好，注册 Runner 后启用。
- **以规划书为准**：骨架里的类型、字段名、接口、路径一律照规划书原文；规划书没有写到的地方（例如各包的接口方法）才由负责人补充。

## 2026-11-18 骨架对齐规划书（安南）

队友检查时发现骨架和规划书有不一致的地方，统一改回规划书的写法：

- `sched.Resources` 应为 4.5 节的五维向量 $(d_{mem}, d_{cpu}, d_{llm}, d_{kv}, d_{vm})$，骨架误写成三维；由刘金河的 `ljh/sched`（MR !5）改正。
- `ctxmgr` 的 `Kind`、`Segment`、`View`、`Message` 改回代码 6.1 原样（去掉骨架自加的 `Role` 类型，正文字段用 `Blob`）。
- 去掉骨架自加的 `GET /v1/health`（表 2.1 没有），`tsctl` 只保留规划书提到的子命令。
- 开发配置的 socket 改回 `/run/tianshu/tianshud.sock`（2.4 节验收标准用的路径）。
- Python SDK 的接口改成代码 3.2 原样（`task()`、`context()`、`llm(ctx, tools=...)`、`reply.tool_call`、`ctx.append_tool_result`、`exit()`、`spawn(role, inherit_ctx, deps)`）。
- 模拟服务的剧本目录改回 `tools/scripts/`（代码 2.2 的用法）。

规划书里有两处要等接口冻结时一起定：SDK 的 `exit()` 在表 2.1 里没有对应接口；代码 6.1 的注释说 `System` 段包括角色说明，6.4 节又说角色说明要拆到共享段之后。

## 2026-11-18 和陈鹏飞老师确认的事项（安南）

规划书前言“需要和陈鹏飞老师确认的事”的结论：

1. DeepSeek 报告：不用管“老师说的是哪一篇”。第 6 章照现在的写法，V3.2、V4、V4.1-Flash 三篇都参考。
2. 白板上的“多机：substrate”：我们的理解是对的，指 Google 开源的 Agent Substrate。天枢只做单机，把它作为多机方向的对照和“未来工作”。
3. 初赛不需要现场演示。演示视频仍按第 11 章准备，作为答辩材料。

## 2026-11-29 3090 上的 vLLM（安南）

规划书 2.1、6.8 节和 6.9 节第 7 步没写到的细节：

- **端口**：3090 上的 `127.0.0.1:8000` 已被别人的服务占用，vLLM 改听 `127.0.0.1:18000`；开发机这边仍是 `127.0.0.1:8000`（`configs/dev.yaml` 不变），转发时把本机 8000 接到远端 18000。
- **按需起停**：3090 多人共用，不长期占卡。`scripts/vllm-3090.sh start` 挑空闲显存最多的卡，`--gpu-memory-utilization` 取 0.6 和“剩余显存的 85%”中较小的；用完 `stop`。
- **默认打开工具调用**（`--enable-auto-tool-choice --tool-call-parser hermes`）：SDK 的 `llm(ctx, tools=...)` 会带 `tools`，不开的话 vLLM 返回 400。
- **前缀缓存指标按块计**：0.8.5 的 `vllm:gpu_prefix_cache_hits_total` 是命中的 KV 块数（一块 16 token），和模拟服务、DeepSeek 返回的命中 token 数不是一个单位；比较时乘块大小（`bench/vllm_metrics.py` 的 `prefix_hit_tokens`）。

## 待定

- [ ] 内核路线（一、二、三）：刘金河，11 月 20 日前定（规划书 2.3 节）
- [ ] SQLite 驱动：刘金河
- [x] 场景一的任务格式：安南，2026-11-18 定稿，见 `scenarios/swe/README.md`
