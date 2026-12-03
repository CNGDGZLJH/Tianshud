package policy

import (
	"fmt"
	"io/fs"
	"strings"

	"tianshu/internal/sandbox"
)

func searchSpec(tool string, args map[string]any) (sandbox.Spec, error) {
	dir := "."
	if value, ok := args["path"]; ok {
		dir, ok = value.(string)
		if !ok || !fs.ValidPath(dir) || strings.ContainsAny(dir, "\\\x00") {
			return sandbox.Spec{}, fmt.Errorf("%w: 需要规范的相对路径", ErrToolArgs)
		}
	}
	cmd := []string{tool, dir}
	for key := range args {
		if key != "path" && (tool != "grep" || key != "pattern") {
			return sandbox.Spec{}, fmt.Errorf("%w: 未知搜索参数", ErrToolArgs)
		}
	}
	if tool == "grep" {
		pattern, ok := args["pattern"].(string)
		if !ok || pattern == "" || len(pattern) > 4096 || strings.ContainsAny(pattern, "\r\n\x00") {
			return sandbox.Spec{}, fmt.Errorf("%w: 需要单行搜索文本", ErrToolArgs)
		}
		cmd = append(cmd, pattern)
	}
	return sandbox.Spec{Cmd: cmd}, nil
}

func BuildListDir(_ *Capability, args map[string]any) (sandbox.Spec, error) {
	return searchSpec("list_dir", args)
}

func BuildGrep(_ *Capability, args map[string]any) (sandbox.Spec, error) {
	return searchSpec("grep", args)
}

// CanRead 也用于过滤目录项，避免通过枚举获知禁止读取的文件名。
func (d *Directory) CanRead(role, name string) bool {
	_, err := BuildReadFile(d.roles[role], map[string]any{"path": name})
	return err == nil
}
