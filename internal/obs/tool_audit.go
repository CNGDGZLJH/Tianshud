package obs

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"
)

// ToolAudit 把工具调用逐行写入宿主审计日志，再向在线订阅者发送同一条事件。
type ToolAudit struct {
	mu  sync.Mutex
	out *json.Encoder
	hub *Hub
}

func NewToolAudit(w io.Writer, hub *Hub) *ToolAudit {
	return &ToolAudit{out: json.NewEncoder(w), hub: hub}
}

// Record 只接收服务端可公开的结论；参数、输出和宿主错误不进入审计记录。
func (a *ToolAudit) Record(agent, role, tool, outcome, reason string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	kind := "tool.call"
	if outcome == "denied" {
		kind = "policy.deny"
	}
	e := Event{Time: time.Now().UTC(), Agent: agent, Kind: kind, Data: map[string]any{
		"role": role, "tool": tool, "outcome": outcome, "reason": reason,
	}}
	if err := a.out.Encode(e); err != nil {
		return fmt.Errorf("写工具审计记录: %w", err)
	}
	if a.hub != nil {
		a.hub.Publish(e)
	}
	return nil
}
