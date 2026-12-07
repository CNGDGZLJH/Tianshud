package policy

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDirectoryUnion(t *testing.T) {
	d := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.yaml", "role: a\nsandbox: {default: 1}\nfs:\n  never: [\"~/.ssh\", \"**/.env\"]\nnetwork:\n  egress: [pypi.org]\n")
	write("b.yaml", "role: b\nsandbox: {default: 1}\nfs:\n  never: [\"~/.ssh\", \"/etc/shadow\"]\n")
	dir, err := LoadDir(d)
	if err != nil {
		t.Fatal(err)
	}
	if got := dir.Never(); !slices.Equal(got, []string{"~/.ssh", "**/.env", "/etc/shadow"}) {
		t.Fatalf("Never = %v", got)
	}
	if got := dir.Egress(); !slices.Equal(got, []string{"pypi.org"}) {
		t.Fatalf("Egress = %v", got)
	}
}
