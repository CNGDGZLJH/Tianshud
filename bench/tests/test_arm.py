import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

import arm  # noqa: E402


def test_daemon_config_mock():
    cfg = arm.daemon_config("affinity", 8000, 2, "/d", "/w")
    gw = cfg["gateway"]
    assert gw["default"] == "mock"
    mock = next(b for b in gw["backends"] if b["name"] == "mock")
    assert mock["affinity_window"] == 1 and mock["max_inflight"] == 2
    assert cfg["context"]["layout"] == "stable" and cfg["context"]["budget"] == 8000


def test_daemon_config_vllm():
    """正式 E2：真模型后端取 dev.yaml 的定义，只换地址；亲和与并发上限照这一档设。"""
    cfg = arm.daemon_config("share", 8000, 4, "/d", "/w", "vllm", "http://10.0.2.2:18000/v1")
    gw = cfg["gateway"]
    assert gw["default"] == "vllm" and [b["name"] for b in gw["backends"]] == ["vllm"]
    b = gw["backends"][0]
    assert b["base_url"] == "http://10.0.2.2:18000/v1" and b["max_inflight"] == 4 and b["affinity_window"] == 0
    assert b.get("extra_body"), "关思考模式的 extra_body 要跟着 dev.yaml 带过来"
    assert cfg["context"]["layout"] == "naive" and cfg["context"]["budget"] == 0
