package sandbox

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
)

// GuestSnapshots 由同一 VM 的全部工具调用共用。Directory 是宿主专用的快照父目录。
type GuestSnapshots struct {
	API       FirecrackerAPI
	Directory string

	mu          sync.Mutex
	resumeError error
}

// save 由持锁者在独占运行中的 VM 后调用。完整快照交由宿主保管。
func (g *GuestSnapshots) save(ctx context.Context) (string, error) {
	if !filepath.IsAbs(g.API.Socket) || !filepath.IsAbs(g.Directory) {
		return "", errors.New("sandbox: 需要服务端配置的 Firecracker API 与快照目录绝对路径")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// 单次 Firecracker 请求自带超时。已发出的状态变更须等到响应，再决定下一步。
	vmCtx := context.WithoutCancel(ctx)
	var dir string
	err := g.API.Pause(vmCtx)
	if err == nil && ctx.Err() == nil {
		dir, err = g.API.SavePaused(vmCtx, g.Directory)
	}
	// 暂停的响应也可能在途中丢失；请求方退出后仍须尝试恢复原 VM。
	if resumeErr := g.API.Resume(vmCtx); resumeErr != nil {
		g.resumeError = fmt.Errorf("sandbox: 未确认 VM 已恢复运行: %w", resumeErr)
	}
	return dir, errors.Join(err, g.resumeError, ctx.Err())
}
