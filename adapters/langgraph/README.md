# adapters/langgraph

LangGraph 适配：把每个节点包成一个天枢 Agent（规划书 3.4 节「提示」）。第 9 章的对照实验要用。负责人：安南。

代码在 `tianshu_langgraph.py`，只依赖 `langgraph`、`langchain-core` 和天枢的 Python SDK（`sdk/python`）。

## 用法

```python
from langgraph.graph import START, END, MessagesState, StateGraph
import tianshu_langgraph as tl

model = tl.TianshuChatModel()                  # 模型调用经 tianshud 的模型网关
tools = tl.tianshu_tools(["read_file", "grep"])  # 工具查能力表、进沙箱

@tl.agent_node(role="planner")                 # 这个节点在一个新派生的 Agent 里跑
def plan(state: MessagesState) -> dict:
    return {"messages": [model.invoke(state["messages"])]}

g = StateGraph(MessagesState)
g.add_node("plan", plan)
g.add_edge(START, "plan"); g.add_edge("plan", END)

if __name__ == "__main__":                     # 子 Agent 会重新加载这个文件，入口要放在这里
    g.compile().invoke({"messages": [("user", "修复 issue #3")]})
```

整个脚本作为一个任务交给 tianshud（`POST /v1/tasks`，`program` 写 Python 和脚本路径），它就是图的驱动者 Agent；
图跑到 `plan` 时派生子 Agent。完整的例子是 `tests/lg_graph.py`：两个节点，worker 节点里模型和工具来回调用。

三样东西可以单独用：只想让模型调用和工具走天枢、不想每个节点一个进程时，不加 `@agent_node` 就行。

## 设计

### 每个节点一个 Agent

tianshud 按 Unix socket 对端进程的 cgroup 认 Agent：一个 Agent 的 `/llm`、`/tool` 只能由它自己 cgroup 里的进程调用。
所以「每个节点一个 Agent」只能让节点在派生出的子进程里执行，不能只在请求头里换个 Agent ID。`@agent_node` 包出来的节点这样执行：

1. 驱动者把当前状态序列化（`langchain_core.load.dumpd`）写到黑板 `lg.<驱动者>.<节点>.<随机串>.in`。
2. `POST /v1/agents` 派生子 Agent（`parent` 是驱动者、`inherit_ctx=true`），程序是 `_node_runner.py`：
   argv 带上驱动者的 `sys.path`、节点函数所在的文件和 qualname、黑板键。tianshud 启动 Agent 时不传驱动者的环境，导入路径只能从命令行带。
3. 子 Agent 加载那个文件，找到节点函数（`@agent_node` 在包装上留了 `__tianshu_node__` 指回原函数），从黑板取状态，执行，
   把状态更新写到 `.out`。节点抛异常时把 traceback 写到 `.out` 的 `error`，正常退出。
4. 驱动者等子 Agent 退出（`GET /v1/agents/{id}/wait`，408 时接着等，总共 `timeout_s`），从 `.out` 取回更新交给 LangGraph；
   有 `error` 就抛 `AgentNodeError`，图照 LangGraph 自己的规矩处理。

这样每个节点有自己的 cgroup 配额、沙箱级别、能力表（`role` 决定）、上下文视图和监督：节点进程被 OOM 或者崩溃时由监督树处理（3.5 节），
重启后能从黑板重新取状态；节点里的业务异常不算崩溃，不会被反复重启。
`@agent_node` 的其余参数（`quota`、`sandbox_level`、`policy`）原样交给 `POST /v1/agents`。

### 模型调用只带新消息

LangChain 每次把整段消息列表交给模型；天枢的 prompt 由 tianshud 按 Agent 的上下文视图拼（第 6 章）。`TianshuChatModel`
记着上次已经交过几条，只把新的放进 `/llm` 请求的 `messages` 字段，tianshud 存成段追加进视图：

- 它自己生成的回复在 `additional_kwargs["tianshu_agent"]` 里记着 Agent ID，tianshud 生成时已经存进视图，不再带。
- 工具结果：`tianshu_tools()` 执行时已经把结果段映射进视图，ToolMessage 的 artifact 里是 `{"handle", "agent"}`，不再带；
  别的 Agent 的工具结果按句柄 `map`（正文不复制，7.2 节），没有授权时退回到复制正文。
- 别的 Agent 的回复按 assistant 消息带上，工具调用写成一句说明。

### 只接受天枢工具

`bind_tools` 默认只接受 `tianshu_tools()` 给的工具和字符串工具名。普通的 LangChain 工具会在 Agent 进程里直接执行，
绕过能力表、沙箱和审计，要用时显式传 `allow_local_tools=True`。

## 限制

- **视图只增不减。** 调用方把消息列表截短（比如自己做了摘要）时，视图里的旧段删不掉；适配器只带最后一条自己的回复之后的消息。
  压缩应当交给 tianshud（6.8 节的算法 6.1），不要在图里做。
- **节点函数要在模块顶层**，直接运行的脚本要有 `if __name__ == "__main__":`，否则子 Agent 加载文件时会再跑一遍图。
- **状态只能有 JSON 能表示的值和消息对象。** 从黑板还原时只允许还原消息（`allowed_objects="messages"`），因为黑板别的 Agent 也能写。
- **派生有开销**：每个节点多一次进程启动和两次黑板读写。节点很小、调用很密的图，可以只用 `TianshuChatModel` 和工具，整张图跑在一个 Agent 里。
- 子 Agent 的上下文继承靠 `inherit_ctx=true` 交给 tianshud；节点自己的消息仍按上面的规则只带新的。
- `tianshu_tools()` 现在只包了 `read_file`、`list_dir`、`grep`、`bash`，tianshud 加了新工具要在 `TOOL_SPECS` 里补参数说明。

## 验证

- `tests/test_langgraph_adapter.py`：只带新消息、工具结果按句柄进视图、别的 Agent 的消息、本地工具要显式打开；
  端到端用 `scenarios/swe/tests/fake_tianshud.py` 和模拟服务跑 `tests/lg_graph.py`：驱动者、planner、worker 三个 Agent，
  worker 的工具结果段只进视图一次，节点异常能传回图里。
- 12.03 在 openEuler 虚拟机上用真 tianshud（main 的 09e2737 加本分支）跑过 `tests/lg_graph.py`（模拟服务，worker 不调工具）：
  驱动者派生出两个子 Agent，`parent` 正确，各经网关调了一次模型，全部 EXITED(done)。
  注意：tianshud 只给 Agent 设 `TIANSHU_AGENT_ID`，socket 路径要从 tianshud 自己的环境变量 `TIANSHU_SOCK` 继承；
  只在配置文件里写 `socket:` 时 Agent 找不到 socket，启动 tianshud 时要同时设 `TIANSHU_SOCK`。
