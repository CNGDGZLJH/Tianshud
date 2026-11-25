package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestSendRecv(t *testing.T) {
	b, _ := NewMemBus()
	ctx := context.Background()
	if err := b.Send(ctx, Message{From: "a-1", To: "a-2", Kind: "request", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	m, err := b.Recv(ctx, "a-2")
	if err != nil {
		t.Fatal(err)
	}
	if m.Text != "hi" || m.From != "a-1" || m.ID == "" {
		t.Fatalf("消息不对：%+v", m)
	}
}

func TestBackpressure(t *testing.T) {
	b, _ := NewMemBus()
	ctx := context.Background()
	busy := 0
	for i := 0; i < 100; i++ {
		err := b.Send(ctx, Message{To: "a-1", Text: fmt.Sprint(i)})
		if errors.Is(err, ErrBusy) {
			busy++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if busy != 100-MailboxCap {
		t.Fatalf("容量 %d 发 100 应有 %d 条 ErrBusy，实际 %d", MailboxCap, 100-MailboxCap, busy)
	}
}

func TestRecvCancelAndHooks(t *testing.T) {
	var waited, woked bool
	b, _ := NewMemBus(WithWaitHooks(
		func(string) { waited = true },
		func(string) { woked = true },
	))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := b.Recv(ctx, "a-1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("应返回 ctx 取消，实际 %v", err)
	}
	if !waited || !woked {
		t.Fatalf("等待/唤醒回调应都被调用：waited=%v woked=%v", waited, woked)
	}
}

func TestPubSub(t *testing.T) {
	b, _ := NewMemBus()
	ctx := context.Background()
	_ = b.Subscribe("a-1", "patch")
	_ = b.Subscribe("a-2", "patch")
	if err := b.Publish(ctx, Message{From: "a-0", Topic: "patch", Text: "补丁已提交"}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"a-1", "a-2"} {
		m, err := b.Recv(ctx, a)
		if err != nil || m.Text != "补丁已提交" {
			t.Fatalf("%s 应收到发布：%+v %v", a, m, err)
		}
	}
}

func TestBoardCAS(t *testing.T) {
	b, _ := NewMemBus()
	if _, err := b.BoardGet("k"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("空键应 ErrNotFound，实际 %v", err)
	}
	v, err := b.BoardCAS("k", 0, json.RawMessage(`{"n":1}`))
	if err != nil || v != 1 {
		t.Fatalf("首次 CAS 应到版本 1：%d %v", v, err)
	}
	// 版本不匹配
	cur, err := b.BoardCAS("k", 0, json.RawMessage(`{"n":2}`))
	if !errors.Is(err, ErrVersion) || cur != 1 {
		t.Fatalf("版本不匹配应 ErrVersion 且返回当前版本 1：%d %v", cur, err)
	}
	// 正确版本
	v, err = b.BoardCAS("k", 1, json.RawMessage(`{"n":2}`))
	if err != nil || v != 2 {
		t.Fatalf("正确 CAS 应到版本 2：%d %v", v, err)
	}
	e, _ := b.BoardGet("k")
	if e.Version != 2 || string(e.Value) != `{"n":2}` {
		t.Fatalf("黑板内容不对：%+v", e)
	}
}

func TestConcurrentSendRecv(t *testing.T) {
	b, _ := NewMemBus()
	ctx := context.Background()
	const n = 100
	var wg sync.WaitGroup
	seen := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			agent := fmt.Sprintf("a-%d", i)
			if err := b.Send(ctx, Message{To: agent, Text: fmt.Sprint(i)}); err != nil {
				t.Errorf("send %d: %v", i, err)
				return
			}
			m, err := b.Recv(ctx, agent)
			if err != nil {
				t.Errorf("recv %d: %v", i, err)
				return
			}
			seen <- m.ID
		}(i)
	}
	wg.Wait()
	close(seen)
	ids := map[string]bool{}
	for id := range seen {
		if ids[id] {
			t.Fatalf("消息重复：%s", id)
		}
		ids[id] = true
	}
	if len(ids) != n {
		t.Fatalf("应收 %d 条不重，实际 %d", n, len(ids))
	}
}

func TestRecvWakesOnSend(t *testing.T) {
	b, _ := NewMemBus()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan Message, 1)
	go func() {
		m, err := b.Recv(ctx, "a-1")
		if err != nil {
			t.Errorf("recv: %v", err)
		}
		done <- m
	}()
	time.Sleep(20 * time.Millisecond)
	_ = b.Send(context.Background(), Message{To: "a-1", Text: "wake"})
	select {
	case m := <-done:
		if m.Text != "wake" {
			t.Fatalf("唤醒消息不对：%+v", m)
		}
	case <-time.After(time.Second):
		t.Fatal("recv 未被 send 唤醒")
	}
}
