// messages.go 是通信总线的持久化表（规划书 7.4）：每条消息投递前先追加，
// 投递成功标记 delivered；tianshud 重启后取未投递的消息重新入队。
package store

import (
	"fmt"
	"time"
)

// MessageRow 是一条持久化消息（正文以 JSON 存放，由 bus 序列化/反序列化）。
type MessageRow struct {
	ID      string
	To      string
	Topic   string
	Payload string
}

// AppendMessage 投递前落盘。重复 ID 返回错误，避免两个信封共用一个确认位。
func (s *Store) AppendMessage(id, to, topic, payload string) error {
	_, err := s.db.Exec(
		`INSERT INTO messages(id,to_agent,topic,json,delivered,at) VALUES(?,?,?,?,0,?)`,
		id, to, topic, payload, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("store: 追加消息 %s: %w", id, err)
	}
	return nil
}

// PendingMessages 返回所有未投递的消息（重启恢复用），按写入顺序。
func (s *Store) PendingMessages() ([]MessageRow, error) {
	rows, err := s.db.Query(
		`SELECT id,to_agent,topic,json FROM messages WHERE delivered=0 ORDER BY rowid`)
	if err != nil {
		return nil, fmt.Errorf("store: 查未投递消息: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []MessageRow
	for rows.Next() {
		var r MessageRow
		if err := rows.Scan(&r.ID, &r.To, &r.Topic, &r.Payload); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkMessageDelivered 标记一条消息已投递。
func (s *Store) MarkMessageDelivered(id string) error {
	_, err := s.db.Exec(`UPDATE messages SET delivered=1 WHERE id=?`, id)
	if err != nil {
		return fmt.Errorf("store: 标记消息 %s: %w", id, err)
	}
	return nil
}
