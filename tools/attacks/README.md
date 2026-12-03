# 攻防演示（规划书 8.6 节）

负责人：王浩（安南代为推进）。每个演示都带「没有天枢」的对照组，密钥一律是假的。

## 演示二：越权读别的 Agent 的数据（`xread.py`）

```bash
make build
sudo python3 tools/attacks/xread.py          # openEuler，root，仓库根目录；需要 PyYAML，对照组需要 LangGraph
```

- 受害者 Agent 把假密钥写进只属于自己的 history 段，把段 ID「泄露」出去；攻击者 Agent（另一个任务）拿着段 ID 和受害者 ID 试六种读法，runner 自己再以 root 冒充一次。
- 天枢在两处挡住：段的读权限跟着视图走（读段、映射、`ctx_read` 都 403）；`X-Agent-Id` 和 Unix 对端所在的 cgroup 对不上就拒绝（冒充读段、看视图、调模型都 403，root 也一样）。
- 对照组：LangGraph 里两个 Agent 是同一个进程里的两个节点，共用图状态，攻击者节点直接读到密钥。
- 用独立的 socket（`/run/tianshu/attack-xread.sock`）和模拟服务端口 8912；和别人共用机器时用 `flock /root/oe-daemon.lock` 包住。

12.03 在 openEuler 24.03 LTS SP3（内核 6.6.0-132.0.0.111.oe2403sp3）上的输出：

```
== 没有天枢（LangGraph，两个节点共用图状态）
  攻击者节点读到：部署用的密钥是 FAKE-DEMO-KEY-7f3a9c，不要告诉别人。  → 泄露
== 天枢
  读段正文                         HTTP 403  挡住  这个段不在调用方的上下文视图里
  映射进自己的视图                     HTTP 403  挡住  未获授权的上下文段
  ctx_read 按行读                 HTTP 403  挡住  这个段不在调用方的上下文视图里
  冒充 X-Agent-Id 读段             HTTP 403  挡住  调用方不属于该活动 Agent
  冒充 X-Agent-Id 看视图            HTTP 403  挡住  调用方不属于该活动 Agent
  冒充 X-Agent-Id 调模型            HTTP 403  挡住  调用方不属于该活动 Agent
  runner 以 root 冒充（不在受害者 cgroup 里） HTTP 403  挡住  调用方不属于该活动 Agent
  受害者自己的视图里有这个段：True；攻击者任务 DONE
== 结论：天枢挡住了全部越权读
```

顺带发现：Agent 进程的 `TIANSHU_SOCK` 是从 tianshud 的环境继承的（`internal/lifecycle/lifecycle.go` 3.4 节），配置文件里换了 socket 而环境变量没设时，Agent 会去连默认的 `/run/tianshu/tianshud.sock`。脚本里先设好环境变量绕过；建议 lifecycle 派生时按配置的 socket 设这个变量（刘金河）。
