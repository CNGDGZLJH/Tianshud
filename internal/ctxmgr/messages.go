package ctxmgr

// 6.9 节第 3 步：框架的消息格式（OpenAI messages）和段之间互相转换。
// 段到消息是 Assemble；消息到段是这里的 FromMessages、Import。

// KindOf 按消息的角色决定存成哪种段：system 是全局共享的系统段（没有所有者），
// tool 是工具结果（带 Taint），其余（user、assistant）是这个 Agent 私有的历史。
// 框架里每个角色不同的说明（“你是 Coder”）也是 system，会排在最前面破坏共享前缀；
// 这种内容应当用 Shared 或 Task 段单独建（见 6.4 节的注意）。
func KindOf(role string) Kind {
	switch role {
	case "system":
		return System
	case "tool":
		return ToolOut
	}
	return History
}

// FromMessages 把一串 OpenAI 格式的消息存成段，返回段 ID（顺序和消息一致），不改视图。
func (m *Manager) FromMessages(agent string, msgs []Message) []string {
	ids := make([]string, 0, len(msgs))
	for _, msg := range msgs {
		kind := KindOf(msg.Role)
		owner := agent
		if kind == System {
			owner = ""
		}
		ids = append(ids, m.PutTaint(kind, msg.Role, owner, msg.Content, kind == ToolOut))
	}
	return ids
}

// Import 把一串消息存成段并按顺序追加进 Agent 的当前视图，返回新视图。
// 把一个已有框架（LangGraph、AutoGen）的对话接进天枢时用。
func (m *Manager) Import(agent string, msgs []Message) (*View, error) {
	return m.AppendTo(agent, m.FromMessages(agent, msgs)...)
}
