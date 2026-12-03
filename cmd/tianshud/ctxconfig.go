package main

import (
	"fmt"

	"tianshu/internal/config"
	"tianshu/internal/ctxmgr"
)

// applyContextConfig 把配置文件的 context 一节翻译成上下文管理器的策略（第 6 章，安南）。
func applyContextConfig(m *ctxmgr.Manager, c config.ContextConfig) error {
	if c.Budget < 0 {
		return fmt.Errorf("context.budget 不能是负数")
	}
	m.DefaultBudget = c.Budget
	switch c.Layout {
	case "", "stable":
	case "naive":
		m.Policy.NaiveOrder = true
	default:
		return fmt.Errorf("context.layout 只能是 stable 或 naive，不是 %q", c.Layout)
	}
	m.Policy.NoSwap = c.SwapOut != nil && !*c.SwapOut
	switch c.Compress {
	case "", "swap-drop":
	case "full":
		m.Policy.Summarize = true
	case "off":
		m.Policy.NoCompress = true
	default:
		return fmt.Errorf("context.compress 只能是 swap-drop、full 或 off，不是 %q", c.Compress)
	}
	return nil
}
