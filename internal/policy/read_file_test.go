package policy

import (
	"errors"
	"slices"
	"testing"
)

func TestBuildReadFile(t *testing.T) {
	c, err := Load("../../policies/coder.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		ok   bool
	}{
		{"普通文件", map[string]any{"path": "docs/api.md"}, true},
		{"非规范路径", map[string]any{"path": "src/../README.md"}, false},
		{"宿主路径", map[string]any{"path": "/etc/passwd"}, false},
		{"根层禁止", map[string]any{"path": ".env"}, false},
		{"子层禁止", map[string]any{"path": "src/.env"}, false},
		{"敏感目录", map[string]any{"path": ".ssh/config"}, false},
		{"非字符串", map[string]any{"path": 42}, false},
		{"额外参数", map[string]any{"path": "README.md", "cmd": "other"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := BuildReadFile(c, tc.args)
			if (err == nil) != tc.ok || (tc.ok && !slices.Equal(s.Cmd, []string{"read_file", tc.args["path"].(string)})) {
				t.Fatalf("规格 %+v，错误 %v", s, err)
			}
		})
	}
	c.FS.RO, c.FS.RW = nil, []string{"/work/repo/src"}
	c.FS.Never = []string{"/work/repo/src/private"}
	for name, allowed := range map[string]bool{"src/file": true, "src/private/a": false, "src2/file": false} {
		_, err := BuildReadFile(c, map[string]any{"path": name})
		if (err == nil) != allowed || (!allowed && !errors.Is(err, ErrToolDenied)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	c.FS.Never = []string{"unsupported/**/pattern"}
	if _, err := BuildReadFile(c, map[string]any{"path": "src/file"}); !errors.Is(err, ErrToolUnavailable) {
		t.Fatalf("不能忽略无法解释的禁止规则：%v", err)
	}
}
