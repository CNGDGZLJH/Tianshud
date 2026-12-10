package lifecycle

import (
	"errors"
	"testing"

	"tianshu/internal/acb"
	"tianshu/internal/store"
)

// 模型网关记账：不需要 root，直接放一个 ACB 进内存表。
func TestAddLLMUsage(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	m := NewManager(st, nil)
	m.acbs["a-1"] = &acb.ACB{ID: "a-1", State: acb.Thinking}
	for range 2 {
		if err := m.AddLLMUsage("a-1", 100, 60, 10); err != nil {
			t.Fatal(err)
		}
	}
	want := acb.Usage{PromptTokens: 200, CachedTokens: 120, OutputTokens: 20, LLMCalls: 2}
	if a, _ := m.Get("a-1"); a.Usage != want {
		t.Fatalf("内存里的用量 %+v，应为 %+v", a.Usage, want)
	}
	if a, err := st.GetACB("a-1"); err != nil || a.Usage != want {
		t.Fatalf("落盘的用量 %+v（%v），应为 %+v", a, err, want)
	}
	if err := m.AddLLMUsage("a-9", 1, 0, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的 Agent 应当返回 ErrNotFound，实际 %v", err)
	}
}

func TestAddToolCall(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	m := NewManager(st, nil)
	m.acbs["a-1"] = &acb.ACB{ID: "a-1", State: acb.Acting}
	for range 3 {
		if err := m.AddToolCall("a-1"); err != nil {
			t.Fatal(err)
		}
	}
	if a, err := st.GetACB("a-1"); err != nil || a.Usage.ToolCalls != 3 {
		t.Fatalf("落盘的工具调用次数 %+v（%v），应为 3", a, err)
	}
	if err := m.AddToolCall("a-9"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的 Agent 应当返回 ErrNotFound，实际 %v", err)
	}
}
