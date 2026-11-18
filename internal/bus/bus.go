// Package bus 是 Agent 间的通信总线（规划书第 7 章）：信箱、发布订阅、黑板。
//
// 负责人：刘金河。
// 骨架：这里只给出接口，负责人可以整体改写。
//
// 消息里只放一句话和上下文段的句柄（Refs），不复制正文（7.2 节）。
package bus

import (
	"context"
	"encoding/json"
	"errors"
)

// MailboxCap 是每个信箱的容量上限（7.3 节）。
const MailboxCap = 64

// ErrBusy 表示对方信箱已满（背压），由发送方决定等待还是换人。
var ErrBusy = errors.New("bus: 对方信箱已满")

// ErrVersion 表示黑板 CAS 时版本号不匹配。
var ErrVersion = errors.New("bus: 黑板版本号不匹配")

// Message 是统一的消息格式（7.1 节）。
type Message struct {
	ID         string   `json:"id"`          // m-<递增号>
	From       string   `json:"from"`        // 发送方 Agent
	To         string   `json:"to"`          // 接收方 Agent；发布消息时为空
	Topic      string   `json:"topic"`       // 发布订阅的主题；点对点时为空
	Kind       string   `json:"kind"`        // request、reply、notify、timeout
	Text       string   `json:"text"`        // 一句话正文
	Refs       []string `json:"refs"`        // 上下文段句柄，例如 "seg:9f2c41"
	ReplyTo    string   `json:"reply_to"`    // 回复哪条消息
	DeadlineMS int64    `json:"deadline_ms"` // 请求的截止时间，0 表示不限
}

// Entry 是黑板上的一项。
type Entry struct {
	Value   json.RawMessage `json:"value"`
	Version int64           `json:"version"`
}

// Bus 是通信总线。
type Bus interface {
	// Send 点对点发消息；对方信箱满时返回 ErrBusy。
	Send(ctx context.Context, m Message) error
	// Recv 阻塞到有消息或 ctx 取消；阻塞期间 Agent 进入 WAITING。
	Recv(ctx context.Context, agent string) (Message, error)
	// Publish 发布到主题，每个订阅者的信箱投递一份。
	Publish(ctx context.Context, m Message) error
	// Subscribe 订阅主题。
	Subscribe(agent, topic string) error
	// BoardGet 读黑板。
	BoardGet(key string) (Entry, error)
	// BoardCAS 在版本号等于 version 时写入，返回新版本号；不匹配时返回 ErrVersion 和当前版本。
	BoardCAS(key string, version int64, value json.RawMessage) (int64, error)
}
