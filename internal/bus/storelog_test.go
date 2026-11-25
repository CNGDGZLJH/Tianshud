package bus

import (
	"context"
	"testing"

	"tianshu/internal/store"
)

func TestPersistenceRestart(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	log := NewStoreLog(st)
	ctx := context.Background()

	b1, err := NewMemBus(WithLog(log))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := b1.Send(ctx, Message{To: "a-1", Text: string(rune('A' + i))}); err != nil {
			t.Fatal(err)
		}
	}
	// 模拟重启：新总线从日志恢复未投递消息。
	b2, err := NewMemBus(WithLog(log))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for i := 0; i < 3; i++ {
		m, err := b2.Recv(ctx, "a-1")
		if err != nil {
			t.Fatal(err)
		}
		got[m.Text] = true
	}
	if !got["A"] || !got["B"] || !got["C"] {
		t.Fatalf("重启后应恢复 3 条：%v", got)
	}
	// 已投递标记后，再次重启不应再有未投递消息。
	b3, err := NewMemBus(WithLog(log))
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := b3.Recv(cctx, "a-1"); err == nil {
		t.Fatal("投递完成后不应再有未投递消息")
	}
}
