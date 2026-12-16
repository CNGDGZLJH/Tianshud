package obs

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// ZeroHash 是哈希链第一条记录的 prev。
var ZeroHash = strings.Repeat("0", 64)

// ErrAuditChain 表示审计日志的哈希链断了：某一行被改过、删过或插入过。
var ErrAuditChain = errors.New("审计哈希链不完整")

// auditLine 是审计日志里的一行：事件本身，加上前一行原始字节的 SHA-256（规划书 8.5 节的哈希链）。
// prev 只写进磁盘，不随 SSE 推给订阅者。
type auditLine struct {
	Event
	Prev string `json:"prev"`
}

// ToolAudit 把工具调用逐行写入宿主审计日志，再向在线订阅者发送同一条事件。
// 每行带上一行的哈希，事后改动任何一行（除最后一行外）都会让下一行的 prev 对不上；
// 最后一行靠 Head（启动时写进 tianshud 日志）在外部留底。
type ToolAudit struct {
	w    io.Writer
	hub  *Hub
	prev string // 已写入的最后一行的哈希；只在 hub 的锁里读写
}

// NewToolAudit 从一个空日志开始写。已有内容的日志文件用 OpenToolAudit 接上原来的链。
func NewToolAudit(w io.Writer, hub *Hub) *ToolAudit {
	if hub == nil {
		hub = NewHub()
	}
	return &ToolAudit{w: w, hub: hub, prev: ZeroHash}
}

// OpenToolAudit 接着 f 里已有的记录续链。f 须以 O_RDWR|O_APPEND 打开。
// 上次进程在写一行的中途退出时，先补一个换行，让残行单独成行（校验时会报出来），新记录不和它粘在一起。
// 这里不校验旧链：日志被改过也照常启动，由 tsctl audit verify 报告。
func OpenToolAudit(f *os.File, hub *Hub) (*ToolAudit, error) {
	a := NewToolAudit(f, hub)
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("检查审计日志: %w", err)
	}
	if info.Size() == 0 {
		return a, nil
	}
	last, complete, err := lastLine(io.NewSectionReader(f, 0, info.Size()))
	if err != nil {
		return nil, fmt.Errorf("读审计日志末行: %w", err)
	}
	if !complete {
		if _, err := f.Write([]byte("\n")); err != nil {
			return nil, fmt.Errorf("给审计日志的残行补换行: %w", err)
		}
	}
	if last != nil {
		a.prev = lineHash(last)
	}
	return a, nil
}

// Head 返回最后一条已写入记录的哈希，空日志时是 ZeroHash。
func (a *ToolAudit) Head() string {
	a.hub.mu.Lock()
	defer a.hub.mu.Unlock()
	return a.prev
}

// Record 只接收服务端可公开的结论；参数、输出和宿主错误不进入审计记录。
func (a *ToolAudit) Record(agent, role, tool, outcome, reason string) error {
	kind := "tool.call"
	if outcome == "denied" || outcome == "approval_required" {
		kind = "policy.deny"
	}
	e := Event{Agent: agent, Kind: kind, Data: map[string]any{
		"role": role, "tool": tool, "outcome": outcome, "reason": reason,
	}}
	return a.hub.publish(e, a.persist)
}

// Notify 和 Record 一样编号并广播给订阅者，但不写审计日志。用于能力表写了 audit: deny_only 的角色
// 跑完的调用：观测面板和任务树照常看得到，审计日志里只留拒绝和出错。审计日志的序号因此可能不连续，
// 哈希链只串落盘的行，不受影响。
func (a *ToolAudit) Notify(agent, role, tool, outcome, reason string) error {
	e := Event{Agent: agent, Kind: "tool.call", Data: map[string]any{
		"role": role, "tool": tool, "outcome": outcome, "reason": reason,
	}}
	return a.hub.publish(e, nil)
}

// RecordEvent 把运行时以外来源的拦截（目前是 eBPF LSM 的拒绝，规划书 8.3、8.5 节）写进同一份审计日志，
// 再广播给订阅者；和 Record 共用序号、写入方式和哈希链。调用方给的 Kind、Agent、Data 原样记下。
func (a *ToolAudit) RecordEvent(e Event) error {
	return a.hub.publish(e, a.persist)
}

// persist 在 hub 的锁里把一条已编号的事件写成审计日志的一行，带上前一行的哈希。
func (a *ToolAudit) persist(record Event) error {
	line, err := json.Marshal(auditLine{Event: record, Prev: a.prev})
	if err != nil {
		return fmt.Errorf("编码工具审计记录: %w", err)
	}
	// 一次 Write 写完整行，O_APPEND 下不会和别的写入交错
	if _, err := a.w.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("写工具审计记录: %w", err)
	}
	a.prev = lineHash(line)
	return nil
}

func lineHash(line []byte) string {
	sum := sha256.Sum256(line)
	return hex.EncodeToString(sum[:])
}

// lastLine 返回最后一个非空行（不含换行），以及文件是否以换行结尾。
func lastLine(r io.Reader) ([]byte, bool, error) {
	br := bufio.NewReader(r)
	var last []byte
	complete := true
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			complete = line[len(line)-1] == '\n'
			if t := bytes.TrimSuffix(line, []byte("\n")); len(t) > 0 {
				last = t
			}
		}
		if errors.Is(err, io.EOF) {
			return last, complete, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
}

// ChainReport 是一次校验的结果。
type ChainReport struct {
	Records int    // 全部记录行数
	Legacy  int    // 开头不带 prev 的旧记录（加哈希链以前写的）
	Head    string // 最后一行的哈希，和 tianshud 日志里的「审计链末端」对照，才能发现最后一行被改
}

// VerifyAuditLog 逐行校验哈希链：每行的 prev 必须等于上一行原始字节的 SHA-256，第一行是 ZeroHash。
// 加链以前写的旧记录（没有 prev 字段）只允许整段出现在开头，链从它们的最后一行接上。
// 出错时返回已经核对过的部分和带行号的 ErrAuditChain。
func VerifyAuditLog(r io.Reader) (ChainReport, error) {
	br := bufio.NewReader(r)
	rep := ChainReport{Head: ZeroHash}
	chained := false
	for n := 1; ; n++ {
		raw, err := br.ReadBytes('\n')
		if errors.Is(err, io.EOF) && len(raw) == 0 {
			return rep, nil
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return rep, fmt.Errorf("读审计日志第 %d 行: %w", n, err)
		}
		line := bytes.TrimSuffix(raw, []byte("\n"))
		var rec struct {
			Prev *string `json:"prev"`
			Kind string  `json:"kind"`
		}
		if len(line) == 0 || json.Unmarshal(line, &rec) != nil || rec.Kind == "" {
			return rep, fmt.Errorf("%w：第 %d 行不是完整的审计记录（可能写到一半中断，或被改动）", ErrAuditChain, n)
		}
		switch {
		case rec.Prev == nil && chained:
			return rep, fmt.Errorf("%w：第 %d 行没有 prev，但前面已经是加链的记录（该行被改动或插入）", ErrAuditChain, n)
		case rec.Prev == nil:
			rep.Legacy++
		case *rec.Prev != rep.Head:
			return rep, fmt.Errorf("%w：第 %d 行的 prev 和第 %d 行的哈希不符（第 %d 行或更早的记录被改动、删除，或在此处插入了记录）",
				ErrAuditChain, n, n-1, n-1)
		default:
			chained = true
		}
		rep.Records++
		rep.Head = lineHash(line)
		if errors.Is(err, io.EOF) {
			return rep, nil
		}
	}
}
