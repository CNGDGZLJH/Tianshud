package policy

import "testing"

func TestCapabilityCheckTool(t *testing.T) {
	c, err := Load("../../policies/coder.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c.Tools.Allow = append(c.Tools.Allow, "git_push")
	var checker Checker = c
	for _, tc := range []struct {
		role, tool string
		allow      bool
	}{
		{"coder", "read_file", true},
		{"coder", "git_push", false},
		{"coder", "http_post", false},
		{"coder", "unknown", false},
		{"unknown", "read_file", false},
	} {
		t.Run(tc.role+"/"+tc.tool, func(t *testing.T) {
			d := checker.CheckTool("a-1", tc.role, tc.tool, nil)
			if d.Allow != tc.allow || (!d.Allow && d.Reason == "") {
				t.Fatalf("判定不符合预期：%+v", d)
			}
		})
	}
}
