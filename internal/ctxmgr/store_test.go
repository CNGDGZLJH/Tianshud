package ctxmgr

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTemp(t *testing.T, dir string) *Manager {
	t.Helper()
	m, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func blobFiles(t *testing.T, dir string) int {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(dir, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), ".tmp-") {
			n++
		}
	}
	return n
}

// 验收标准第 1 条的机制部分：五个 Agent 共用同一份仓库说明时，blobs/ 里只有一份，引用计数是 5。
func TestFiveAgentsShareOneBlob(t *testing.T) {
	dir := t.TempDir()
	m := openTemp(t, dir)
	repo := m.Put(Shared, "user", "", "仓库说明：humanize 是一个把数字变成人话的小库。")
	for i := 1; i <= 5; i++ {
		agent := fmt.Sprintf("a-%d", i)
		if _, err := m.Map(agent, repo); err != nil {
			t.Fatal(err)
		}
		// 每个 Agent 再写一条自己的历史，内容一样，但段是各自的
		if _, err := m.AppendTo(agent, m.Put(History, "user", agent, "开始吧")); err != nil {
			t.Fatal(err)
		}
	}
	if n := blobFiles(t, dir); n != 2 {
		t.Fatalf("blobs/ 里应当只有 2 份正文（仓库说明、“开始吧”），实际 %d", n)
	}
	if m.Len() != 6 {
		t.Fatalf("应当有 6 个段（1 个共享 + 5 个私有历史），实际 %d", m.Len())
	}
	if s, _ := m.Get(repo); s.Refs != 5 {
		t.Fatalf("仓库说明的引用计数应为 5，实际 %d", s.Refs)
	}
}

// 同样的正文被不同的人、以不同的 Kind 写入时，各是各的段，所有者和 Kind 不会串（!19 审查第 2 条）。
func TestOwnerAndKindDoNotLeak(t *testing.T) {
	m := NewManager()
	a := m.Put(History, "user", "a-1", "同一句话")
	b := m.Put(History, "user", "a-2", "同一句话")
	shared := m.Put(Shared, "user", "", "同一句话")
	if a == b || a == shared || b == shared {
		t.Fatal("所有者或 Kind 不同的段应当是不同的段")
	}
	if m.Blobs() != 1 {
		t.Fatalf("正文应当只存一份，实际 %d 份", m.Blobs())
	}
	if s, _ := m.Get(b); s.Owner != "a-2" || s.Kind != History {
		t.Fatalf("a-2 的段属主或 Kind 不对：%+v", s)
	}
	if s, _ := m.Get(shared); s.Owner != "" || s.Kind != Shared {
		t.Fatalf("共享段属主或 Kind 不对：%+v", s)
	}
	// 两个 Agent 的工具输出一样（比如都是空输出），句柄各归各的
	h1, _ := m.PutToolResult("a-1", "bash", "")
	h2, _ := m.PutToolResult("a-2", "bash", "")
	if s1, _ := m.Get(h1); s1.Owner != "a-1" || !s1.Taint {
		t.Fatalf("工具结果段应当归调用方、带 Taint：%+v", s1)
	}
	if s2, _ := m.Get(h2); h1 == h2 || s2.Owner != "a-2" {
		t.Fatalf("相同的工具输出不应当共用别人的段：%s %s", h1, h2)
	}
}

// 历史按在视图里的先后拼，同一句话说两次也在各自的位置上。
func TestHistoryKeepsConversationOrder(t *testing.T) {
	m := NewManager()
	sys := m.Put(System, "system", "", "你是助手。")
	say := func(role, text string) {
		t.Helper()
		if _, err := m.AppendTo("a-1", m.Put(History, role, "a-1", text)); err != nil {
			t.Fatal(err)
		}
	}
	say("user", "继续")
	say("assistant", "好的，第一步")
	say("user", "继续")
	if _, err := m.AppendTo("a-1", sys); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, msg := range m.Assemble(m.ViewOf("a-1")) {
		got = append(got, msg.Content)
	}
	want := "你是助手。|继续|好的，第一步|继续"
	if strings.Join(got, "|") != want {
		t.Fatalf("拼出的顺序不对：%v", got)
	}
}

// Map 对稳定段去重（同一份 issue 被转发几次只占一份），对历史不去重。
func TestMapDedupStableOnly(t *testing.T) {
	m := NewManager()
	issue := m.Put(Task, "user", "a-1", "issue：数字 0 显示不对")
	hist := m.Put(History, "user", "a-2", "继续")
	for range 3 {
		if _, err := m.Map("a-2", issue, hist); err != nil {
			t.Fatal(err)
		}
	}
	v := m.ViewOf("a-2")
	if len(v.Refs) != 4 {
		t.Fatalf("应当是 1 份 issue + 3 条历史，实际 %v", v.Refs)
	}
	if s, _ := m.Get(issue); s.Refs != 1 {
		t.Fatalf("issue 的引用计数应为 1，实际 %d", s.Refs)
	}
	if _, err := m.Map("a-2", "不存在"); err == nil {
		t.Fatal("映射不存在的段应当报错")
	}
}

// 重启以后段、当前视图、引用计数都恢复；视图的旧版本还在，能回滚。
func TestPersistAndRecover(t *testing.T) {
	dir := t.TempDir()
	m, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	sys := m.Put(System, "system", "", "你是助手。")
	q := m.Put(History, "user", "a-1", "修一下 bug")
	if _, err := m.AppendTo("a-1", sys); err != nil {
		t.Fatal(err)
	}
	v2, err := m.AppendTo("a-1", q)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.ForkTo("a-1", "a-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetBudget("a-1", 8000); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	m = openTemp(t, dir)
	v := m.ViewOf("a-1")
	if v.Version != v2.Version+1 || v.Budget != 8000 || len(v.Refs) != 2 {
		t.Fatalf("a-1 的当前视图没恢复：%+v", v)
	}
	if msgs := m.Assemble(v); len(msgs) != 2 || msgs[1].Content != "修一下 bug" {
		t.Fatalf("恢复后正文要能从 blobs/ 读回：%+v", msgs)
	}
	if s, _ := m.Get(sys); s.Refs != 2 {
		t.Fatalf("恢复后系统段的引用计数应为 2（a-1、a-2），实际 %d", s.Refs)
	}
	old, err := m.ViewAt("a-1", 1)
	if err != nil || len(old.Refs) != 1 {
		t.Fatalf("旧版本应当还在：%+v %v", old, err)
	}
	rb, err := m.Rollback("a-1", 1)
	if err != nil || len(rb.Refs) != 1 || rb.Version != v.Version+1 {
		t.Fatalf("回滚失败：%+v %v", rb, err)
	}
	if s, _ := m.Get(q); s.Refs != 1 {
		t.Fatalf("回滚后 a-1 不再引用那句话，只剩 a-2 引用，应为 1，实际 %d", s.Refs)
	}
	// 释放以后再用同一个名字，版本号接着往下编，不和旧版本撞号
	if err := m.Release("a-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.AppendTo("a-2", sys); err != nil {
		t.Fatalf("释放后再用同名 Agent 失败：%v", err)
	}
}

// 引用计数为 0 的段过了宽限期才回收；正文没人用了才删文件；存根占着完整段。
func TestCollect(t *testing.T) {
	dir := t.TempDir()
	m := openTemp(t, dir)
	clock := time.Unix(1_700_000_000, 0)
	m.now = func() time.Time { return clock }

	keep := m.Put(History, "user", "a-1", "要留着的")
	gone := m.Put(History, "user", "a-1", "没人要的")
	twin := m.Put(History, "user", "a-2", "要留着的") // 和 keep 共用正文
	big := strings.Repeat("FAILED tests/test_x.py::test_case - AssertionError\n", 400)
	stub, swapped := m.PutToolResult("a-1", "bash", big)
	if !swapped {
		t.Fatal("大输出应当换出")
	}
	if _, err := m.AppendTo("a-1", keep, stub); err != nil {
		t.Fatal(err)
	}
	if n := m.Collect(time.Minute); n != 0 {
		t.Fatalf("宽限期内不应回收，回收了 %d 个", n)
	}
	clock = clock.Add(2 * time.Minute)
	if n := m.Collect(time.Minute); n != 2 {
		t.Fatalf("应当回收 gone 和 twin 两个段，实际 %d", n)
	}
	if _, ok := m.Get(gone); ok {
		t.Fatal("gone 应当被回收")
	}
	if _, ok := m.Get(twin); ok {
		t.Fatal("twin 应当被回收")
	}
	if _, ok := m.Get(keep); !ok {
		t.Fatal("keep 还在视图里，不能回收")
	}
	if _, err := os.Stat(filepath.Join(dir, "blobs", BlobHash("要留着的"))); err != nil {
		t.Fatal("twin 被回收了，但正文还有 keep 在用，不能删")
	}
	if _, err := os.Stat(filepath.Join(dir, "blobs", BlobHash("没人要的"))); !os.IsNotExist(err) {
		t.Fatal("没人用的正文应当删掉")
	}
	full, _ := m.Get(stub)
	if _, ok := m.Get(full.Full); !ok {
		t.Fatal("存根还活着，它换出的完整段不能回收")
	}
	// 存根离开视图以后，存根先回收，完整段下一轮再回收
	if _, err := m.Unmap("a-1", stub); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Minute)
	m.Collect(time.Minute)
	clock = clock.Add(2 * time.Minute)
	m.Collect(time.Minute)
	if _, ok := m.Get(full.Full); ok {
		t.Fatal("存根回收以后完整段也应当回收")
	}
}

// 验收标准第 3 条的机制部分：50 KB 的测试日志，视图里只有存根；ctx_read 能读到需要的那几行。
func TestSwapOutAndCtxRead(t *testing.T) {
	m := NewManager()
	var b strings.Builder
	for i := 1; b.Len() < 50<<10; i++ {
		fmt.Fprintf(&b, "tests/test_number.py::test_case_%04d PASSED\n", i)
		if i == 700 {
			b.WriteString("tests/test_number.py::test_intword_zero FAILED - assert '0' == 'zero'\n")
		}
	}
	b.WriteString("==== 1 failed, 1200 passed in 3.21s ====\n")
	log := b.String()
	small, swapped := m.PutToolResult("a-1", "bash", "1 passed")
	if swapped {
		t.Fatal("小输出不应换出")
	}
	stub, swapped := m.PutToolResult("a-1", "bash", log)
	if !swapped {
		t.Fatal("50 KB 的日志应当换出")
	}
	if _, err := m.Map("a-1", small, stub); err != nil {
		t.Fatal(err)
	}
	v := m.ViewOf("a-1")
	if tok := m.Tokens(v); tok > SwapThreshold/2 {
		t.Fatalf("视图里只该有存根，现在有 %d token", tok)
	}
	st, _ := m.Get(stub)
	if !strings.Contains(st.Blob, st.Full) || !strings.Contains(st.Blob, "1 failed, 1200 passed") ||
		!strings.Contains(st.Blob, "ctx_read") {
		t.Fatalf("存根要有完整段的 ID、末尾的汇总和读法：\n%s", st.Blob)
	}
	// 能读：完整段是它视图里存根换出的
	got, err := m.ReadLines("a-1", st.Full, 699, 702)
	if err != nil || !strings.Contains(got, "701: tests/test_number.py::test_intword_zero FAILED") {
		t.Fatalf("ctx_read 没读到失败的那一行：%v\n%s", err, got)
	}
	// 读很多行时按 ReadLimit 截断，并告诉下次从哪开始
	got, err = m.ReadLines("a-1", st.Full, 1, 0)
	if err != nil || EstimateTokens(got) > ReadLimit+100 || !strings.Contains(got, "下次从第") {
		t.Fatalf("读全文应当被截断：%v，%d token", err, EstimateTokens(got))
	}
	// 别的 Agent 视图里没有这个存根，读不到
	if _, err := m.ReadLines("a-2", st.Full, 1, 3); err != ErrNoAccess {
		t.Fatalf("a-2 不该读到 a-1 的日志：%v", err)
	}
	// 存根随消息发给 a-2、a-2 映射以后就能读（读权限跟着视图走）
	if _, err := m.Map("a-2", stub); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ReadLines("a-2", st.Full, 1, 3); err != nil {
		t.Fatalf("a-2 映射存根以后应当能读：%v", err)
	}
}

// OpenAI messages 和段互相转换：system 成共享的系统段，tool 带 Taint，其余是私有历史；拼回去内容不变。
func TestMessagesRoundTrip(t *testing.T) {
	m := NewManager()
	in := []Message{
		{Role: "system", Content: "你是助手。"},
		{Role: "user", Content: "修 bug"},
		{Role: "assistant", Content: `{"tool": "bash", "args": {"cmd": "pytest"}}`},
		{Role: "tool", Content: "1 failed"},
	}
	v, err := m.Import("a-1", in)
	if err != nil {
		t.Fatal(err)
	}
	out := m.Assemble(v)
	if len(out) != len(in) {
		t.Fatalf("条数不对：%+v", out)
	}
	for i := range in {
		if out[i] != in[i] {
			t.Fatalf("第 %d 条拼回来不一样：%+v vs %+v", i, out[i], in[i])
		}
	}
	if s, _ := m.Get(v.Refs[0]); s.Kind != System || s.Owner != "" {
		t.Fatalf("system 消息应当是没有所有者的系统段：%+v", s)
	}
	if s, _ := m.Get(v.Refs[3]); s.Kind != ToolOut || !s.Taint {
		t.Fatalf("tool 消息应当是带 Taint 的工具结果段：%+v", s)
	}
	// 另一个 Agent 导入同一句系统提示，共用同一个段，前缀相同
	v2, err := m.Import("a-2", in[:1])
	if err != nil || v2.Refs[0] != v.Refs[0] {
		t.Fatal("同样的系统提示应当共用一个段")
	}
}

// 子 Agent 起来以后抢先写了一段，ForkTo 把父视图接在前面，子的那段不丢；父视图不受影响。
func TestForkToKeepsChildSegments(t *testing.T) {
	m := NewManager()
	sys := m.Put(System, "system", "", "你是助手。")
	plan := m.Put(Task, "user", "a-1", "计划：改 number.py")
	if _, err := m.AppendTo("a-1", sys, plan); err != nil {
		t.Fatal(err)
	}
	early := m.Put(History, "user", "a-2", "子 Agent 抢先写的")
	if _, err := m.AppendTo("a-2", early); err != nil {
		t.Fatal(err)
	}
	v, err := m.ForkTo("a-1", "a-2")
	if err != nil || len(v.Refs) != 3 || v.Refs[2] != early {
		t.Fatalf("子视图应当是父的两段加自己的一段：%+v %v", v, err)
	}
	if p := m.ViewOf("a-1"); len(p.Refs) != 2 {
		t.Fatalf("父视图不应受影响：%v", p.Refs)
	}
	if s, _ := m.Get(plan); s.Refs != 2 {
		t.Fatalf("计划段被父子两个视图引用，应为 2，实际 %d", s.Refs)
	}
}
