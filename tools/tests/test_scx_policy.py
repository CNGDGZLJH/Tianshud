import json
import subprocess
import sys
from pathlib import Path
from threading import Thread

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import mock_llm  # noqa: E402
import scx_policy  # noqa: E402


def test_missing_model_listener_reports_port(monkeypatch):
    def refused(*_args, **_kwargs):
        raise ConnectionRefusedError(111, "Connection refused")

    monkeypatch.setattr(scx_policy.socket, "create_connection", refused)
    with pytest.raises(RuntimeError, match=r"127\.0\.0\.1:18900.*mock_llm\.py"):
        scx_policy.check_model_listener(18900)


def test_generate_via_mock_http():
    policy = {**scx_policy.BASELINE, "bg_every": 4}
    with mock_llm.make_server(port=0, script=[policy], delay=False) as server:
        worker = Thread(target=server.serve_forever)
        worker.start()
        try:
            assert scx_policy.generate(server.server_port, "缩短后台队列等待") == policy
        finally:
            server.shutdown()
            worker.join()
    assert scx_policy.loader_args(policy)[-2:] == ["--bg-every", "4"]


@pytest.mark.parametrize("value", [False, 0, 33, "4", 4.5])
def test_reject_invalid_background_interval(value):
    with pytest.raises(ValueError):
        scx_policy.decode_policy(json.dumps({**scx_policy.BASELINE, "bg_every": value}))


def test_compare_requires_improvement_and_healthy_run():
    baseline = dict(
        seed=1,
        workload="sample",
        enforcer="sched_ext",
        success=1,
        oom=0,
        restarts=0,
        n_timeout=0,
        makespan_s=2,
        p95_latency_ms=100,
    )
    candidate = dict(baseline, makespan_s=1, p95_latency_ms=99)
    assert scx_policy.compare(baseline, candidate)
    assert not scx_policy.compare(baseline, dict(candidate, p95_latency_ms=100))
    assert not scx_policy.compare(baseline, dict(candidate, restarts=1))
    with pytest.raises(ValueError):
        scx_policy.compare(baseline, dict(candidate, workload="different"))


def test_pipeline_feeds_compiler_and_verifier_diagnostics_back(tmp_path, monkeypatch):
    prompts = []
    policy = {**scx_policy.BASELINE, "bg_every": 4}

    def generate(_port, _requirement, feedback):
        prompts.append(feedback)
        return policy

    def build(_policy, target):
        if target.name == "attempt-1":
            raise subprocess.CalledProcessError(1, "clang", stderr="clang: sample diagnostic")
        target.mkdir()

    def evaluate(loader):
        if loader.parent.name == "attempt-2":
            raise subprocess.CalledProcessError(1, "loader", stderr="libbpf: sample verifier diagnostic")
        return {"recommended": True}

    monkeypatch.setattr(scx_policy, "generate", generate)
    monkeypatch.setattr(scx_policy, "build_policy", build)
    result = scx_policy.generate_and_build(8900, "缩短等待", tmp_path, 3, evaluate)
    assert result["recommended"]
    assert "clang: sample diagnostic" in prompts[1]
    assert "libbpf: sample verifier diagnostic" in prompts[2]
    assert (tmp_path / "attempt-3" / "comparison.json").is_file()


def test_pipeline_reports_rejected_candidate_metrics(tmp_path, monkeypatch, capsys):
    baseline = dict(success=1, oom=0, restarts=0, n_timeout=0, makespan_s=5, p95_latency_ms=100)
    candidate = dict(baseline, makespan_s=6)
    monkeypatch.setattr(scx_policy, "generate", lambda *_: scx_policy.BASELINE)
    monkeypatch.setattr(scx_policy, "build_policy", lambda _, target: target.mkdir())
    with pytest.raises(ValueError, match="1 次候选均未通过"):
        scx_policy.generate_and_build(
            18900,
            "缩短等待",
            tmp_path,
            1,
            lambda _: dict(baseline=baseline, candidate=candidate, recommended=False),
        )
    assert "makespan_s 5 → 6" in capsys.readouterr().err
    assert (tmp_path / "attempt-1" / "comparison.json").is_file()


def test_pipeline_skips_previously_rejected_parameters(tmp_path, monkeypatch):
    policy = dict(scx_policy.BASELINE, bg_every=4)
    build_targets = []
    prompts = []

    def generate(_port, _requirement, feedback):
        prompts.append(feedback)
        return dict(reversed(list(policy.items()))) if len(prompts) == 2 else policy

    def build(_policy, target):
        build_targets.append(target.name)
        target.mkdir()

    monkeypatch.setattr(scx_policy, "generate", generate)
    monkeypatch.setattr(scx_policy, "build_policy", build)
    with pytest.raises(ValueError, match="3 次候选均未通过"):
        scx_policy.generate_and_build(
            18900,
            "缩短等待",
            tmp_path,
            3,
            lambda _: dict(baseline={"makespan_s": 5}, candidate={"makespan_s": 6}, recommended=False),
        )
    assert build_targets == ["attempt-1"]
    assert "请生成不同参数" in prompts[2]
    assert (tmp_path / "attempt-1" / "comparison.json").is_file()
    assert "第 1 次" in (tmp_path / "attempt-3.error.log").read_text()


def test_promote_restores_baseline_when_candidate_fails(tmp_path, monkeypatch):
    baseline, candidate = tmp_path / "baseline", tmp_path / "candidate"
    calls = []

    class Loader:
        def poll(self):
            return 1

    def start(binary):
        calls.append(binary.name)
        if binary == candidate:
            raise RuntimeError("挂载失败")
        return Loader()

    original_path = Path
    monkeypatch.setattr(scx_policy, "Path", lambda _: original_path(tmp_path / "lock"))
    monkeypatch.setattr(scx_policy, "scheduler_state", lambda: ("disabled", ""))
    monkeypatch.setattr(scx_policy, "start_loader", start)
    monkeypatch.setattr(scx_policy, "stop_loader", lambda _proc: calls.append("stop"))
    with pytest.raises(RuntimeError, match="托管策略已退出"):
        scx_policy.promote(baseline, candidate)
    assert calls == ["baseline", "stop", "candidate", "baseline", "stop"]


def test_switch_selftest_mounts_candidate_and_restores_baseline(tmp_path, monkeypatch):
    baseline, candidate = tmp_path / "baseline", tmp_path / "candidate"
    active = None
    calls = []

    class Loader:
        def poll(self):
            return None if self is active else 0

    def start(binary):
        nonlocal active
        assert active is None
        active = Loader()
        calls.append(binary.name)
        return active

    def stop(proc):
        nonlocal active
        if proc is active:
            active = None
            calls.append("stop")

    monkeypatch.setattr(scx_policy, "Path", lambda _: tmp_path / "lock")
    monkeypatch.setattr(scx_policy, "scheduler_state", lambda: ("enabled", "tianshu") if active else ("disabled", ""))
    monkeypatch.setattr(scx_policy, "start_loader", start)
    monkeypatch.setattr(scx_policy, "stop_loader", stop)
    scx_policy.promote(baseline, candidate, selftest=True)
    assert calls == ["baseline", "stop", "candidate", "stop", "baseline", "stop"]
    assert active is None


@pytest.mark.parametrize("improves", [True, False])
def test_pipeline_cli_promotes_only_after_performance_gate(tmp_path, monkeypatch, capsys, improves):
    baseline = {
        "seed": 1,
        "workload": "same",
        "enforcer": "sched_ext",
        "success": 1,
        "oom": 0,
        "restarts": 0,
        "n_timeout": 0,
        "makespan_s": 5,
        "p95_latency_ms": 100,
    }
    candidate = dict(baseline, makespan_s=4 if improves else 5, p95_latency_ms=90)
    promoted = []
    monkeypatch.setattr(
        sys, "argv", ["scx_policy.py", "pipeline", "--requirement", "降低延迟", "--attempts", "1", "--promote"]
    )
    monkeypatch.setattr(scx_policy.os, "geteuid", lambda: 0)
    monkeypatch.setattr(scx_policy, "check_model_listener", lambda _port: None)
    monkeypatch.setattr(scx_policy.tempfile, "mkdtemp", lambda **_kwargs: str(tmp_path))
    monkeypatch.setattr(scx_policy.signal, "signal", lambda *_args: None)
    monkeypatch.setattr(scx_policy, "generate", lambda *_args: dict(scx_policy.BASELINE, bg_every=4))
    monkeypatch.setattr(scx_policy, "build_policy", lambda _policy, target: target.mkdir())
    monkeypatch.setattr(
        scx_policy,
        "measure",
        lambda _policy, _seed, loader: baseline if loader.parent.name == "baseline" else candidate,
    )

    def promote(baseline_loader, candidate_loader):
        report = json.loads((tmp_path / "result.json").read_text())
        assert report["recommended"] is True
        promoted.append((baseline_loader, candidate_loader))

    monkeypatch.setattr(scx_policy, "promote", promote)
    if improves:
        scx_policy.main()
        assert json.loads(capsys.readouterr().out)["recommended"] is True
        assert promoted == [(tmp_path / "baseline/scx_tianshu", tmp_path / "attempt-1/scx_tianshu")]
    else:
        with pytest.raises(SystemExit) as error:
            scx_policy.main()
        assert error.value.code == 1
        assert not promoted
        assert not (tmp_path / "result.json").exists()
        report = json.loads((tmp_path / "attempt-1/comparison.json").read_text())
        assert report["recommended"] is False


def test_generated_source_keeps_the_fixed_policy_interface():
    template = (scx_policy.ROOT / "bpf/sched_tianshu.bpf.c").read_text()
    candidate = dict(scx_policy.BASELINE, slice_crit_ms=20, slice_norm_ms=10, bg_every=4)
    source = scx_policy.render_source(template, candidate)
    assert "#define SLICE_CRIT\t(20ULL * NS_PER_MS)" in source
    assert "#define SLICE_NORM\t(10ULL * NS_PER_MS)" in source
    assert (
        source.replace("SLICE_CRIT\t(20ULL", "SLICE_CRIT\t(5ULL")
        .replace("SLICE_NORM\t(10ULL", "SLICE_NORM\t(20ULL")
        .replace("bg_every = 4;", "bg_every = 8;")
        == template
    )
