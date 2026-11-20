package sandbox

import (
	"context"
	"os"
	"testing"
)

func TestReadFileRunnerRejectsSpec(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	r := ReadFileRunner{Inputs: map[string]map[string]*os.File{"a": {"input": f}}}
	for _, change := range []func(*Spec){
		func(s *Spec) { s.Level = L0 }, func(s *Spec) { s.Cmd[0] = "bash" },
		func(s *Spec) { s.Agent = "" }, func(s *Spec) { s.Policy = "" },
		func(s *Spec) { s.Dir = "/" }, func(s *Spec) { s.Env = []string{"X=Y"} },
		func(s *Spec) { s.Cgroup = "other" }, func(s *Spec) { s.Cmd = append(s.Cmd, "more") },
	} {
		s := Spec{Level: L1, Agent: "a", Policy: "coder", Cmd: []string{"read_file", "input"}}
		change(&s)
		if _, err := r.Run(context.Background(), s); err == nil {
			t.Errorf("应拒绝规格：%+v", s)
		}
	}
	if err := f.Truncate(maxReadBytes + 1); err != nil {
		t.Fatal(err)
	}
	s := Spec{Level: L1, Agent: "a", Policy: "coder", Cmd: []string{"read_file", "input"}}
	if res, err := r.Run(context.Background(), s); err == nil || len(res.Stdout) != 0 {
		t.Fatalf("超限文件不能返回内容：%+v, %v", res, err)
	}
}
