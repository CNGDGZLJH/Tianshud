package policy

import (
	"fmt"

	"tianshu/internal/sandbox"
)

// BuildShell 构造通用 bash：{"cmd": "..."} 交给 /bin/bash -c，在 /work/repo 下执行。
// 只在 L3（microVM）执行：角色能力表里 bash 不是 L3 时拒绝，免得任意命令落到宿主的 L1 上。
func BuildShell(c *Capability, args map[string]any) (sandbox.Spec, error) {
	cmd, ok := args["cmd"].(string)
	if !ok || cmd == "" || len(args) != 1 || len(cmd) > 65536 {
		return sandbox.Spec{}, ErrToolArgs
	}
	level, ok := c.Sandbox.ByTool["bash"]
	if !ok {
		level = c.Sandbox.Default
	}
	if level != int(sandbox.L3) {
		return sandbox.Spec{}, fmt.Errorf("%w: 通用 bash 只在 L3（microVM）执行，%s 的 bash 是 L%d", ErrToolDenied, c.Role, level)
	}
	return sandbox.Spec{Cmd: []string{"/bin/bash", "-c", cmd}, Dir: "/work/repo"}, nil
}
