package policy

import (
	"errors"
	"slices"
	"testing"
)

func TestBuildShell(t *testing.T) {
	var l3, l1 Capability
	l3.Role, l3.Sandbox.Default, l3.Sandbox.ByTool = "coder", 1, map[string]int{"bash": 3}
	l1.Role, l1.Sandbox.Default = "tester", 1
	s, err := BuildShell(&l3, map[string]any{"cmd": "pytest -q"})
	if err != nil || !slices.Equal(s.Cmd, []string{"/bin/bash", "-c", "pytest -q"}) || s.Dir != "/work/repo" {
		t.Fatalf("L3：%+v %v", s, err)
	}
	if _, err := BuildShell(&l1, map[string]any{"cmd": "ls"}); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("L1 的 bash 应当拒绝：%v", err)
	}
	for _, args := range []map[string]any{{}, {"cmd": ""}, {"cmd": 1}, {"cmd": "ls", "x": 1}} {
		if _, err := BuildShell(&l3, args); !errors.Is(err, ErrToolArgs) {
			t.Errorf("%v 应当是参数错误：%v", args, err)
		}
	}
}
