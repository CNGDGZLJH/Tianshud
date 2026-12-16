package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// L3 拷进 microVM 的文件要和 L1 文件视图看到的一致：fs.never 里落在工作目录的绝对路径、
// 不以点开头的名字都不拷（12.16 补审：以前只跳过点开头的隐藏项）。
func TestCopyRepoHidesNever(t *testing.T) {
	_, repo := newWorkspace(t)
	for _, f := range []string{"secret.txt", "pkg/secrets/k.pem", ".env", "pkg/.git/HEAD"} {
		p := filepath.Join(repo, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("FAKE"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	copied := func(hide []string) []string {
		var got []string
		err := copyRepo(repo, hide, func(p string, _ []byte, _ uint32) error {
			got = append(got, p)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		return got
	}
	hide := hiddenEntries(repo, []string{"secrets", ".env"}, []string{filepath.Join(repo, "secret.txt"), "/etc/shadow"})
	want := []string{"/work/repo/README.md", "/work/repo/pkg/a.py", "/work/repo/pkg/b.py", "/work/repo/pkg/c.py", "/work/repo/setup.py"}
	if got := copied(hide); !slices.Equal(got, want) {
		t.Fatalf("拷进 VM 的文件 = %v，应为 %v", got, want)
	}
	if got := copied(nil); !slices.Contains(got, "/work/repo/secret.txt") {
		t.Fatalf("不给 hide 时照旧只跳过点开头的项：%v", got)
	}
	if got := copied([]string{"."}); len(got) != 0 {
		t.Fatalf("整个工作目录在 fs.never 下时一个都不拷：%v", got)
	}
}
