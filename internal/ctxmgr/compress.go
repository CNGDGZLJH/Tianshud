package ctxmgr

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// 算法 6.1：视图超预算时，按代价从小到大依次用换出、丢弃、摘要，直到回到预算的 70% 以下；
// 最后的兜底是重置。每次压缩只产生一个新版本的视图，旧版本保留（检查点、对照实验用）。

// Policy 是上下文管理的开关，做 E2 的消融实验时逐项打开（6.8 节的五种配置）。
type Policy struct {
	NaiveOrder bool // 按框架默认的顺序拼 prompt（视图里的先后），关掉稳定前缀布局
	NoSwap     bool // 工具结果不换出，原样进视图
	NoCompress bool // 超预算也不压缩（算法 6.1 整个关掉）
	Summarize  bool // 允许第 3 步摘要；退路：摘要效果不稳定时默认只开换出和丢弃
}

// Summarizer 把一批消息压成摘要正文。由 api 层用模型网关实现。
type Summarizer func(msgs []Message) (string, error)

// SummaryPrompt 是摘要用的提示词（6.9 节第 5 步）。
const SummaryPrompt = "把下面的 Agent 工作记录压缩成不超过 300 字的要点，保留：已经确定的事实、做过的修改、" +
	"失败过的尝试和原因、还没完成的事。不要加评论。"

// FitResult 记一次压缩做了什么，api 层据此发 ctx.compressed 事件。
type FitResult struct {
	Before, After int      // 压缩前后视图的估计 token 数
	Steps         []string // 用到的手段：swap、drop、summarize、reset
	Version       int      // 压缩后的视图版本；没压缩时是原版本
	SummaryErr    error    // 摘要失败的原因（失败时跳到重置，不中断调用）
}

// Compressed 判断这次是否真的压缩了。
func (r FitResult) Compressed() bool { return len(r.Steps) > 0 }

// stubMinTokens 以下的工具结果不值得换出（存根本身就有几十 token）。
const stubMinTokens = 200

var thinkBlock = regexp.MustCompile(`(?s)<think>.*?</think>\s*`)

// Fit 把 Agent 的当前视图压到预算以内（预算为 0 或者没超时什么也不做）。
// sum 为 nil 或策略没开摘要时跳过第 3 步。摘要要调模型，调用期间不持锁；
// 这期间视图被别人改了（只有 Agent 自己会改，正常不会发生）就放弃摘要、直接重置。
func (m *Manager) Fit(agent string, sum Summarizer) (FitResult, error) {
	m.mu.Lock()
	cur := m.currentLocked(agent)
	res := FitResult{Before: m.tokensLocked(cur.Refs), Version: cur.Version}
	res.After = res.Before
	if cur.Budget <= 0 || res.Before <= cur.Budget || m.Policy.NoCompress {
		m.mu.Unlock()
		return res, nil
	}
	target := cur.Budget * 7 / 10
	refs := append([]string(nil), cur.Refs...)

	// 第 1 步：从最旧的工具结果开始换成存根
	if !m.Policy.NoSwap {
		for i, id := range refs {
			if m.tokensLocked(refs) <= target {
				break
			}
			s := m.segs[id]
			if s == nil || s.Kind != ToolOut || s.Full != "" || s.Tokens < stubMinTokens {
				continue
			}
			s0 := m.segs[id]
			m.loadBlob(s0)
			stub := m.putLocked(ToolOut, "tool", s0.Owner, stubText("（之前的调用）", id, s0.Blob), s0.Taint, id)
			refs[i] = stub
			if !slices.Contains(res.Steps, "swap") {
				res.Steps = append(res.Steps, "swap")
			}
		}
	}

	// 第 2 步：丢掉已经结束的思考（最后一条回复之前的 <think> 块）
	if m.tokensLocked(refs) > target {
		last := -1
		for i, id := range refs {
			if s := m.segs[id]; s != nil && s.Kind == History && s.role == "assistant" {
				last = i
			}
		}
		dropped := false
		for i := 0; i < last; i++ {
			s := m.segs[refs[i]]
			if s == nil || s.Kind != History || s.role != "assistant" {
				continue
			}
			m.loadBlob(s)
			if !strings.Contains(s.Blob, "<think>") {
				continue
			}
			plain := strings.TrimSpace(thinkBlock.ReplaceAllString(s.Blob, ""))
			if plain == "" {
				plain = "（这一步只有思考，已丢弃）"
			}
			nid := m.putLocked(History, "assistant", s.Owner, plain, s.Taint, "")
			refs[i] = nid
			dropped = true
		}
		if dropped {
			res.Steps = append(res.Steps, "drop")
		}
	}

	// 第 3 步：最旧的一半历史交给模型摘要
	var old []string
	var oldMsgs []Message
	if m.tokensLocked(refs) > target && m.Policy.Summarize && sum != nil {
		old, oldMsgs = m.oldestHalfLocked(refs)
	}
	version := cur.Version
	m.mu.Unlock()

	var summary string
	if len(old) > 0 {
		text, err := sum(oldMsgs)
		if err != nil || strings.TrimSpace(text) == "" {
			res.SummaryErr = err
			if err == nil {
				res.SummaryErr = fmt.Errorf("ctxmgr: 摘要是空的")
			}
		} else {
			summary = "【之前工作的摘要】\n" + strings.TrimSpace(text)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	cur = m.currentLocked(agent)
	if cur.Version != version {
		summary = "" // 视图在摘要期间变了，摘要可能已经过时
		if res.SummaryErr == nil && len(old) > 0 {
			res.SummaryErr = fmt.Errorf("ctxmgr: 摘要期间视图变了")
		}
	}
	if summary != "" {
		drop := map[string]int{}
		for _, id := range old {
			drop[id]++
		}
		sid := m.putLocked(Summary, "user", agent, summary, false, "")
		var next []string
		placed := false
		for _, id := range refs {
			if drop[id] > 0 {
				drop[id]--
				if !placed {
					next = append(next, sid) // 摘要放在被替换的第一段的位置
					placed = true
				}
				continue
			}
			next = append(next, id)
		}
		refs = next
		res.Steps = append(res.Steps, "summarize")
	}

	// 兜底：重置。只留系统提示、共享段、任务说明、最新的摘要，以及最后一条历史（免得丢了正在回的那句话）
	if m.tokensLocked(refs) > cur.Budget {
		lastSum, lastHist := -1, -1
		for i, id := range refs {
			switch s := m.segs[id]; {
			case s == nil:
			case s.Kind == Summary:
				lastSum = i
			case !stableKind(s.Kind):
				lastHist = i
			}
		}
		var next []string
		for i, id := range refs {
			if s := m.segs[id]; s != nil && (stableKind(s.Kind) || i == lastSum) {
				next = append(next, id)
			}
		}
		if lastHist >= 0 && m.tokensLocked(next)+m.segs[refs[lastHist]].Tokens <= cur.Budget {
			next = append(next, refs[lastHist])
		}
		refs = next
		res.Steps = append(res.Steps, "reset")
	}

	if len(res.Steps) == 0 {
		return res, nil
	}
	// 新视图：新引用加一，旧引用减一（同一段在新旧视图里都有时抵消）
	nv := &View{Agent: agent, Version: cur.Version + 1, Budget: cur.Budget, Refs: refs}
	for _, id := range nv.Refs {
		m.refLocked(id, 1)
	}
	for _, id := range cur.Refs {
		m.refLocked(id, -1)
	}
	if err := m.installLocked(nv); err != nil {
		return res, err
	}
	res.After, res.Version = m.tokensLocked(nv.Refs), nv.Version
	// 新建了却没进新视图的段（比如又被摘要替掉的存根）引用计数是 0，过了宽限期回收
	return res, nil
}

// oldestHalfLocked 取视图里最旧的、合计覆盖一半历史 token 的那些历史类段（历史、工具结果、摘要），
// 返回它们的 ID 和拼成的消息。少于 2 段时不值得摘要，返回空。调用方持锁。
func (m *Manager) oldestHalfLocked(refs []string) ([]string, []Message) {
	total := 0
	for _, id := range refs {
		if s := m.segs[id]; s != nil && !stableKind(s.Kind) {
			total += s.Tokens
		}
	}
	var ids []string
	var msgs []Message
	acc := 0
	for _, id := range refs {
		s := m.segs[id]
		if s == nil || stableKind(s.Kind) {
			continue
		}
		if acc >= total/2 {
			break
		}
		m.loadBlob(s)
		role, content := s.role, s.Blob
		if role == "tool" {
			role, content = "user", "工具结果：\n"+content
		}
		ids = append(ids, id)
		msgs = append(msgs, Message{Role: role, Content: content})
		acc += s.Tokens
	}
	if len(ids) < 2 {
		return nil, nil
	}
	return ids, msgs
}

// tokensLocked 是 Tokens 的实现。调用方持锁。
func (m *Manager) tokensLocked(refs []string) int {
	n := 0
	for _, id := range refs {
		if s, ok := m.segs[id]; ok {
			n += s.Tokens
		}
	}
	return n
}
