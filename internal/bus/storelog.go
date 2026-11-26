// storelog.go 把 bus.Log 接到 SQLite（store 的 messages 表），实现 7.4 的
// “每条消息先落盘再投递、重启恢复未投递”。
package bus

import (
	"encoding/json"
	"fmt"

	"tianshu/internal/store"
)

// StoreLog 用 store.Store 持久化消息。
type StoreLog struct{ St *store.Store }

// NewStoreLog 包装一个已打开的 store。
func NewStoreLog(st *store.Store) StoreLog { return StoreLog{St: st} }

// Append 投递前落盘。
func (l StoreLog) Append(m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("bus: 序列化消息: %w", err)
	}
	return l.St.AppendMessage(m.ID, m.To, m.Topic, string(b))
}

// Pending 取未投递的消息。
func (l StoreLog) Pending() ([]Message, error) {
	rows, err := l.St.PendingMessages()
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(rows))
	for _, r := range rows {
		var m Message
		if err := json.Unmarshal([]byte(r.Payload), &m); err != nil {
			return nil, fmt.Errorf("bus: 反序列化消息 %s: %w", r.ID, err)
		}
		out = append(out, m)
	}
	return out, nil
}

// MarkDelivered 标记已投递。
func (l StoreLog) MarkDelivered(id string) error { return l.St.MarkMessageDelivered(id) }

var _ Log = StoreLog{}
