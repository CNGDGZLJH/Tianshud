// Package cgroup 封装 cgroup v2 的操作（规划书表 3.1）。
//
// 负责人：刘金河。
// 骨架：这里只给出接口，负责人可以整体改写。
//
// 约定的目录结构：每个 Agent 一棵子树 Root/a-<id>/，每次工具调用一个子 cgroup
// Root/a-<id>/tc-<n>/，用完删除。
package cgroup

// Root 是天枢管理的全部 cgroup 的根。
const Root = "/sys/fs/cgroup/tianshu"

// Manager 是对 cgroup v2 文件接口的封装。路径一律是相对 Root 的路径，例如 "a-3/tc-1"。
type Manager interface {
	// Create 建一个 cgroup，父目录必须已存在。
	Create(path string) error
	// Remove 删除一个 cgroup，里面必须已经没有进程。
	Remove(path string) error
	// Write 写控制文件，例如 Write("a-3", "memory.max", "4294967296")。
	Write(path, file, value string) error
	// Read 读控制文件。
	Read(path, file string) (string, error)
	// Freeze 写 cgroup.freeze，挂起或恢复里面的全部进程。
	Freeze(path string, frozen bool) error
	// Kill 写 cgroup.kill，杀死里面的全部进程。
	Kill(path string) error
	// FD 打开 cgroup 目录，给 SysProcAttr.UseCgroupFD 用，让子进程一出生就在里面。
	FD(path string) (int, error)
}
