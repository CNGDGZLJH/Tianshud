package obs

import "testing"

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
