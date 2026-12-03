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
	if outcome == "denied" || outcome == "approval_required" {
		kind = "policy.deny"
	}
	e := Event{Agent: agent, Kind: kind, Data: map[string]any{
		"role": role, "tool": tool, "outcome": outcome, "reason": reason,
	}}
	return a.hub.publish(e, func(record Event) error {
		if err := a.out.Encode(record); err != nil {
			return fmt.Errorf("写工具审计记录: %w", err)
		}
		return nil
	})
}
