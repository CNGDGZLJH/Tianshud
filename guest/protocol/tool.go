package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

// 规划书 5.5 节第 6 步：tsagent 除 read_file 外还提供 exec、put、get、ping。
// 每个连接仍只处理一个请求：问候帧之后，宿主发一帧请求，guest 回一帧结果。
// 请求和结果的正文都是 JSON；[]byte 字段按 encoding/json 的规则编成 base64。
const (
	OpExec = 2
	OpPut  = 3
	OpGet  = 4
	OpPing = 5

	resultOK    = 6
	resultError = 7

	// MaxOutputBytes 是 exec 的标准输出、标准错误各自的上限，超出部分丢弃并标记 Truncated。
	MaxOutputBytes = 1 << 20
	// MaxPutBytes 是 put 单个文件的上限。
	MaxPutBytes = 8 << 20
	// maxRequestBytes 是一帧请求的上限：base64 让正文膨胀到 4/3，再留出路径和字段名的余量。
	maxRequestBytes = MaxPutBytes/3*4 + 64<<10
	// maxResultBytes 是一帧结果的上限：两路输出各 1 MiB 编成 base64。
	maxResultBytes = 3*MaxOutputBytes + 64<<10
	maxErrorBytes  = 4 << 10
)

// ExecRequest 在 guest 里执行一条命令。Cmd 是 argv，不经过 shell。
type ExecRequest struct {
	Cmd       []string `json:"cmd"`
	Dir       string   `json:"dir,omitempty"`   // 默认 /work
	Env       []string `json:"env,omitempty"`   // 追加的 KEY=VALUE
	Stdin     []byte   `json:"stdin,omitempty"` // 交给命令的标准输入
	TimeoutMS int64    `json:"timeout_ms"`      // 到时杀掉整个进程组；必须大于 0
}

// ExecResult 是 exec 的结果。
type ExecResult struct {
	Exit      int    `json:"exit"` // 被信号杀掉时为 -1
	Stdout    []byte `json:"stdout"`
	Stderr    []byte `json:"stderr"`
	MS        int64  `json:"ms"`
	TimedOut  bool   `json:"timed_out"`
	Truncated bool   `json:"truncated"`
}

// PutRequest 把一个文件写进 guest。Path 必须在 /work 或 /tmp 之下。
type PutRequest struct {
	Path string `json:"path"`
	Data []byte `json:"data"`
	Mode uint32 `json:"mode,omitempty"` // 默认 0644
}

// GetRequest 读 guest 里的一个文件，上限 MaxFileBytes。
type GetRequest struct {
	Path string `json:"path"`
}

// GetResult 是 get 的结果。
type GetResult struct {
	Data []byte `json:"data"`
}

// GuestError 是 guest 报回来的错误（命令找不到、路径不允许……），和传输错误区分开。
type GuestError struct{ Msg string }

func (e *GuestError) Error() string { return "tsagent: " + e.Msg }

// GuestPath 检查 put、get 的路径：绝对、规范，且在 /work 或 /tmp 之下。
func GuestPath(p string) error {
	if len(p) > maxPathBytes || strings.ContainsRune(p, 0) || path.Clean(p) != p || !path.IsAbs(p) {
		return errors.New("tsagent: 需要规范的绝对路径")
	}
	for _, root := range []string{"/work/", "/tmp/"} {
		if strings.HasPrefix(p, root) {
			return nil
		}
	}
	return errors.New("tsagent: 只能读写 /work 和 /tmp 下的文件")
}

// Validate 检查 exec 请求的形状。
func (r *ExecRequest) Validate() error {
	if len(r.Cmd) == 0 || r.Cmd[0] == "" || r.TimeoutMS <= 0 {
		return errors.New("tsagent: exec 需要非空的 argv 和正的超时")
	}
	if r.Dir != "" && !path.IsAbs(r.Dir) {
		return errors.New("tsagent: exec 的工作目录需要绝对路径")
	}
	for _, e := range r.Env {
		if k, _, ok := strings.Cut(e, "="); !ok || k == "" {
			return fmt.Errorf("tsagent: 环境变量 %q 不是 KEY=VALUE", e)
		}
	}
	return nil
}

// WriteCall 发一帧请求。req 为 nil 时（ping）正文是 {}。
func WriteCall(w io.Writer, op byte, req any) error {
	if op < OpExec || op > OpPing {
		return fmt.Errorf("tsagent: 未知操作 %d", op)
	}
	if req == nil {
		req = struct{}{}
	}
	data, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("tsagent: 编码请求: %w", err)
	}
	if len(data) > maxRequestBytes {
		return errors.New("tsagent: 请求超过上限")
	}
	return writeFrame(w, op, data)
}

// ReadCall 读问候帧之后的那一帧请求，返回操作和正文。read_file 的正文是路径（已校验）。
func ReadCall(r io.Reader) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	op, n := header[0], uint32(header[1])<<24|uint32(header[2])<<16|uint32(header[3])<<8|uint32(header[4])
	limit := uint32(maxRequestBytes)
	switch {
	case op == readFile:
		limit = maxPathBytes
	case op < OpExec || op > OpPing:
		return 0, nil, fmt.Errorf("tsagent: 未知操作 %d", op)
	}
	if n > limit {
		return 0, nil, fmt.Errorf("tsagent: 操作 %d 的请求长度 %d 超过上限", op, n)
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return 0, nil, fmt.Errorf("tsagent: 读取请求正文: %w", err)
	}
	if op == readFile && !validPath(string(data)) {
		return 0, nil, errors.New("tsagent: 非法 read_file 路径")
	}
	return op, data, nil
}

// IsReadFile 说明 ReadCall 读到的是 read_file 请求。
func IsReadFile(op byte) bool { return op == readFile }

// WriteResult 回一帧成功结果。
func WriteResult(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("tsagent: 编码结果: %w", err)
	}
	if len(data) > maxResultBytes {
		return errors.New("tsagent: 结果超过上限")
	}
	return writeFrame(w, resultOK, data)
}

// WriteError 回一帧错误，消息截到 4 KiB。
func WriteError(w io.Writer, msg string) error {
	if len(msg) > maxErrorBytes {
		msg = msg[:maxErrorBytes]
	}
	return writeFrame(w, resultError, []byte(msg))
}

// ReadResult 读一帧结果解到 out；guest 报错时返回 *GuestError。
func ReadResult(r io.Reader, out any) error {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return fmt.Errorf("tsagent: 读取结果帧头: %w", err)
	}
	kind, n := header[0], uint32(header[1])<<24|uint32(header[2])<<16|uint32(header[3])<<8|uint32(header[4])
	limit := uint32(maxResultBytes)
	if kind == resultError {
		limit = maxErrorBytes
	} else if kind != resultOK {
		return fmt.Errorf("tsagent: 结果帧类型 %d 不符合约定", kind)
	}
	if n > limit {
		return fmt.Errorf("tsagent: 结果长度 %d 超过上限", n)
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return fmt.Errorf("tsagent: 读取结果正文: %w", err)
	}
	if kind == resultError {
		return &GuestError{Msg: string(data)}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("tsagent: 解析结果: %w", err)
	}
	return nil
}
