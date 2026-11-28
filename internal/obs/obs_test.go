package obs

import "testing"

func TestSubscribeAgentFiltersBeforeBuffering(t *testing.T) {
	h := NewHub()
	ch, cancel := h.SubscribeAgent("a-1", 1)
	defer cancel()
	for _, agent := range []string{"a-2", "", "a-1", "a-1"} {
		h.Publish(Event{Agent: agent})
	}
	select {
	case e := <-ch:
		if e.Agent != "a-1" || e.Seq != 3 {
			t.Fatalf("收到其他事件或覆盖了已入队的事件：%+v", e)
		}
	default:
		t.Fatal("本 Agent 的事件未入队")
	}
}

func TestHub(t *testing.T) {
	h := NewHub()
	ch, cancel := h.Subscribe(4)
	h.Publish(Event{Kind: "agent.state", Agent: "a-1"})
	h.Publish(Event{Kind: "llm.call", Agent: "a-1"})

	e1, e2 := <-ch, <-ch
	if e1.Seq != 1 || e2.Seq != 2 || e1.Time.IsZero() {
		t.Fatalf("序号或时间不对：%+v %+v", e1, e2)
	}
	cancel()
	if _, ok := <-ch; ok {
		t.Fatal("取消订阅后通道应当关闭")
	}
	cancel()                    // 重复取消不应 panic
	h.Publish(Event{Kind: "x"}) // 没有订阅者时不应阻塞
}
