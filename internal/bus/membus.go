// membus.go 是 Bus 的进程内实现（规划书第 7 章）：信箱、发布订阅、黑板。
// 总线在 tianshud 内存里；可选 Log 把每条消息先追加到 SQLite 再投递，
// 重启后未投递的消息仍能收到（7.4）。消息只传上下文句柄 Refs，不复制正文（7.2）。
package bus

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
)

// ErrNotFound 表示黑板键不存在。
var ErrNotFound = errors.New("bus: 黑板键不存在")

// Log 是消息持久化接口（7.4）。nil 表示不持久化（纯内存，开发/测试用）。
// 实现见 storelog.go（SQLite messages 表）。
type Log interface {
	Append(m Message) error        // 投递前先落盘
	Pending() ([]Message, error)   // 重启时取未投递的消息
	MarkDelivered(id string) error // 投递成功后标记
}

// MemBus 是并发安全的进程内总线。
type MemBus struct {
	mu     sync.Mutex
	boxes  map[string]chan Message
	subs   map[string]map[string]bool
	board  map[string]Entry
	sendMu sync.Mutex
	log    Log

	// inflight 记每个 Agent 已经取走、还没处理完的消息（取走即视为在途，
	// 下一次 Recv 或 Requeue 时结算）。redo 是 Requeue 放回来、要先于信箱
	// 投递的消息。两者都只在内存里，见 Requeue 的说明。
	inflight map[string][]Message
	redo     map[string][]Message

	beginWait func(string) func()
	onWait    func(agent string) // 进入阻塞前调用（lifecycle 注入：THINKING→WAITING）
	onWake    func(agent string) // 被唤醒后调用（WAITING→READY）
}

// Option 配置 MemBus。
type Option func(*MemBus)

// WithLog 注入持久化。
func WithLog(l Log) Option { return func(b *MemBus) { b.log = l } }

// WithWaitHooks 注入等待/唤醒回调，由生命周期模块用来改 ACB 状态。
func WithWaitHooks(onWait, onWake func(string)) Option {
	return func(b *MemBus) { b.onWait, b.onWake = onWait, onWake }
}

// WithRecvWait 为每次阻塞收信取得独立的结束回调，支持并发和取消。
func WithRecvWait(begin func(string) func()) Option {
	return func(b *MemBus) { b.beginWait = begin }
}

// NewMemBus 创建总线，并把持久化里未投递的消息重新入队。
func NewMemBus(opts ...Option) (*MemBus, error) {
	b := &MemBus{
		boxes: map[string]chan Message{},
		subs:  map[string]map[string]bool{},
		board: map[string]Entry{},

		inflight: map[string][]Message{},
		redo:     map[string][]Message{},
	}
	for _, o := range opts {
		o(b)
	}
	if b.log != nil {
		pending, err := b.log.Pending()
		if err != nil {
			return nil, fmt.Errorf("bus: 恢复未投递消息: %w", err)
		}
		for _, m := range pending {
			box := b.mailbox(m.To)
			select {
			case box <- m:
			default: // 信箱已满，丢弃最旧不可取；保留在日志里下次再试
			}
		}
	}
	return b, nil
}

// mailbox 取（或建）一个 Agent 的有界信箱（容量 MailboxCap）。调用方不需持锁。
func (b *MemBus) mailbox(agent string) chan Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	box, ok := b.boxes[agent]
	if !ok {
		box = make(chan Message, MailboxCap)
		b.boxes[agent] = box
	}
	return box
}

// Send 点对点发消息；对方信箱满时返回 ErrBusy（背压，7.3）。
func (b *MemBus) Send(ctx context.Context, m Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.To == "" {
		return errors.New("bus: 点对点消息缺少 to")
	}
	b.sendMu.Lock()
	defer b.sendMu.Unlock()
	box := b.mailbox(m.To)
	if len(box) == cap(box) {
		return ErrBusy
	}
	if m.ID == "" {
		m.ID = rand.Text()
	}
	m.Refs = slices.Clone(m.Refs)
	if b.log != nil {
		if err := b.log.Append(m); err != nil {
			return fmt.Errorf("bus: 持久化: %w", err)
		}
	}
	box <- m
	return nil
}

// Recv 阻塞直到有消息或 ctx 取消。真正进入阻塞前调 onWait，唤醒后调 onWake。
//
// 在途消息（12-16 修，E4 场景一）：Agent 再次调 Recv，说明它处理完了上一次
// 取走的消息，这时结算掉它的在途记录；取走后还没再收信就崩溃、被监督者重启，
// Restart 调 Requeue 把在途消息放回来，新一代进程第一次 Recv 先拿到它。
// 语义是「至少一次」：处理到一半崩溃的那条会被重新处理一遍。
func (b *MemBus) Recv(ctx context.Context, agent string) (Message, error) {
	box := b.mailbox(agent)
	b.mu.Lock()
	delete(b.inflight, agent) // 上一条已处理完
	if q := b.redo[agent]; len(q) > 0 {
		m := q[0]
		if len(q) == 1 {
			delete(b.redo, agent)
		} else {
			b.redo[agent] = q[1:]
		}
		b.inflight[agent] = append(b.inflight[agent], m)
		b.mu.Unlock()
		return m, nil
	}
	b.mu.Unlock()
	// 已有消息则直接取，不进入 WAITING。
	select {
	case m := <-box:
		return b.take(ctx, agent, m)
	default:
	}
	if b.beginWait != nil {
		if err := ctx.Err(); err != nil {
			return Message{}, err
		}
		end := b.beginWait(agent)
		if end != nil {
			defer end()
		}
	}
	if b.onWait != nil {
		b.onWait(agent)
	}
	select {
	case m := <-box:
		if b.onWake != nil {
			b.onWake(agent)
		}
		return b.take(ctx, agent, m)
	case <-ctx.Done():
		if b.onWake != nil {
			b.onWake(agent)
		}
		return Message{}, ctx.Err()
	}
}

// take 记下取走的消息。调用方已经走了（ctx 取消，例如 Agent 进程在长轮询中
// 被杀、连接断开）时不交出去，放回 redo 队首，免得消息写进一个死连接。
func (b *MemBus) take(ctx context.Context, agent string, m Message) (Message, error) {
	b.mu.Lock()
	if err := ctx.Err(); err != nil {
		b.redo[agent] = append([]Message{m}, b.redo[agent]...)
		b.mu.Unlock()
		return Message{}, err
	}
	b.inflight[agent] = append(b.inflight[agent], m)
	b.mu.Unlock()
	b.delivered(m)
	return m, nil
}

// Requeue 把 Agent 取走但没处理完的消息放回去，下次 Recv 最先拿到，返回放回的条数。
// 生命周期在重启 Agent（监督者重启崩溃、OOM、挂死的 Agent，或 rest_for_one 连带
// 重启的兄弟）、新进程起来之前调用。
//
// 局限：在途记录只在内存里，tianshud 自己重启后不再有；同一个 Agent 并发收信时，
// 任一次 Recv 都会结算全部在途消息（SDK 和三个场景都是单线程收信）。
func (b *MemBus) Requeue(agent string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	q := b.inflight[agent]
	delete(b.inflight, agent)
	if len(q) == 0 {
		return 0
	}
	b.redo[agent] = append(q, b.redo[agent]...)
	return len(q)
}

func (b *MemBus) delivered(m Message) {
	if b.log != nil {
		_ = b.log.MarkDelivered(m.ID) // 标记失败不影响本次投递，重启会重投
	}
}

// Publish 发布到主题，给每个订阅者的信箱投递一份（只复制消息头，refs 是段 ID）。
// 订阅者信箱满时跳过该订阅者（多播尽力而为），不阻塞发布方。
func (b *MemBus) Publish(ctx context.Context, m Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.Topic == "" {
		return errors.New("bus: 发布消息缺少 topic")
	}
	b.mu.Lock()
	subs := make([]string, 0, len(b.subs[m.Topic]))
	for a := range b.subs[m.Topic] {
		subs = append(subs, a)
	}
	b.mu.Unlock()
	for _, a := range subs {
		delivery := m
		delivery.To = a
		delivery.ID = "" // 每个订阅信箱独立确认投递
		if err := b.Send(ctx, delivery); err != nil && !errors.Is(err, ErrBusy) {
			return err
		}
	}
	return nil
}

// Subscribe 订阅主题。
func (b *MemBus) Subscribe(agent, topic string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subs[topic] == nil {
		b.subs[topic] = map[string]bool{}
	}
	b.subs[topic][agent] = true
	return nil
}

// BoardGet 读黑板；键不存在返回 ErrNotFound。
func (b *MemBus) BoardGet(key string) (Entry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.board[key]
	if !ok {
		return Entry{}, ErrNotFound
	}
	e.Value = slices.Clone(e.Value)
	return e, nil
}

// BoardCAS 版本号等于 version 时写入，返回新版本号；不匹配返回 ErrVersion 和当前版本。
// 键不存在时当前版本视为 0。
func (b *MemBus) BoardCAS(key string, version int64, value json.RawMessage) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur := b.board[key]
	if cur.Version != version {
		return cur.Version, ErrVersion
	}
	nv := version + 1
	b.board[key] = Entry{Value: slices.Clone(value), Version: nv}
	return nv, nil
}

// 编译期检查：MemBus 实现了 Bus。
var _ Bus = (*MemBus)(nil)
