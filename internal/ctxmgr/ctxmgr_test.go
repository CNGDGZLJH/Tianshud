package ctxmgr

import "testing"

func TestSharedSegmentStoredOnce(t *testing.T) {
	m := NewManager()
	repo := "仓库说明：这是一个纯 Python 的小型库。"
	a := m.Put(Shared, "user", "", repo)
	b := m.Put(Shared, "user", "", repo)
	if a != b || m.Len() != 1 {
		t.Fatalf("相同内容应当只存一份：%s %s，共 %d 段", a, b, m.Len())
	}
}

func TestForkIsCopyOnWrite(t *testing.T) {
	m := NewManager()
	sys := m.Put(System, "system", "", "你在天枢上运行。")
	parent, err := m.Append(m.NewView("a-1", 8000), sys)
	if err != nil {
		t.Fatal(err)
	}
	child := m.Fork(parent, "a-2")
	note := m.Put(History, "assistant", "a-2", "子 Agent 自己的历史")
	child2, err := m.Append(child, note)
	if err != nil {
		t.Fatal(err)
	}
	if len(parent.Refs) != 1 || len(child2.Refs) != 2 {
		t.Fatalf("子视图追加段不应影响父视图：父 %v，子 %v", parent.Refs, child2.Refs)
	}
	if s, _ := m.Get(sys); s.Refs != 2 {
		t.Fatalf("共享段的引用计数应为 2，实际 %d", s.Refs)
	}
}

// 三个不同角色的视图拼出来的 messages，前两条（系统提示、共享知识）完全相同。
func TestAssembleStablePrefix(t *testing.T) {
	m := NewManager()
	sys := m.Put(System, "system", "", "你在天枢上运行。")
	repo := m.Put(Shared, "user", "", "仓库说明……")
	var outs [][]Message
	for _, role := range []string{"planner", "coder", "tester"} {
		v := m.NewView("a-"+role, 8000)
		// 故意把易变的段先加进去，Assemble 仍应把稳定的段排在前面。
		// 角色说明每个角色不同，放在共享段之后（6.4 节的注意），这里作为本任务的输入。
		hist := m.Put(History, "assistant", "a-"+role, role+" 的历史")
		roleSeg := m.Put(Task, "user", "", "你是 "+role)
		v, err := m.Append(v, hist, roleSeg, repo, sys)
		if err != nil {
			t.Fatal(err)
		}
		outs = append(outs, m.Assemble(v))
	}
	for i := 1; i < len(outs); i++ {
		for j := 0; j < 2; j++ {
			if outs[i][j] != outs[0][j] {
				t.Fatalf("第 %d 个视图的第 %d 条消息和第一个视图不同：%v vs %v", i, j, outs[i][j], outs[0][j])
			}
		}
		if outs[i][2] == outs[0][2] {
			t.Fatal("角色说明应当各不相同")
		}
	}
}

func TestAppendUnknownSegment(t *testing.T) {
	m := NewManager()
	if _, err := m.Append(m.NewView("a-1", 100), "不存在"); err == nil {
		t.Fatal("映射不存在的段应当报错")
	}
}

func TestAgentCurrentView(t *testing.T) {
	m := NewManager()
	if v := m.ViewOf("a-1"); len(v.Refs) != 0 || v.Agent != "a-1" {
		t.Fatalf("新 Agent 的视图应当是空的：%+v", v)
	}
	sys := m.Put(System, "system", "", "你在天枢上运行。")
	q := m.Put(History, "user", "a-1", "修一下这个 bug")
	if _, err := m.AppendTo("a-1", q); err != nil {
		t.Fatal(err)
	}
	v, err := m.AppendTo("a-1", sys)
	if err != nil {
		t.Fatal(err)
	}
	if cur := m.ViewOf("a-1"); cur.Version != v.Version || len(cur.Refs) != 2 {
		t.Fatalf("当前视图应当是最新版本：%+v", cur)
	}
	if msgs := m.Assemble(v); msgs[0].Role != "system" || msgs[1].Content != "修一下这个 bug" {
		t.Fatalf("拼出来的消息不对：%+v", msgs)
	}
	if len(m.ViewOf("a-2").Refs) != 0 {
		t.Fatal("别的 Agent 的视图不受影响")
	}
	if !m.InView("a-1", q) || m.InView("a-2", q) {
		t.Fatal("InView 应当只认自己视图里的段")
	}
	if seg, _ := m.Get(sys); seg.Role() != "system" {
		t.Fatalf("段的角色不对：%q", seg.Role())
	}
	if _, err := m.AppendTo("a-1", "不存在"); err == nil {
		t.Fatal("追加不存在的段应当报错")
	}
	if len(m.ViewOf("a-1").Refs) != 2 {
		t.Fatal("追加失败时当前视图不变")
	}
}
