package policy

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"tianshu/internal/sandbox"
)

// BuildReadFile 只接受 /work/repo 内规范的相对路径，不解析或打开宿主机路径。
func BuildReadFile(c *Capability, args map[string]any) (sandbox.Spec, error) {
	name, ok := args["path"].(string)
	if len(args) != 1 || !ok || !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\x00\\") {
		return sandbox.Spec{}, fmt.Errorf("%w: read_file 只接受一个工作区相对路径 path", ErrToolArgs)
	}
	full := "/work/repo/" + name
	under := func(root string) bool {
		return path.IsAbs(root) && path.Clean(root) == root &&
			(full == root || strings.HasPrefix(full, strings.TrimSuffix(root, "/")+"/"))
	}
	if c == nil || (!slices.ContainsFunc(c.FS.RO, under) && !slices.ContainsFunc(c.FS.RW, under)) {
		return sandbox.Spec{}, fmt.Errorf("%w: 路径不在可读范围", ErrToolDenied)
	}
	parts := strings.Split(full, "/")
	for _, rule := range c.FS.Never {
		// 能力表支持绝对路径和 **/名称；~/名称 保守地在任意层级禁止。
		switch {
		case strings.HasPrefix(rule, "**/"), strings.HasPrefix(rule, "~/"):
			_, base, _ := strings.Cut(rule, "/")
			if !fs.ValidPath(base) || base == "." || strings.ContainsAny(base, "/*?[]\\\x00") {
				return sandbox.Spec{}, fmt.Errorf("%w: 不支持的 fs.never 规则 %q", ErrToolUnavailable, rule)
			}
			if !slices.Contains(parts, base) {
				continue
			}
		case path.IsAbs(rule) && path.Clean(rule) == rule && !strings.ContainsAny(rule, "*?[]\\\x00"):
			if !under(rule) {
				continue
			}
		default:
			return sandbox.Spec{}, fmt.Errorf("%w: 不支持的 fs.never 规则 %q", ErrToolUnavailable, rule)
		}
		return sandbox.Spec{}, fmt.Errorf("%w: 路径命中 fs.never", ErrToolDenied)
	}
	return sandbox.Spec{Cmd: []string{"read_file", name}}, nil
}
