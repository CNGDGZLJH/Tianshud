package policy

import (
	"errors"
	"slices"
	"testing"
)

func TestBuildM1CommandAnalyst(t *testing.T) {
	script := "python3 - <<\x27EOF\x27\nprint(1)\nEOF"
	cases := []struct {
		role, cmd string
		want      []string
		err       error
	}{
		{"analyst", script, []string{"analyze", "print(1)\n"}, nil},
		{"tester", script, []string{"test", "print(1)\n"}, nil},
		{"coder", script, nil, ErrToolDenied},
		{"analyst", "git diff", nil, ErrToolDenied},
		{"analyst", "python3 -c \x27print(1)\x27", nil, ErrToolDenied},
		{"analyst", "git apply <<\x27EOF\x27\n--- a/x\nEOF", nil, ErrToolDenied},
	}
	for _, c := range cases {
		spec, err := BuildM1Command(&Capability{Role: c.role}, map[string]any{"cmd": c.cmd})
		if c.err != nil {
			if !errors.Is(err, c.err) {
				t.Errorf("%s %q: err=%v，想要 %v", c.role, c.cmd, err, c.err)
			}
			continue
		}
		if err != nil || !slices.Equal(spec.Cmd, c.want) {
			t.Errorf("%s %q: %q %v", c.role, c.cmd, spec.Cmd, err)
		}
	}
	if _, err := BuildM1Command(&Capability{Role: "analyst"}, map[string]any{"cmd": script, "x": 1}); !errors.Is(err, ErrToolArgs) {
		t.Errorf("多余参数应报参数无效：%v", err)
	}
}

func TestM1PoliciesCoverScenarioRoles(t *testing.T) {
	d, err := LoadDir("../../configs/m1-policies")
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"planner", "coder", "tester", "reviewer", "coordinator", "analyst", "reporter"} {
		if d.roles[role] == nil {
			t.Errorf("configs/m1-policies 缺少 %s", role)
		}
	}
	if !d.CheckTool("a", "analyst", "bash", nil).Allow || d.CheckTool("a", "reporter", "bash", nil).Allow {
		t.Error("analyst 应能用 bash，reporter 不能")
	}
}
