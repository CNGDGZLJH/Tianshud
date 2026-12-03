package main

import (
	"testing"

	"tianshu/internal/config"
	"tianshu/internal/ctxmgr"
)

func TestApplyContextConfig(t *testing.T) {
	off := false
	m := ctxmgr.NewManager()
	if err := applyContextConfig(m, config.ContextConfig{Budget: 8000, Layout: "naive", SwapOut: &off, Compress: "full"}); err != nil {
		t.Fatal(err)
	}
	if m.DefaultBudget != 8000 || !m.Policy.NaiveOrder || !m.Policy.NoSwap || !m.Policy.Summarize || m.Policy.NoCompress {
		t.Fatalf("配置没有翻译对：%+v", m.Policy)
	}
	m = ctxmgr.NewManager()
	if err := applyContextConfig(m, config.ContextConfig{}); err != nil {
		t.Fatal(err)
	}
	if m.Policy != (ctxmgr.Policy{}) || m.DefaultBudget != 0 {
		t.Fatalf("默认应当是稳定前缀、换出、只换出和丢弃：%+v", m.Policy)
	}
	for _, c := range []config.ContextConfig{{Layout: "乱写"}, {Compress: "乱写"}, {Budget: -1}} {
		if err := applyContextConfig(ctxmgr.NewManager(), c); err == nil {
			t.Fatalf("%+v 应当报错", c)
		}
	}
}
