// Package obs 是可观测性（规划书 8.7 节）：运行时事件和 eBPF 采集的内核事件，
// 经 GET /v1/events 以 SSE 推给观测面板和 tsctl。
//
// 负责人：王浩（观测面板前端 web/ 归安南）。
// 骨架：事件类型加一个进程内的广播器 Hub。负责人可以整体改写。
package obs

import (
	"sync"
	"time"
)

// Event 是一条事件。Kind 的取值约定：
//
//	agent.state     状态转换（Data: from、to、reason）
//	llm.call        模型调用（Data: prompt_tokens、cached_tokens、latency_ms）
//	tool.call       工具调用
//	bus.msg         消息
//	ctx.compressed  上下文压缩（Data: before、after）
//	policy.deny     拦截
//	kernel.*        eBPF 采集的内核事件
type Event struct {
	Seq   uint64         `json:"seq"`
	Time  time.Time      `json:"time"`
	Kind  string         `json:"kind"`
	Agent string         `json:"agent,omitempty"`
	Data  map[string]any `json:"data,omitempty"`
}

// Hub 把事件广播给全部订阅者。订阅者处理不过来时丢弃事件，不阻塞发布方。
type Hub struct {
	mu   sync.Mutex
	seq  uint64
	subs map[chan Event]string
}

// NewHub 新建一个广播器。
func NewHub() *Hub { return &Hub{subs: map[chan Event]string{}} }

// Publish 发布一条事件，自动填序号和时间。
func (h *Hub) Publish(e Event) {
	_ = h.publish(e, nil)
}

// 持久化和广播共用同一序号；只有已写入的审计事件才能对订阅者可见。
func (h *Hub) publish(e Event, persist func(Event) error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	e.Seq = h.seq + 1
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	if persist != nil {
		if err := persist(e); err != nil {
			return err
		}
	}
	h.seq = e.Seq
	for ch, agent := range h.subs {
		if agent != "" && e.Agent != agent {
			continue
		}
		select {
		case ch <- e:
		default: // 订阅者太慢，丢掉这一条
		}
	}
	return nil
}

// Subscribe 订阅事件，返回事件通道和取消函数。buf 是通道容量。
func (h *Hub) Subscribe(buf int) (<-chan Event, func()) {
	return h.SubscribeAgent("", buf)
}

// SubscribeAgent 在入队前按 Agent 过滤，空标识用于进程内的全局订阅。
func (h *Hub) SubscribeAgent(agent string, buf int) (<-chan Event, func()) {
	ch := make(chan Event, buf)
	h.mu.Lock()
	h.subs[ch] = agent
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
}
