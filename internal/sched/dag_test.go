package sched

import (
	"math"
	"testing"
	"time"
)

// 图 4.2 的测试例：P(1s) → {C1(4s)→T1(2s), C2(1s)→T2(1s)}, D(2s) deps={P}；
// 2 个 CPU 槽。规划断言的 rank 数值 P=7 C1=6 T1=2 C2=2 T2=1 D=2 只有
// D deps={P} 时全部吻合（D 若是 C1/C2 后继则 C2 rank=3），makespan=7。
func figTasks() []*Task {
	d := func(cpu float64) Resources { return Resources{CPU: cpu, Mem: 1e9} }
	return []*Task{
		{ID: "P", Role: "planner", Est: 1, Demand: d(1)},
		{ID: "C1", Role: "coder", Deps: []string{"P"}, Est: 4, Demand: d(1)},
		{ID: "C2", Role: "coder", Deps: []string{"P"}, Est: 1, Demand: d(1)},
		{ID: "T1", Role: "tester", Deps: []string{"C1"}, Est: 2, Demand: d(1)},
		{ID: "T2", Role: "tester", Deps: []string{"C2"}, Est: 1, Demand: d(1)},
		{ID: "D", Role: "deploy", Deps: []string{"P"}, Est: 2, Demand: d(1)},
	}
}

func newFigSched(cap Resources) (*Sched, map[string]*Task) {
	s := New(cap, nil)
	index := map[string]*Task{}
	base := time.Unix(0, 0)
	for i, t := range figTasks() {
		c := *t
		c.Enqueued = base.Add(time.Duration(i) * time.Millisecond) // 提交序稳定
		if err := s.Submit(&c); err != nil {
			panic(err)
		}
		index[c.ID] = &c
	}
	return s, index
}

func TestFIFOUsesSubmissionOrderInsteadOfRank(t *testing.T) {
	for _, fifo := range []bool{false, true} {
		s := New(Resources{CPU: 1}, nil)
		if fifo {
			s.UseFIFO()
		}
		earliest := time.Unix(1, 0)
		for _, task := range []*Task{
			{ID: "first", Est: 1, Demand: Resources{CPU: 1}, Enqueued: earliest},
			{ID: "longer", Est: 10, Demand: Resources{CPU: 1}, Enqueued: earliest.Add(time.Millisecond)},
		} {
			if err := s.Submit(task); err != nil {
				t.Fatal(err)
			}
		}
		want := "longer"
		if fifo {
			want = "first"
		}
		if got := s.Admit(); len(got) != 1 || got[0] != want {
			t.Fatalf("FIFO=%v: 启动 %v，期望 %s", fifo, got, want)
		}
	}
}

// TestRankFig42 校验式 4.1 的 rank 与规划文档给出的数值一致。
func TestRankFig42(t *testing.T) {
	s, _ := newFigSched(Resources{CPU: 2, Mem: 1e12})
	want := map[string]float64{"P": 7, "C1": 6, "T1": 2, "C2": 2, "T2": 1, "D": 2}
	for id, w := range want {
		got, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Rank != w {
			t.Errorf("rank(%s) = %v, want %v", id, got.Rank, w)
		}
	}
}

// TestMakespanFig42 用虚拟时钟做事件驱动仿真：每轮 Admit，推进到最早完成时刻，
// Complete 解锁后继。断言 makespan == 7（规划 4.1 的 HEFT 目标值）。
func TestMakespanFig42(t *testing.T) {
	s, _ := newFigSched(Resources{CPU: 2, Mem: 1e12})
	clock := time.Duration(0)
	finish := map[string]time.Duration{}
	deadline := 100 * time.Second

	for {
		started := s.Admit()
		for _, id := range started {
			task, err := s.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			// est 初值即 ĉ；Complete 用 actual==ĉ，EMA 后不变，仿真确定
			finish[id] = clock + time.Duration(task.Est*1000)*time.Millisecond
		}
		tasks := s.List()
		allDone := true
		for _, tk := range tasks {
			if tk.State != Done {
				allDone = false
			}
		}
		if allDone {
			break
		}
		if len(finish) == 0 {
			t.Fatal("deadlock: nothing running, nothing startable")
		}
		// 推进到最早完成
		next := time.Duration(math.MaxInt64)
		for _, f := range finish {
			if f < next {
				next = f
			}
		}
		if next > deadline {
			t.Fatalf("makespan exceeded %v", deadline)
		}
		clock = next
		for id, f := range finish {
			if f == clock {
				task, err := s.Get(id)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.Complete(id, time.Duration(task.Est*1000)*time.Millisecond, 0); err != nil {
					t.Fatal(err)
				}
				delete(finish, id)
			}
		}
	}
	if clock != 7*time.Second {
		t.Errorf("makespan = %v, want 7s", clock)
	}
}

// TestAdmitNeverExceedsCapacity 任意时刻 admitted ≤ capacity。
func TestAdmitNeverExceedsCapacity(t *testing.T) {
	s, _ := newFigSched(Resources{CPU: 2, Mem: 1e12})
	for round := 0; round < 20; round++ {
		s.Admit()
		if a := s.Admitted(); !a.Fits(Resources{CPU: 2, Mem: 1e12}) {
			t.Fatalf("round %d: admitted %v exceeds cap", round, a)
		}
		for _, tk := range s.List() {
			if tk.State == Running {
				_ = s.Complete(tk.ID, time.Second, 0)
			}
		}
	}
}

// TestReservedBlocksSmallTasks 程序 4.5：第一个放不下的任务 reserved 后，
// 后续小任务若会让 reserved 永远排不上，则一并挡住（防大任务饿死）。
func TestReservedBlocksSmallTasks(t *testing.T) {
	base := time.Unix(0, 0)
	s := New(Resources{CPU: 2}, nil)
	add := func(id string, rankBias int, cpu float64) {
		tt := &Task{ID: id, Est: 10, Demand: Resources{CPU: cpu},
			Enqueued: base.Add(time.Duration(rankBias) * time.Millisecond)}
		if err := s.Submit(tt); err != nil {
			t.Fatal(err)
		}
	}
	add("X", 1, 1) // rank 最高（同 est，Enqueued 最早 → p 最大）
	add("Y", 2, 2) // 需要全部 2 槽
	add("Z", 3, 1)
	started := s.Admit()
	if len(started) != 1 || started[0] != "X" {
		t.Fatalf("started = %v, want [X]（Y reserved 后 Z 应被挡住）", started)
	}
	if z, _ := s.Get("Z"); z.State != Ready {
		t.Errorf("Z state = %v, want READY（reserved=Y 时 Z 不应准入）", z.State)
	}
}

// TestEstEMA 校验 4.3 的指数滑动平均 α=0.3。
func TestEstEMA(t *testing.T) {
	s := New(Resources{CPU: 4}, nil)
	tt := &Task{ID: "A", Est: 2, Demand: Resources{CPU: 1}, Enqueued: time.Unix(0, 0)}
	if err := s.Submit(tt); err != nil {
		t.Fatal(err)
	}
	s.Admit()
	if err := s.Complete("A", 10*time.Second, 0); err != nil {
		t.Fatal(err)
	}
	a, _ := s.Get("A")
	// rank(leaf) == ĉ' = 0.3*10 + 0.7*2 = 4.4
	if math.Abs(a.Rank-4.4) > 1e-9 {
		t.Errorf("ĉ after EMA = %v, want 4.4", a.Rank)
	}
}

// TestSubmitDepMissing deps 引用不存在的任务必须报错（表 2.1 校验）。
func TestSubmitDepMissing(t *testing.T) {
	s := New(Resources{CPU: 1}, nil)
	err := s.Submit(&Task{ID: "B", Deps: []string{"ghost"}})
	if err == nil {
		t.Fatal("want error for missing dep")
	}
}
