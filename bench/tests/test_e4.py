"""bench/e4.py 里不需要 tianshud 的部分：恢复时间、任务 ID 解析。"""

import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import e4  # noqa: E402


def t(frm, to, reason, at):
    return {"From": frm, "To": to, "Reason": reason, "At": at}


def test_recovery_times():
    ts = [
        t("NEW", "READY", "spawn", "2026-12-03T13:11:55.146767853Z"),
        t("READY", "FAILED", "crash", "2026-12-03T13:11:55.20802641Z"),
        t("FAILED", "READY", "restart", "2026-12-03T13:11:56.210309484Z"),
        t("READY", "FAILED", "oom", "2026-12-03T13:11:57Z"),  # 重启用尽：没有后续的 restart，不计
    ]
    got = e4.recovery_times(ts)
    assert len(got) == 1 and abs(got[0] - 1.002283) < 1e-5


def test_node_of():
    assert e4.node_of("synth-1-3tu4crqh-n005") == "n005"


class FakeClient:
    def __init__(self, tasks, agents, trans):
        self.tasks, self.agents, self.trans = tasks, agents, trans

    def request(self, method, path):
        if path == "/v1/tasks":
            return self.tasks
        if path == "/v1/agents":
            return self.agents
        return self.trans[path.split("/")[3]]


def test_measure_separates_blast_from_blocked():
    # n0 故障（hang，没完成）→ n1 受阻；n2 依赖完成却失败 → 爆炸半径；n3 故障后重启完成
    w = {
        "nodes": [
            {"id": "n0", "deps": [], "fault": {"kind": "hang"}},
            {"id": "n1", "deps": ["n0"], "fault": None},
            {"id": "n2", "deps": [], "fault": None},
            {"id": "n3", "deps": [], "fault": {"kind": "crash"}},
        ]
    }
    st = {"n0": "RUNNING", "n1": "PENDING", "n2": "FAILED", "n3": "DONE"}
    tasks = [{"id": f"synth-1-ab-{k}", "state": v} for k, v in st.items()]
    agents = [{"id": "a-3", "task_id": "synth-1-ab-n3"}]
    trans = {
        "a-3": [
            t("READY", "FAILED", "crash", "2026-12-03T13:00:00Z"),
            t("FAILED", "READY", "restart", "2026-12-03T13:00:01.5Z"),
        ]
    }
    m = e4.measure(FakeClient(tasks, agents, trans), w)
    assert m["blast_radius"] == 1 and m["blast_nodes"] == ["n2"]
    assert m["blocked"] == 1 and m["recovered"] == 1 and m["recovery_s_mean"] == "1.500"
