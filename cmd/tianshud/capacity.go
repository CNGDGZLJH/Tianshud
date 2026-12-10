package main

import (
	"fmt"
	"math"
	"runtime"

	"tianshu/internal/config"
	"tianshu/internal/sched"
)

func admissionCapacity(cfg config.CapacityConfig) (sched.Resources, error) {
	result := sched.Resources{CPU: float64(runtime.NumCPU()), Mem: 1e15, LLM: 1e9, KV: 1e9, VM: 1e9}
	for _, field := range []struct {
		name               string
		value, destination *float64
	}{
		{"mem", cfg.Mem, &result.Mem}, {"cpu", cfg.CPU, &result.CPU},
		{"llm", cfg.LLM, &result.LLM}, {"kv", cfg.KV, &result.KV}, {"vm", cfg.VM, &result.VM},
	} {
		if field.value == nil {
			continue
		}
		v := *field.value
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return sched.Resources{}, fmt.Errorf("capacity.%s 必须是有限非负数", field.name)
		}
		*field.destination = v
	}
	return result, nil
}
