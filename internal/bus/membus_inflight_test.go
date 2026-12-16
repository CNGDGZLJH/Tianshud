package bus

import (
	"context"
	"errors"
	"testing"
)

// 场景一的缺陷（12-16）：Agent 取走消息后、处理完之前崩溃，被重启后消息不能丢。
func TestRequeueRedeliversInflight(t *testing.T) {
	b, _ := NewMemBus()
	ctx := context.Background()
	for _, text := range []string{"活 1", "活 2"} {
		if err := b.Send(ctx, Message{From: "a-1", To: "a-2", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	m, err := b.Recv(ctx, "a-2")
	if err != nil || m.Text != "活 1" {
		t.Fatalf("第一次收信：%+v %v", m, err)
	}
	// 处理到一半崩溃，监督者重启前放回在途消息。
	if n := b.Requeue("a-2"); n != 1 {
		t.Fatalf("应放回 1 条，实际 %d", n)
	}
	again, err := b.Recv(ctx, "a-2")
	if err != nil || again.ID != m.ID || again.Text != "活 1" {
		t.Fatalf("重启后第一条应是原来那条：%+v %v", again, err)
	}
	// 再次收信 = 上一条处理完，结算在途；之后的重启不再重投它。
	next, err := b.Recv(ctx, "a-2")
	if err != nil || next.Text != "活 2" {
		t.Fatalf("第二条：%+v %v", next, err)
	}
	if n := b.Requeue("a-2"); n != 1 {
		t.Fatalf("此时在途的只有活 2，实际放回 %d", n)
	}
	last, _ := b.Recv(ctx, "a-2")
	if last.Text != "活 2" {
		t.Fatalf("应重投活 2，实际 %+v", last)
	}
	if n := b.Requeue("a-3"); n != 0 {
		t.Fatalf("没收过信的 Agent 不应放回消息，实际 %d", n)
	}
}

// 取走消息时调用方已经走了（长轮询中进程被杀、连接断开），消息不能写进死连接。
func TestTakeAfterCancelKeepsMessage(t *testing.T) {
	b, _ := NewMemBus()
	if err := b.Send(context.Background(), Message{To: "a-2", Text: "活"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.Recv(ctx, "a-2"); !errors.Is(err, context.Canceled) {
		t.Fatalf("应返回取消，实际 %v", err)
	}
	m, err := b.Recv(context.Background(), "a-2")
	if err != nil || m.Text != "活" {
		t.Fatalf("取消的那次不应吞掉消息：%+v %v", m, err)
	}
}

// 落盘的消息仍在取走时标记投递（tianshud 重启不重投已取走的），行为不变。
func TestInflightMarkedDeliveredOnTake(t *testing.T) {
	l := &memLog{}
	b, _ := NewMemBus(WithLog(l))
	ctx := context.Background()
	if err := b.Send(ctx, Message{ID: "m-1", To: "a-2", Text: "活"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Recv(ctx, "a-2"); err != nil {
		t.Fatal(err)
	}
	b.Requeue("a-2")
	if _, err := b.Recv(ctx, "a-2"); err != nil {
		t.Fatal(err)
	}
	if len(l.delivered) != 1 || l.delivered[0] != "m-1" {
		t.Fatalf("重投不应重复标记投递：%v", l.delivered)
	}
}

type memLog struct{ delivered []string }

func (l *memLog) Append(Message) error          { return nil }
func (l *memLog) Pending() ([]Message, error)   { return nil, nil }
func (l *memLog) MarkDelivered(id string) error { l.delivered = append(l.delivered, id); return nil }
