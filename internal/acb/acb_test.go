package acb

import "testing"

// 迁移表自检：每个状态的合法后继不能包含自身，且所有目标态必须是已定义状态。
func TestTransitionsWellFormed(t *testing.T) {
	defined := map[State]bool{
		New: true, Ready: true, Thinking: true, Acting: true,
		Waiting: true, Suspended: true, Failed: true, Exited: true,
	}
	for from, tos := range transitions {
		if !defined[from] {
			t.Errorf("迁移表源态未定义: %s", from)
		}
		for _, to := range tos {
			if !defined[to] {
				t.Errorf("%s 的后继包含未定义状态 %s", from, to)
			}
			if to == from {
				t.Errorf("%s 的后继包含自身", from)
			}
		}
	}
}

// 表 3.1 语义的关键迁移逐条断言（冻结稿的行为规格）。
func TestCanTransitTable(t *testing.T) {
	cases := []struct {
		from, to State
		want     bool
	}{
		{New, Ready, true},        // 准入通过
		{New, Thinking, false},    // 不能跳过 READY
		{Ready, Waiting, true},    // 空信箱阻塞
		{Ready, Thinking, true},   // 被调度，发 LLM
		{Ready, Suspended, true},  // 挂起
		{Ready, Failed, true},     // READY 期崩溃（图 3.1 缺边，已报备 11.20）
		{Thinking, Acting, true},  // LLM 回了工具调用
		{Thinking, Waiting, true}, // 阻塞在别的 Agent 上
		{Thinking, Ready, true},   // 让出（时间片/重排队）
		{Acting, Thinking, true},  // 工具结果回模型
		{Acting, Exited, false},   // ★ 冻结前待确认：执行中不能直接结束
		{Acting, Failed, true},    // 工具崩了
		{Waiting, Ready, true},    // 收到消息被唤醒
		{Waiting, Suspended, true},
		{Suspended, Ready, true}, // resume
		{Failed, Ready, true},    // 容错重启
		{Failed, Thinking, false},
		{Exited, Ready, false}, // 终态不可复活，重启=新 ACB
	}
	for _, c := range cases {
		if got := CanTransit(c.from, c.to); got != c.want {
			t.Errorf("CanTransit(%s, %s) = %v, 期望 %v", c.from, c.to, got, c.want)
		}
	}
}

// EXITED 必须是唯一终态：任何状态都不能从 EXITED 迁移出去。
func TestExitedIsTerminal(t *testing.T) {
	if len(transitions[Exited]) != 0 {
		t.Errorf("EXITED 不应有后继，实际 %v", transitions[Exited])
	}
}
