package sched

import "testing"

func TestParsePressure(t *testing.T) {
	text := "some avg10=12.34 avg60=5.00 avg300=1.00 total=999\nfull avg10=2.50 avg60=0.00 avg300=0.00 total=0\n"
	p, err := ParsePressure(text)
	if err != nil {
		t.Fatal(err)
	}
	if p.SomeAvg10 != 12.34 || p.SomeAvg60 != 5.0 || p.SomeAvg300 != 1.0 || p.FullAvg10 != 2.5 {
		t.Fatalf("解析结果不对：%+v", p)
	}
	if _, err := ParsePressure("garbage"); err == nil {
		t.Fatal("无 some/full 行应报错")
	}
}

func TestPressureGateHysteresis(t *testing.T) {
	g := NewPressureGate()
	if d := g.Update(12); !d.DemoteWaiting || d.AdmitAllowed || d.Level != 1 {
		t.Fatalf("12%% 应暂停准入：%+v", d)
	}
	if d := g.Update(7); d.AdmitAllowed || d.Level != 1 {
		t.Fatalf("7%% 迟滞应维持暂停：%+v", d)
	}
	if d := g.Update(35); !d.Suspend || d.Level != 2 {
		t.Fatalf("35%% 应进挂起档：%+v", d)
	}
	if d := g.Update(40); d.Suspend {
		t.Fatalf("挂起档内不应重复 Suspend：%+v", d)
	}
	if d := g.Update(3); !d.Resume || !d.AdmitAllowed || d.Level != 0 {
		t.Fatalf("3%% 应恢复：%+v", d)
	}
}

func TestAdmitGatePauses(t *testing.T) {
	s := New(Resources{CPU: 2, Mem: 1e15}, nil)
	g := NewPressureGate()
	s.SetAdmitGate(g.AdmitAllowed)
	if err := s.Submit(&Task{ID: "t1", Role: "worker", Demand: Resources{CPU: 1}}); err != nil {
		t.Fatal(err)
	}
	g.Update(20)
	if got := s.Admit(); len(got) != 0 {
		t.Fatalf("高压应暂停准入，实际 %v", got)
	}
	g.Update(0)
	if got := s.Admit(); len(got) != 1 || got[0] != "t1" {
		t.Fatalf("回落后应准入 t1，实际 %v", got)
	}
}
