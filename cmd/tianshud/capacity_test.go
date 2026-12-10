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
