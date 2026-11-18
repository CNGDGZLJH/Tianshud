package acb

import "testing"

func TestCanTransit(t *testing.T) {
	cases := []struct {
		from, to State
		want     bool
	}{
		{New, Ready, true},
		{Ready, Thinking, true},
		{Thinking, Acting, true},
		{Acting, Thinking, true},
		{Failed, Ready, true},
		{Exited, Ready, false},  // 退出以后不能复活
		{Acting, Exited, false}, // 工具调用中不能直接退出，要先回到 THINKING 或进 FAILED
		{New, Thinking, false},  // 必须先经过准入
	}
	for _, c := range cases {
		if got := CanTransit(c.from, c.to); got != c.want {
			t.Errorf("CanTransit(%s, %s) = %v，期望 %v", c.from, c.to, got, c.want)
		}
	}
}
