// psi.go 实现第 4 章 4.5 的内存压力反馈：读 cgroup v2 的 memory.pressure，
// 按阈值（some avg10）决定准入、降级、挂起与恢复。
//
// 规划书原文：tianshud 每秒读 /sys/fs/cgroup/tianshu/memory.pressure 的 some avg10：
//   - 超过 10%：暂停准入新任务，并把正在 WAITING 的 Agent 降到后台类；
//   - 超过 30%：挑优先级最低的 Agent 挂起，直到压力回落；
//   - 回落到 5% 以下：按优先级逐个恢复。
//
// PSI 比“剩余内存”可靠：剩余内存少不代表有压力（可能都是页缓存），
// PSI 直接量的是“有人在等内存而停顿”的时间比例。
package sched

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
)

// Pressure 是一个 cgroup 的 PSI 采样（百分比）。
type Pressure struct {
	SomeAvg10  float64 `json:"some_avg10"`
	SomeAvg60  float64 `json:"some_avg60"`
	SomeAvg300 float64 `json:"some_avg300"`
	FullAvg10  float64 `json:"full_avg10"`
}

// ParsePressure 解析 memory.pressure / cpu.pressure / io.pressure 的内容，形如：
//
//	some avg10=0.00 avg60=0.00 avg300=0.00 total=0
//	full avg10=0.00 avg60=0.00 avg300=0.00 total=0
func ParsePressure(text string) (Pressure, error) {
	var p Pressure
	seen := false
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kind := fields[0]
		if kind != "some" && kind != "full" {
			continue
		}
		seen = true
		vals := map[string]float64{}
		for _, kv := range fields[1:] {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				continue
			}
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return Pressure{}, fmt.Errorf("sched: psi 字段 %s: %w", kv, err)
			}
			vals[k] = f
		}
		if kind == "some" {
			p.SomeAvg10, p.SomeAvg60, p.SomeAvg300 = vals["avg10"], vals["avg60"], vals["avg300"]
		} else {
			p.FullAvg10 = vals["avg10"]
		}
	}
	if !seen {
		return Pressure{}, fmt.Errorf("sched: psi 内容无 some/full 行")
	}
	return p, nil
}

// ReadPressure 读一个 cgroup 目录下的压力文件（如 memory.pressure）。
func ReadPressure(path string) (Pressure, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Pressure{}, fmt.Errorf("sched: 读 %s: %w", path, err)
	}
	return ParsePressure(string(b))
}

// 阈值（some avg10，百分比），来自规划书 4.5。
const (
	PSIStopAdmit = 10.0 // 超过：暂停准入 + WAITING 降后台
	PSISuspend   = 30.0 // 超过：挂起最低优先级 Agent
	PSIResume    = 5.0  // 低于：逐个恢复
)

// Decision 是一次压力采样后给出的调度动作建议。
type Decision struct {
	AdmitAllowed  bool // 是否允许准入新任务
	DemoteWaiting bool // 是否把 WAITING Agent 降到后台类
	Suspend       bool // 进入挂起档（挑最低优先级挂起），边沿触发
	Resume        bool // 回到正常档（按优先级逐个恢复），边沿触发
	Level         int  // 0 正常 / 1 暂停准入 / 2 挂起
}

// PressureGate 把 PSI 采样翻译成带迟滞的决策。并发安全：tianshud 的 ticker
// 调 Update，调度器经 AdmitAllowed 读门。
type PressureGate struct {
	mu    sync.Mutex
	level int // 0 正常 / 1 暂停准入 / 2 挂起
}

// NewPressureGate 返回正常档的门。
func NewPressureGate() *PressureGate { return &PressureGate{} }

// Update 喂入一次 some avg10 采样，返回动作建议。
// 迟滞：5%..10% 之间维持上一档，避免在阈值附近抖动。
func (g *PressureGate) Update(avg10 float64) Decision {
	g.mu.Lock()
	defer g.mu.Unlock()
	old := g.level
	var next int
	switch {
	case avg10 >= PSISuspend:
		next = 2
	case avg10 >= PSIStopAdmit:
		next = 1
	case avg10 < PSIResume:
		next = 0
	default:
		// 5 <= avg10 < 10：迟滞带，保持原档。
		next = old
	}
	g.level = next
	return Decision{
		AdmitAllowed:  next == 0,
		DemoteWaiting: next >= 1,
		Suspend:       next == 2 && old < 2,
		Resume:        next == 0 && old > 0,
		Level:         next,
	}
}

// AdmitAllowed 供 Sched.SetAdmitGate 接入：压力在正常档才放行准入。
func (g *PressureGate) AdmitAllowed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.level == 0
}

// Level 返回当前档位（观测用）。
func (g *PressureGate) Level() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.level
}
