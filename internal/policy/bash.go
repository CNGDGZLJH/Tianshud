package policy

import (
	"errors"
	"path/filepath"
	"strings"

	"tianshu/internal/sandbox"
)

// BuildBash 构造 bash 工具的命令（issue #7 第 2 块）：先按 M1 白名单解析，受信的场景命令
// 照旧走工作区执行器；不在白名单里的命令走通用受限执行（sandbox.BashRunner）。
//
// 能力表翻译成沙箱配置（8.8 节第 2 步）：fs.rw 里有 /work/repo 或它下面的路径时工作目录可写，
// 否则只读；fs.never 里“**/名字”形式的条目在工作目录里任意深度盖住，绝对路径落在工作目录里的
// 也盖住（不靠 eBPF，没加载 LSM 时同样有效）。L1 一律没有网络，
// network.egress 白名单留给 L3。
func BuildBash(c *Capability, args map[string]any) (sandbox.Spec, error) {
	s, err := BuildM1Command(c, args)
	if err == nil || errors.Is(err, ErrToolArgs) {
		return s, err
	}
	v := args["cmd"].(string) // BuildM1Command 已经检查过类型和长度
	if strings.TrimSpace(v) == "" || strings.ContainsRune(v, 0) {
		return sandbox.Spec{}, ErrToolArgs
	}
	mode := "ro"
	for _, p := range c.FS.RW {
		if p == "/work/repo" || strings.HasPrefix(p, "/work/repo/") {
			mode = "rw"
		}
	}
	var hide, paths []string
	for _, p := range c.FS.Never {
		if name, ok := strings.CutPrefix(p, "**/"); ok && name != "" && !strings.ContainsAny(name, "/*?[") {
			hide = append(hide, name)
		} else if filepath.IsAbs(p) && !strings.ContainsAny(p, "*?[") {
			paths = append(paths, filepath.Clean(p))
		}
	}
	return sandbox.Spec{Cmd: []string{"bash", v, mode}, Hide: hide, HidePaths: paths}, nil
}
