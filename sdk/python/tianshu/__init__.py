"""天枢的 Python SDK：Agent 程序通过它向 tianshud 发“系统调用”（规划书代码 3.2）。

    import tianshu
    rt = tianshu.connect()        # 读环境变量 TIANSHU_SOCK 和 TIANSHU_AGENT_ID
    me = rt.self()                # 自己
    reply = me.llm(ctx, tools=["bash"])
    res = me.tool("bash", cmd="pytest -q")

负责人：安南。接口名照规划书代码 3.2；tianshud 还没实现的接口会抛 DaemonNotImplementedError。
"""

from .client import (
    Agent,
    Client,
    DaemonNotImplementedError,
    Runtime,
    TianshuError,
    connect,
)

__all__ = ["Agent", "Client", "DaemonNotImplementedError", "Runtime", "TianshuError", "connect"]
__version__ = "0.0.0.dev0"
