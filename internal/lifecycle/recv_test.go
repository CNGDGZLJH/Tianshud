package lifecycle

import (
	"context"
	"testing"
	"tianshu/internal/acb"
	"tianshu/internal/bus"
	"tianshu/internal/store"
	"time"
)

func TestMailboxWaitLifecycle(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	m := NewManager(st, nil)
	const id = "a-test"
	m.acbs[id] = &acb.ACB{ID: id, State: acb.Ready}
	entered := make(chan struct{}, 2)
	b, err := bus.NewMemBus(bus.WithRecvWait(func(id string) func() { end := m.BeginRecvWait(id); entered <- struct{}{}; return end }))
	if err != nil {
		t.Fatal(err)
	}
	state := func(want acb.State) {
		t.Helper()
		a, e := m.Get(id)
		if e != nil || a.State != want {
			t.Fatalf("%+v err=%v want %s", a, e, want)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	one, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 2)
	for _, c := range []context.Context{one, ctx} {
		go func() { _, err := b.Recv(c, id); done <- err }()
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	state(acb.Waiting)
	stop()
	if e := <-done; e != context.Canceled {
		t.Fatal(e)
	}
	state(acb.Waiting)
	if err = b.Send(ctx, bus.Message{To: id}); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	state(acb.Ready)
	end := m.BeginRecvWait(id)
	if err = m.Transit(id, acb.Exited, "killed"); err != nil {
		t.Fatal(err)
	}
	end()
	state(acb.Exited)
}
