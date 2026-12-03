package obs

import (
	"encoding/json"
	"fmt"
	"io"
)

// ToolAudit 把工具调用逐行写入宿主审计日志，再向在线订阅者发送同一条事件。
type ToolAudit struct {
	out *json.Encoder
	hub *Hub
}

func NewToolAudit(w io.Writer, hub *Hub) *ToolAudit {
	if hub == nil {
		hub = NewHub()
	}
	return &ToolAudit{out: json.NewEncoder(w), hub: hub}
}

// Record 只接收服务端可公开的结论；参数、输出和宿主错误不进入审计记录。
func (a *ToolAudit) Record(agent, role, tool, outcome, reason string) error {
	kind := "tool.call"
	if outcome == "denied" {
		kind = "policy.deny"
	}
	e := Event{Agent: agent, Kind: kind, Data: map[string]any{
		"role": role, "tool": tool, "outcome": outcome, "reason": reason,
	}}
	return a.hub.publish(e, a.persist)
}

// RecordEvent 把运行时以外来源的拦截（目前是 eBPF LSM 的拒绝，规划书 8.3、8.5 节）写进同一份审计日志，
// 再广播给订阅者；和 Record 共用序号和写入方式。调用方给的 Kind、Agent、Data 原样记下。
func (a *ToolAudit) RecordEvent(e Event) error {
	return a.hub.publish(e, a.persist)
}

// persist 在 hub 的锁里把一条已编号的事件写成审计日志的一行。
func (a *ToolAudit) persist(record Event) error {
	if err := a.out.Encode(record); err != nil {
		return fmt.Errorf("写审计记录: %w", err)
	}
	return nil
}
