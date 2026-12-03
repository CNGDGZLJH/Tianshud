# adapters/autogen

AutoGen 适配：替换它的模型客户端和代码执行器，让模型调用和工具调用都经过 tianshud（规划书 3.4 节「提示」）。负责人：安南。

代码在 `tianshu_autogen.py`，对应 AutoGen 0.4 以后的新接口（`autogen-agentchat`、`autogen-core`，锁在 0.7.5）。

## 用法

原来的 Agent 代码只换构造参数：

```python
from autogen_agentchat.agents import AssistantAgent, CodeExecutorAgent
import tianshu_autogen as ta

coder = AssistantAgent(
    "coder",
    model_client=ta.TianshuChatCompletionClient(),   # 代替 OpenAIChatCompletionClient
    tools=ta.tianshu_tools(["read_file", "grep"]),    # 工具查能力表、进沙箱
)
runner = CodeExecutorAgent("runner", code_executor=ta.TianshuCodeExecutor())  # 代替 LocalCommandLineCodeExecutor
```

程序作为一个任务交给 tianshud 启动（它就是一个 Agent），客户端和执行器默认用环境变量里的 Agent；也可以传 `agent=`。

## 设计

- **`TianshuChatCompletionClient`**（`ChatCompletionClient`）：`create` 变成 `POST /v1/agents/{id}/llm`，prompt 由 tianshud
  按上下文视图拼。AutoGen 每次整段重发历史，客户端记着上次交过几条，只把新消息放进请求的 `messages`；紧跟在后面的
  AssistantMessage 是自己上次的回复，tianshud 已经存进视图，跳过。工具调用回复转成 `FunctionCall`（`finish_reason="function_calls"`）。
  别的 Agent 发来的消息（`source` 不是 user）前面加 `[来源]`。`create_stream` 整条回复一次给出（tianshud 的 `/llm` 不流式）。
- **`TianshuCodeExecutor`**（`CodeExecutor`）：python 代码块经 `python3 -` 从 here-doc 读，shell 代码块原样，交给天枢的 `bash` 工具；
  一块失败就停，504（超时）记退出码 124，其余失败记 1，别的语言直接返回不支持。
- **`tianshu_tools()`**：`read_file`、`list_dir`、`grep`、`bash` 的 `FunctionTool`。失败时把原因作为结果给模型，不抛异常。
- **工具输出不重复进视图**：工具和执行器执行时已经把结果段映射进视图，正文记在进程里的一张表上；之后 FunctionExecutionResult
  正文相同的直接跳过，别的消息里原样出现这段输出时换成一句「这段输出已经作为工具结果段在上下文里」。
- **只接受天枢工具**：`create` 收到别的工具名默认报错，因为 AutoGen 会在本进程里直接执行它们，绕过能力表和沙箱；
  要用时传 `allow_local_tools=True`。

## 限制

- **视图只增不减。** 用 `BufferedChatCompletionContext` 这类会截短历史的 model_context 时，旧段删不掉，
  客户端只带最后一条回复之后的消息；压缩交给 tianshud（算法 6.1）。
- 一个客户端实例对应一个 Agent 的一段对话；两个 AutoGen Agent 不要共用一个客户端。
- 一个进程就是一个天枢 Agent。AutoGen 的多个 Agent 放在一个进程里时，它们在天枢看来是同一个 Agent（共用视图、配额和能力表）；
  要分开就每个 AutoGen Agent 一个进程，经天枢的信箱通信，或者用 LangGraph 适配器的「每个节点一个 Agent」。
- `count_tokens` 是粗估（中文按字、其余 4 字符一个），只给 AutoGen 自己判断剩余窗口用，真实用量看 ACB。
- tianshud 一次回复只解析一个工具调用，没有并行工具调用。

## 验证

- `tests/test_autogen_adapter.py`：只带新消息、工具调用和结果、本地工具要显式打开、执行器的命令和退出码、输出不重复；
  端到端用假 tianshud 和模拟服务跑原样的 `AssistantAgent`（带 `list_dir` 工具、`reflect_on_tool_use`）和 `CodeExecutorAgent`，
  检查视图里的段依次是 system、user、assistant、tool、assistant，工具输出只出现一次。
- 12.03 在 openEuler 虚拟机上用真 tianshud 跑过一个由 tianshud 启动的 `AssistantAgent`（模拟服务，不调工具），经网关拿到回复，EXITED(done)。
