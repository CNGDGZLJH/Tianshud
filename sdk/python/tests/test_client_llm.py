"""Agent.llm 带新消息（框架适配器用）。假 tianshud 复用 test_client.py 里的。"""

from test_client import FakeDaemon, sock  # noqa: F401  sock 是 fixture

import tianshu


def test_llm_with_new_messages(sock):  # noqa: F811
    me = tianshu.connect(sock, agent_id="a-1").self()
    ctx = me.context()
    me.llm(ctx, tools=["bash"], messages=[{"role": "user", "content": "再跑一次测试"}])
    assert FakeDaemon.seen[-1][3] == {"tools": ["bash"], "messages": [{"role": "user", "content": "再跑一次测试"}]}
    me.llm(ctx)
    assert FakeDaemon.seen[-1][3] == {"tools": []}, "不带新消息时不发 messages 字段"
