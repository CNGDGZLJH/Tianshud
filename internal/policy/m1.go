package policy

import (
	"fmt"
	"strings"
	"tianshu/internal/sandbox"
)

func BuildM1Command(c *Capability, args map[string]any) (sandbox.Spec, error) {
	v, ok := args["cmd"].(string)
	if !ok || len(args) != 1 {
		return sandbox.Spec{}, ErrToolArgs
	}
	if len(v) > 65536 {
		return sandbox.Spec{}, ErrToolArgs
	}
	if c.Role == "coder" && v == "git diff" {
		return sandbox.Spec{Cmd: []string{"diff"}}, nil
	}
	if c.Role == "coder" && strings.HasPrefix(v, "git apply <<'EOF'\n") && strings.HasSuffix(v, "EOF") {
		return sandbox.Spec{Cmd: []string{"apply", strings.TrimSuffix(strings.TrimPrefix(v, "git apply <<'EOF'\n"), "EOF")}}, nil
	}
	if c.Role == "tester" && strings.HasPrefix(v, "python3 - <<'EOF'\n") && strings.HasSuffix(v, "EOF") {
		return sandbox.Spec{Cmd: []string{"test", strings.TrimSuffix(strings.TrimPrefix(v, "python3 - <<'EOF'\n"), "EOF")}}, nil
	}
	return sandbox.Spec{}, fmt.Errorf("%w: M1 命令不在白名单", ErrToolDenied)
}
