package ctxmgr

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// 一步 Agent 工作：带思考的工具调用回复、一段中等大小的工具输出（不到换出门槛）、一句用户追问。
func step(t *testing.T, m *Manager, agent string, i int) {
	t.Helper()
	think := "<think>" + strings.Repeat("先看看第 "+fmt.Sprint(i)+" 个失败的测试。", 20) + "</think>"
	call := m.Put(History, "assistant", agent, think+fmt.Sprintf(`{"tool": "bash", "args": {"cmd": "pytest -k case%d"}}`, i))
	out, _ := m.PutToolResult(agent, "bash", strings.Repeat(fmt.Sprintf("case%d line ok\n", i), 380))
	next := m.Put(History, "user", agent, fmt.Sprintf("第 %d 步完成，继续。", i))
	if _, err := m.Map(agent, call, out, next); err != nil {
		t.Fatal(err)
	}
}

// 验收标准第 4 条的机制部分：预算 8K 跑 40 步，每步压缩后视图都不超预算；系统提示和任务一直在最前面。
func TestFitKeepsFortyStepsWithinBudget(t *testing.T) {
	m := NewManager()
	m.Policy.Summarize = true
	m.DefaultBudget = 8000
	sys := m.Put(System, "system", "", "你是 Coder。")
	task := m.Put(Task, "user", "", "issue：intword(0) 应当返回 0")
	if _, err := m.Map("a-1", sys, task); err != nil {
		t.Fatal(err)
	}
	calls := 0
	sum := func(msgs []Message) (string, error) {
		calls++
		return fmt.Sprintf("已经跑过 %d 条消息里的测试，确定 intword 在 0 上出错。", len(msgs)), nil
	}
	steps := map[string]int{}
	for i := 1; i <= 40; i++ {
		step(t, m, "a-1", i)
		res, err := m.Fit("a-1", sum)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range res.Steps {
			steps[s]++
		}
		v := m.ViewOf("a-1")
		if tok := m.Tokens(v); tok > v.Budget {
			t.Fatalf("第 %d 步压缩后视图 %d token，超过预算 %d（%v）", i, tok, v.Budget, res.Steps)
		}
		msgs := m.Assemble(v)
		if msgs[0].Content != "你是 Coder。" || !strings.HasPrefix(msgs[1].Content, "issue：") {
			t.Fatalf("第 %d 步以后前缀变了：%v", i, msgs[:2])
		}
		if last := msgs[len(msgs)-1].Content; last != fmt.Sprintf("第 %d 步完成，继续。", i) {
			t.Fatalf("第 %d 步以后最后一条应当是刚说的话：%q", i, last)
		}
	}
	if steps["swap"] == 0 || steps["drop"] == 0 || steps["summarize"] == 0 || calls == 0 {
		t.Fatalf("40 步里换出、丢弃、摘要都应当用到过：%v，摘要 %d 次", steps, calls)
	}
}

// 第 1 步：从最旧的工具结果开始换成存根，够了就停；换出的内容仍能用 ctx_read 读到。
func TestFitSwapsOldestToolOutputFirst(t *testing.T) {
	m := NewManager()
	var outs []string
	for i := range 3 {
		o, _ := m.PutToolResult("a-1", "bash", strings.Repeat(fmt.Sprintf("out%d\n", i), 1000)) // 约 1250 token
		outs = append(outs, o)
	}
	if _, err := m.Map("a-1", outs...); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetBudget("a-1", 3000); err != nil {
		t.Fatal(err)
	}
	res, err := m.Fit("a-1", nil)
	if err != nil || len(res.Steps) != 1 || res.Steps[0] != "swap" || res.After > 2100 {
		t.Fatalf("应当只换出就够：%+v %v", res, err)
	}
	v := m.ViewOf("a-1")
	first, _ := m.Get(v.Refs[0])
	if first.Full != outs[0] || v.Refs[2] != outs[2] {
		t.Fatalf("应当先换出最旧的，最新的不动：%v", v.Refs)
	}
	if got, err := m.ReadLines("a-1", outs[0], 1, 2); err != nil || !strings.Contains(got, "out0") {
		t.Fatalf("换出以后应当还能读回：%v %s", err, got)
	}
	if old, _ := m.ViewAt("a-1", v.Version-1); len(old.Refs) != 3 || old.Refs[0] != outs[0] {
		t.Fatal("旧版本视图应当保留")
	}
}

// 第 2 步：最后一条回复之前的思考丢掉，最后一条保留。
func TestFitDropsFinishedThinking(t *testing.T) {
	m := NewManager()
	long := "<think>" + strings.Repeat("想", 900) + "</think>"
	a := m.Put(History, "assistant", "a-1", long+"先跑测试")
	b := m.Put(History, "assistant", "a-1", long+"再改代码")
	if _, err := m.Map("a-1", a, b); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetBudget("a-1", 1500); err != nil {
		t.Fatal(err)
	}
	res, err := m.Fit("a-1", nil)
	if err != nil || len(res.Steps) != 1 || res.Steps[0] != "drop" {
		t.Fatalf("应当只丢思考：%+v %v", res, err)
	}
	msgs := m.Assemble(m.ViewOf("a-1"))
	if msgs[0].Content != "先跑测试" || !strings.HasPrefix(msgs[1].Content, "<think>") {
		t.Fatalf("早的思考丢掉、最后一条保留：%q / %.20q", msgs[0].Content, msgs[1].Content)
	}
}

// 第 3 步：摘要替换最旧的一半历史，放在被替换的第一段的位置；摘要失败时退到重置，调用不中断。
func TestFitSummarizeAndResetFallback(t *testing.T) {
	setup := func() *Manager {
		m := NewManager()
		m.Policy.Summarize = true
		sys := m.Put(System, "system", "", "你是 Coder。")
		if _, err := m.Map("a-1", sys); err != nil {
			t.Fatal(err)
		}
		for i := range 8 {
			h := m.Put(History, "user", "a-1", fmt.Sprintf("第 %d 句：", i)+strings.Repeat("记录", 150))
			if _, err := m.Map("a-1", h); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := m.SetBudget("a-1", 1500); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := setup()
	var got []Message
	res, err := m.Fit("a-1", func(msgs []Message) (string, error) { got = msgs; return "做过 0 到 3 句的事。", nil })
	if err != nil || !strings.Contains(strings.Join(res.Steps, ","), "summarize") {
		t.Fatalf("应当用到摘要：%+v %v", res, err)
	}
	if len(got) != 4 || !strings.HasPrefix(got[0].Content, "第 0 句") {
		t.Fatalf("应当把最旧的一半（4 句）交给摘要：%d 句", len(got))
	}
	msgs := m.Assemble(m.ViewOf("a-1"))
	if msgs[0].Role != "system" || !strings.Contains(msgs[1].Content, "【之前工作的摘要】") || !strings.HasPrefix(msgs[2].Content, "第 4 句") {
		t.Fatalf("摘要应当在被替换的历史的位置上：%v", msgs[:3])
	}
	if s, _ := m.Get(m.ViewOf("a-1").Refs[1]); s.Kind != Summary || s.Owner != "a-1" {
		t.Fatalf("摘要段的 Kind、所有者不对：%+v", s)
	}

	m = setup()
	res, err = m.Fit("a-1", func([]Message) (string, error) { return "", errors.New("后端挂了") })
	if err != nil || res.SummaryErr == nil || res.Steps[len(res.Steps)-1] != "reset" {
		t.Fatalf("摘要失败应当退到重置：%+v %v", res, err)
	}
	msgs = m.Assemble(m.ViewOf("a-1"))
	if len(msgs) != 2 || msgs[0].Role != "system" || !strings.HasPrefix(msgs[1].Content, "第 7 句") {
		t.Fatalf("重置后只留系统提示和最后一条历史：%d 条", len(msgs))
	}
	if res.After > 1500 {
		t.Fatalf("重置后应当在预算内：%d", res.After)
	}
}

// 没超预算、预算为 0、或者关了压缩时什么也不做，不产生新版本。
func TestFitNoop(t *testing.T) {
	m := NewManager()
	h := m.Put(History, "user", "a-1", strings.Repeat("字", 500))
	if _, err := m.Map("a-1", h); err != nil {
		t.Fatal(err)
	}
	v := m.ViewOf("a-1")
	if res, _ := m.Fit("a-1", nil); res.Compressed() || res.Version != v.Version {
		t.Fatalf("预算为 0 不压缩：%+v", res)
	}
	if _, err := m.SetBudget("a-1", 100); err != nil {
		t.Fatal(err)
	}
	m.Policy.NoCompress = true
	if res, _ := m.Fit("a-1", nil); res.Compressed() {
		t.Fatalf("关了压缩不压缩：%+v", res)
	}
}

// 工具结果紧跟在调用它的回复后面（不再被排到全部历史之后）；NaiveOrder 按视图先后。
func TestOrderingConversationAndNaive(t *testing.T) {
	m := NewManager()
	call1 := m.Put(History, "assistant", "a-1", "调 bash 1")
	out1, _ := m.PutToolResult("a-1", "bash", "结果 1")
	call2 := m.Put(History, "assistant", "a-1", "调 bash 2")
	sys := m.Put(System, "system", "", "你是助手。")
	if _, err := m.Map("a-1", call1, out1, call2, sys); err != nil {
		t.Fatal(err)
	}
	join := func() string {
		var c []string
		for _, msg := range m.Assemble(m.ViewOf("a-1")) {
			c = append(c, msg.Content)
		}
		return strings.Join(c, "|")
	}
	if got := join(); got != "你是助手。|调 bash 1|结果 1|调 bash 2" {
		t.Fatalf("稳定前缀在前，工具结果紧跟调用：%s", got)
	}
	m.Policy.NaiveOrder = true
	if got := join(); got != "调 bash 1|结果 1|调 bash 2|你是助手。" {
		t.Fatalf("NaiveOrder 应当按视图先后：%s", got)
	}
}
