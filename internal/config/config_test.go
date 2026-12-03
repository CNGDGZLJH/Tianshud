package config

import "testing"

func TestLoadDevConfig(t *testing.T) {
	t.Setenv("TIANSHU_SOCK", "")
	c, err := Load("../../configs/dev.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if c.Socket == "" || c.Gateway.Default == "" || len(c.Gateway.Backends) == 0 {
		t.Fatalf("开发配置不完整：%+v", c)
	}
	for _, b := range c.Gateway.Backends {
		if b.Name == "vllm" && (b.KVCapacityTokens <= 0 || b.AffinityWindow != 1) {
			t.Fatalf("vllm 后端应配好 KV 容量和缓存亲和：%+v", b)
		}
	}
	t.Setenv("TIANSHU_SOCK", "/tmp/x.sock")
	c, err = Load("../../configs/dev.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if c.Socket != "/tmp/x.sock" {
		t.Fatalf("环境变量 TIANSHU_SOCK 应当覆盖配置，实际 %q", c.Socket)
	}
}
