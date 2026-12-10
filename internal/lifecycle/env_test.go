package lifecycle

import (
	"strings"
	"testing"
)

// 3.4 节：Agent 的环境里必须带 TIANSHU_SOCK。
// getenv 只取第一个同名变量，所以继承来的旧值必须先被剔除。
func TestReplaceEnvDropsDuplicates(t *testing.T) {
	base := []string{"PATH=/bin", "TIANSHU_SOCK=/old.sock", "LANG=C"}
	got := replaceEnv(base, "TIANSHU_AGENT_ID=a-1", "TIANSHU_SOCK=/new.sock")

	var socks []string
	for _, e := range got {
		if strings.HasPrefix(e, "TIANSHU_SOCK=") {
			socks = append(socks, e)
		}
	}
	if len(socks) != 1 || socks[0] != "TIANSHU_SOCK=/new.sock" {
		t.Fatalf("TIANSHU_SOCK 应只剩一个且为新值，实际 %v", socks)
	}
	for _, want := range []string{"PATH=/bin", "LANG=C", "TIANSHU_AGENT_ID=a-1"} {
		if !hasEnv(got, want) {
			t.Fatalf("缺少 %q，实际 %v", want, got)
		}
	}
}

func TestAgentEnvUsesManagerSocket(t *testing.T) {
	m := &Manager{}
	if env := m.agentEnv("a-7"); hasPrefix(env, "TIANSHU_SOCK=") {
		t.Fatalf("未设置 socket 时不应注入 TIANSHU_SOCK：%v", env)
	}
	m.SetSocket("/run/tianshu/tianshud.sock")
	env := m.agentEnv("a-7")
	if !hasEnv(env, "TIANSHU_SOCK=/run/tianshu/tianshud.sock") {
		t.Fatalf("应注入 Manager 记录的 socket，实际 %v", env)
	}
	if !hasEnv(env, "TIANSHU_AGENT_ID=a-7") {
		t.Fatalf("应注入 Agent ID，实际 %v", env)
	}
}

func hasEnv(env []string, want string) bool {
	for _, e := range env {
		if e == want {
			return true
		}
	}
	return false
}

func hasPrefix(env []string, prefix string) bool {
	for _, e := range env {
		if strings.HasPrefix(e, prefix) {
			return true
		}
	}
	return false
}
