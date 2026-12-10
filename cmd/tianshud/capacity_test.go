package main

import (
	"math"
	"testing"
	"tianshu/internal/config"
	"tianshu/internal/sched"
)

func TestAdmissionCapacity(t *testing.T) {
	mem, cpu, llm, kv, vm := float64(8<<30), 2.5, 4.0, 1000.0, 0.0
	got, err := admissionCapacity(config.CapacityConfig{Mem: &mem, CPU: &cpu, LLM: &llm, KV: &kv, VM: &vm})
	want := sched.Resources{Mem: mem, CPU: cpu, LLM: llm, KV: kv, VM: vm}
	if err != nil || got != want {
		t.Fatalf("容量=%+v，错误=%v", got, err)
	}
	for _, n := range []float64{-1, math.NaN(), math.Inf(1)} {
		if _, err := admissionCapacity(config.CapacityConfig{Mem: &n}); err == nil {
			t.Fatalf("接受了无效容量 %v", n)
		}
	}
}

func TestAgentMemMaxIgnoresEstimate(t *testing.T) {
	if got := agentMemMax(&sched.Task{Demand: sched.Resources{Mem: 2000}, MemEstimated: true}); got != 0 {
		t.Fatalf("估计的需求不应设 memory.max：%d", got)
	}
	if got := agentMemMax(&sched.Task{Demand: sched.Resources{Mem: 300}}); got != 300 {
		t.Fatalf("显式需求应原样作为 memory.max：%d", got)
	}
}
