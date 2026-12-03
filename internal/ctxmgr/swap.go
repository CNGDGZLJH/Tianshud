package ctxmgr

import (
	"fmt"
	"strings"
)

// 6.5 节“换出”：大的工具结果不直接放进视图，存成段，视图里只放一个存根
// （一行摘要加段 ID）；Agent 真的需要时调用内置工具 ctx_read(id, 行范围) 换入。
// 这一步在工具结果产生时就做，不等超预算。

// SwapThreshold 是换出的门槛：工具结果超过这么多 token 就只给存根。
const SwapThreshold = 2000

// ReadLimit 是 ctx_read 一次最多换入的 token 数，保证读回来的结果自己不会再被换出。
const ReadLimit = 1500

const (
	stubHead    = 5    // 存根里保留开头几行
	stubTail    = 15   // 和末尾几行（pytest、编译器的汇总都在最后）
	stubLineMax = 200  // 存根里每行最多保留的字符数
	readLineMax = 1000 // ctx_read 每行最多给的字符数，免得一行就超过 ReadLimit
)

// PutToolResult 把一次工具调用的输出存成段（不可信来源，带 Taint），返回给 Agent 的句柄。
// 不超过 SwapThreshold 时句柄就是这个段；超过时完整输出另存一段，句柄是指向它的存根。
// 两种情况都只建段、不改视图，映射进视图由 Agent 自己做（SDK 的 append_tool_result）。
func (m *Manager) PutToolResult(agent, tool, output string) (handle string, swapped bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Policy.NoSwap || EstimateTokens(output) <= SwapThreshold {
		return m.putLocked(ToolOut, "tool", agent, output, true, ""), false
	}
	full := m.putLocked(ToolOut, "tool", agent, output, true, "")
	return m.putLocked(ToolOut, "tool", agent, stubText(tool, full, output), true, full), true
}

// stubText 生成存根的正文：大小、行数、开头和末尾几行，以及怎么读完整内容。
func stubText(tool, full, output string) string {
	lines := splitLines(output)
	var b strings.Builder
	fmt.Fprintf(&b, "【已换出】工具 %s 的输出有 %s、%d 行，超过 %d token，没有放进上下文。",
		tool, humanSize(len(output)), len(lines), SwapThreshold)
	fmt.Fprintf(&b, "需要细看时调用工具 ctx_read，参数 {\"id\": \"%s\", \"start\": 起始行, \"end\": 结束行}（行号从 1 开始）。\n", full)
	clip := func(s string) string {
		if r := []rune(s); len(r) > stubLineMax {
			return string(r[:stubLineMax]) + "…"
		}
		return s
	}
	if len(lines) <= stubHead+stubTail {
		for _, l := range lines {
			b.WriteString(clip(l) + "\n")
		}
		return b.String()
	}
	b.WriteString("开头几行：\n")
	for _, l := range lines[:stubHead] {
		b.WriteString(clip(l) + "\n")
	}
	fmt.Fprintf(&b, "……（中间 %d 行略）……\n末尾几行：\n", len(lines)-stubHead-stubTail)
	for _, l := range lines[len(lines)-stubTail:] {
		b.WriteString(clip(l) + "\n")
	}
	return b.String()
}

func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func humanSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d 字节", n)
}

// ErrNoAccess 表示 Agent 无权读这个段（不在它的视图里，也不是它视图里存根换出的完整段）。
var ErrNoAccess = fmt.Errorf("ctxmgr: 无权读这个段")

// ReadLines 是内置工具 ctx_read 的实现：读段的第 start 到 end 行（从 1 开始，含两端）。
// 读权限同 MayRead。一次最多读 ReadLimit 个 token，读不完时在结尾说明下一次从哪行开始。
// 返回的文本每行带行号，第一行说明读的是哪段、共几行。
func (m *Manager) ReadLines(agent, id string, start, end int) (string, error) {
	if !m.MayRead(agent, id) {
		if _, ok := m.Get(id); !ok {
			return "", fmt.Errorf("ctxmgr: 段 %s 不存在", id)
		}
		return "", ErrNoAccess
	}
	s, ok := m.Get(id)
	if !ok {
		return "", fmt.Errorf("ctxmgr: 段 %s 不存在", id)
	}
	lines := splitLines(s.Blob)
	if start < 1 {
		start = 1
	}
	if end < start || end > len(lines) {
		end = len(lines)
	}
	if start > len(lines) {
		return fmt.Sprintf("段 %s 只有 %d 行，第 %d 行之后没有内容。\n", id, len(lines), start), nil
	}
	var b strings.Builder
	used := 0
	last := start - 1
	for i := start; i <= end; i++ {
		text := lines[i-1]
		if r := []rune(text); len(r) > readLineMax {
			text = string(r[:readLineMax]) + fmt.Sprintf("…（这一行共 %d 字符，后面略）", len(r))
		}
		line := fmt.Sprintf("%d: %s\n", i, text)
		t := EstimateTokens(line)
		if used+t > ReadLimit && i > start {
			break
		}
		b.WriteString(line)
		used += t
		last = i
	}
	head := fmt.Sprintf("段 %s 第 %d–%d 行（共 %d 行）：\n", id, start, last, len(lines))
	tail := ""
	if last < end {
		tail = fmt.Sprintf("……一次最多读 %d token，没读完，下次从第 %d 行开始。\n", ReadLimit, last+1)
	}
	return head + b.String() + tail, nil
}
