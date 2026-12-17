#!/usr/bin/env python3
"""从录像（asciinema .cast，带 TSMARK 标记）生成镜头表（Markdown），写进视频脚本：每个镜头一行，
写成片里的起止时间、段落、画面（终端或面板的哪一块）、这一镜头里敲的命令、字幕。时间按 render.py 同样的规则算
（快进按倍数压缩，卡片按 dur 插入），所以和成片、.srt 对得上。

    python3 docs/video/shotlist.py demo.cast > shots.md
"""

import base64
import json
import re
import sys

MARK = re.compile(r"\x1b\]1337;TSMARK=([A-Za-z0-9+/=]*);[0-9.]+\x07")
ANSI = re.compile(r"\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b[()][0-9A-B]|\x1b[=>]")
PROMPT = "root@openEuler:~/tianshu# "
VIEW = {
    "term": "终端",
    "panel:full": "面板全貌",
    "panel:agents": "面板·Agent 列表",
    "panel:timeline": "面板·时间线",
    "panel:dag": "面板·任务 DAG",
}


def main():
    lines = open(sys.argv[1], encoding="utf-8").read().splitlines()[1:]
    items = []  # (cast 时间, 'mark', dict) 或 (cast 时间, 'cmd', 文本)
    buf, buf_t = "", 0.0
    for ln in lines:
        t, kind, data = json.loads(ln)
        if kind != "o":
            continue
        for m in MARK.finditer(data):
            items.append((t, "mark", json.loads(base64.b64decode(m.group(1)).decode("utf-8"))))
        text = ANSI.sub("", MARK.sub("", data)).replace("\r", "")
        if not buf:
            buf_t = t
        buf += text
        while "\n" in buf:
            line, buf = buf.split("\n", 1)
            if line.startswith(PROMPT) and line[len(PROMPT) :].strip():
                items.append((buf_t, "cmd", line[len(PROMPT) :].strip()))
            buf_t = t
    items.sort(key=lambda x: x[0])
    t0 = next(t for t, k, m in items if k == "mark" and m.get("start"))
    out_t, last_ct, speed = 0.0, t0, 1.0
    st = {"view": "term", "section": "", "sub": ""}
    shots = []

    def cur():
        return shots[-1] if shots else None

    def open_shot(ot, **kw):
        if cur() and cur()["end"] is None:
            cur()["end"] = ot
        shots.append(
            {
                "start": ot,
                "end": None,
                "section": st["section"],
                "view": VIEW.get(st["view"], st["view"]),
                "sub": st["sub"],
                "cmds": [],
                **kw,
            }
        )

    for t, kind, m in items:
        if t < t0:
            continue
        out_t += (t - last_ct) / speed
        last_ct = t
        if kind == "cmd":
            if cur() is None or cur().get("card"):
                open_shot(out_t)
            cur()["cmds"].append(m)
            continue
        if "speed" in m:
            speed = float(m["speed"])
            if cur():
                cur()["speed"] = max(cur().get("speed", 1), speed)
        if "card" in m:
            st["sub"] = ""
            open_shot(out_t, card=f"{m['card']}：{m.get('card2', '')}")
            out_t += m.get("dur", 5)
            cur()["end"] = out_t
            continue
        changed = False
        for k in ("view", "section", "sub"):
            if k in m and m[k] != st[k]:
                st[k] = m[k]
                changed = True
        if m.get("end"):
            if cur() and cur()["end"] is None:
                cur()["end"] = out_t
            break
        if changed and ("sub" in m or "view" in m):
            open_shot(out_t)

    def mmss(x):
        return f"{int(x // 60)}:{x % 60:04.1f}"

    print("| # | 时间 | 时长 | 段落 | 画面 | 敲的命令 | 字幕 |")
    print("|---|---|---|---|---|---|---|")
    n = 0
    for s in shots:
        if s["end"] is None or s["end"] - s["start"] < 0.05:
            continue
        n += 1
        if s.get("card"):
            view, sub = "全屏卡片", s["card"]
        else:
            view, sub = s["view"], s["sub"]
            if s.get("speed", 1) != 1:
                view += f"（快进 {s['speed']:g}×）"
        cmds = "<br>".join("`" + c.replace("|", "\\|").replace("`", "'") + "`" for c in s["cmds"]) or "—"
        print(
            f"| {n} | {mmss(s['start'])}–{mmss(s['end'])} | {s['end'] - s['start']:.0f} 秒 | {s['section']} | {view} "
            f"| {cmds} | {sub.replace('|', '｜') or '—'} |"
        )
    print(f"\n合计 {mmss(shots[-1]['end'] or out_t)}。")


if __name__ == "__main__":
    main()
