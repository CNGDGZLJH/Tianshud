#!/usr/bin/env python3
"""把 asciinema 录像、面板截图和字幕合成 mp4（1920×1080），另出 .srt（在 linux 上运行）。

    python3 docs/video/render.py --cast demo.cast [--panel DIR --clock 秒] --out demo.mp4 --srt demo.srt
录像里的 TSMARK 标记（docs/video/lib.sh 写的）决定：从哪里开始、到哪里结束（start、end），
画面显示终端还是面板的哪一块（view），字幕（sub），左上角段落标题（section），快进倍数（speed），
插入的全屏卡片（card）。--clock 是 oe 时钟减 linux 时钟的秒数（record.sh 量的），用来把面板截图对上录像时间。
终端用 pyte 重放、Pillow 画；ffmpeg 用 imageio-ffmpeg 自带的那个。
"""

from __future__ import annotations

import argparse
import base64
import bisect
import json
import re
import subprocess
from pathlib import Path

import imageio_ffmpeg
import pyte
from PIL import Image, ImageDraw, ImageFont

W, H = 1920, 1080
TOP, BOTTOM = 58, 150  # 顶栏、字幕区高度
MONO = ("/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc", 7)
MONO_B = ("/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc", 7)
SANS = ("/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc", 2)
SANS_B = ("/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc", 2)
BG, FG, MUTED, LINE, ACCENT = "#f6f7f9", "#1f2328", "#6b7280", "#e3e5e8", "#3b915d"
TERM_BG = "#ffffff"
PALETTE = {  # 浅色终端配色
    "black": "#1f2328",
    "red": "#cf222e",
    "green": "#1a7f37",
    "brown": "#9a6700",
    "yellow": "#9a6700",
    "blue": "#0969da",
    "magenta": "#8250df",
    "cyan": "#1b7c83",
    "white": "#6e7781",
    "brightblack": "#8c959f",
    "brightred": "#a40e26",
    "brightgreen": "#2da44e",
    "brightbrown": "#bf8700",
    "brightyellow": "#bf8700",
    "brightblue": "#218bff",
    "brightmagenta": "#a475f9",
    "brightcyan": "#3192aa",
    "brightwhite": "#8c959f",
}
MARK = re.compile(r"\x1b\]1337;TSMARK=([A-Za-z0-9+/=]*);([0-9.]+)\x07")


def font(spec, size):
    return ImageFont.truetype(spec[0], size, index=spec[1])


def color(c: str, default: str) -> str:
    if c == "default":
        return default
    if re.fullmatch(r"[0-9a-fA-F]{6}", c):
        return "#" + c
    return PALETTE.get(c, default)


def load_cast(path: Path):
    lines = path.read_text(encoding="utf-8").splitlines()
    head = json.loads(lines[0])
    events, marks, pending = [], [], ""
    for ln in lines[1:]:
        t, kind, data = json.loads(ln)
        if kind != "o":
            continue
        data = pending + data
        pending = ""
        cut = data.rfind("\x1b]1337")
        if cut >= 0 and "\x07" not in data[cut:]:
            data, pending = data[:cut], data[cut:]
        for m in MARK.finditer(data):
            marks.append((t, json.loads(base64.b64decode(m.group(1)).decode("utf-8")), float(m.group(2))))
        events.append((t, MARK.sub("", data)))
    return head, events, marks


class Term:
    def __init__(self, cols, rows, size=28, lh=30):
        self.screen = pyte.Screen(cols, rows)
        self.stream = pyte.Stream(self.screen)
        self.cols, self.rows, self.cw, self.lh = cols, rows, size // 2, lh
        self.f, self.fb = font(MONO, size), font(MONO_B, size)
        self.img = None
        self.ver = 0

    def feed(self, s):
        self.stream.feed(s)
        self.img = None
        self.ver += 1

    def render(self) -> Image.Image:
        if self.img is not None:
            return self.img
        im = Image.new("RGB", (self.cols * self.cw, self.rows * self.lh), TERM_BG)
        d = ImageDraw.Draw(im)
        for y in range(self.rows):
            row = self.screen.buffer[y]
            for x in range(self.cols):
                ch = row[x]
                fg, bg = color(ch.fg, FG), color(ch.bg, TERM_BG)
                if ch.reverse:
                    fg, bg = bg, fg
                wide = x + 1 < self.cols and row[x + 1].data == ""
                if bg != TERM_BG:
                    d.rectangle(
                        [x * self.cw, y * self.lh, (x + 1 + wide) * self.cw - 1, (y + 1) * self.lh - 1], fill=bg
                    )
                if ch.data and ch.data != " ":
                    d.text((x * self.cw, y * self.lh + 1), ch.data, font=self.fb if ch.bold else self.f, fill=fg)
        cx, cy = self.screen.cursor.x, self.screen.cursor.y
        if not self.screen.cursor.hidden and cy < self.rows:
            d.rectangle(
                [cx * self.cw, cy * self.lh + 4, cx * self.cw + self.cw - 1, (cy + 1) * self.lh - 3], fill="#9aa4ae"
            )
        self.img = im
        return im


def wrap(text, f, width):
    out, cur = [], ""
    for ch in text:
        if f.getlength(cur + ch) > width:
            out.append(cur)
            cur = ch.lstrip()
        else:
            cur += ch
    if cur:
        out.append(cur)
    return out


class Painter:
    def __init__(self):
        self.f_sec, self.f_meta = font(SANS_B, 26), font(SANS, 22)
        self.f_sub = font(SANS, 36)
        self.f_title, self.f_card2 = font(SANS_B, 78), font(SANS, 36)

    def chrome(self, im, section, speed, sub):
        d = ImageDraw.Draw(im)
        d.rectangle([0, 0, W, TOP], fill="#ffffff")
        d.line([0, TOP, W, TOP], fill=LINE, width=2)
        if section:
            d.rectangle([28, 16, 33, TOP - 16], fill=ACCENT)
            d.text((46, 12), section, font=self.f_sec, fill=FG)
        meta = "openEuler 24.03 LTS SP3 · 实录"
        if speed and speed != 1:
            meta = f"▶▶ 快进 {speed:g}×   " + meta
        d.text((W - 28 - self.f_meta.getlength(meta), 16), meta, font=self.f_meta, fill=MUTED)
        y0 = H - BOTTOM
        d.rectangle([0, y0, W, H], fill="#ffffff")
        d.line([0, y0, W, y0], fill=LINE, width=2)
        if sub:
            lines = wrap(sub, self.f_sub, W - 160)[:2]
            total = len(lines) * 50
            for i, ln in enumerate(lines):
                d.text(
                    ((W - self.f_sub.getlength(ln)) / 2, y0 + (BOTTOM - total) / 2 + i * 50),
                    ln,
                    font=self.f_sub,
                    fill=FG,
                )

    def card(self, title, sub2):
        im = Image.new("RGB", (W, H), "#ffffff")
        d = ImageDraw.Draw(im)
        tw = self.f_title.getlength(title)
        d.text(((W - tw) / 2, 380), title, font=self.f_title, fill=FG)
        d.rectangle([(W - 120) / 2, 500, (W + 120) / 2, 506], fill=ACCENT)
        for i, ln in enumerate(wrap(sub2, self.f_card2, W - 300)[:3]):
            d.text(((W - self.f_card2.getlength(ln)) / 2, 545 + i * 56), ln, font=self.f_card2, fill=MUTED)
        return im


def fit(img, box):
    bx, by, bw, bh = box
    s = min(bw / img.width, bh / img.height)
    img = img.resize((max(1, int(img.width * s)), max(1, int(img.height * s))), Image.LANCZOS)
    return img, (bx + (bw - img.width) // 2, by + (bh - img.height) // 2)


class Panel:
    def __init__(self, d: Path | None):
        self.frames = []
        if d and (d / "index.jsonl").exists():
            for ln in (d / "index.jsonl").read_text().splitlines():
                r = json.loads(ln)
                self.frames.append((r["t"], d / r["png"], r["rects"], r["scale"]))
        self.frames.sort(key=lambda r: r[0])
        self.ts = [f[0] for f in self.frames]
        self.cache = {}

    def get(self, t, part):
        if not self.frames:
            return None
        i = max(0, bisect.bisect_right(self.ts, t) - 1)
        key = (i, part)
        if key not in self.cache:
            self.cache.clear()
            _, png, rects, scale = self.frames[i]
            im = Image.open(png).convert("RGB")
            if part != "full" and part in rects:
                x, y, w, h = rects[part]
                p = 10
                im = im.crop(
                    (
                        int((x - p) * scale),
                        int((y - p) * scale),
                        int((x + w + p) * scale),
                        int(min(y + h + p, im.height / scale) * scale),
                    )
                )
            elif part == "full":
                x, y, w, h = rects.get("full", [0, 0, im.width / scale, im.height / scale])
                im = im.crop((0, 0, im.width, min(im.height, int(h * scale))))
            self.cache[key] = im
        return self.cache[key]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--cast", required=True)
    ap.add_argument("--panel")
    ap.add_argument("--clock", type=float, default=0.0, help="oe 时钟减 linux 时钟（秒）")
    ap.add_argument("--out", required=True)
    ap.add_argument("--srt", required=True)
    ap.add_argument("--fps", type=int, default=20)
    a = ap.parse_args()
    head, events, marks = load_cast(Path(a.cast))
    off = sum(e - t for t, _, e in marks) / len(marks)  # oe 时间 - 录像时间
    t_start = next(t for t, m, _ in marks if m.get("start"))
    t_end = next((t for t, m, _ in marks if m.get("end")), events[-1][0])
    term = Term(head["width"], head["height"])
    panel = Panel(Path(a.panel) if a.panel else None)
    paint = Painter()
    tbox = (W - term.cols * term.cw) // 2
    content = (24, TOP + 14, W - 48, H - TOP - BOTTOM - 28)
    ff = subprocess.Popen(
        [
            imageio_ffmpeg.get_ffmpeg_exe(),
            "-y",
            "-loglevel",
            "error",
            "-f",
            "rawvideo",
            "-pix_fmt",
            "rgb24",
            "-s",
            f"{W}x{H}",
            "-r",
            str(a.fps),
            "-i",
            "-",
            "-c:v",
            "libx264",
            "-preset",
            "medium",
            "-crf",
            "20",
            "-pix_fmt",
            "yuv420p",
            "-movflags",
            "+faststart",
            a.out,
        ],
        stdin=subprocess.PIPE,
    )
    st = {"view": "term", "sub": "", "section": "", "speed": 1.0}
    subs, cur_sub, n = [], None, 0
    ei, mi, ct = 0, 0, t_start
    last_key, last_bytes = None, None

    def emit(frame_bytes, sub):
        nonlocal n, cur_sub
        tnow = n / a.fps
        if sub != (cur_sub[0] if cur_sub else None):
            if cur_sub and cur_sub[0]:
                subs.append((cur_sub[1], tnow, cur_sub[0]))
            cur_sub = (sub, tnow)
        ff.stdin.write(frame_bytes)
        n += 1

    while ei < len(events) and events[ei][0] <= t_start:
        term.feed(events[ei][1])
        ei += 1
    while ct <= t_end:
        while mi < len(marks) and marks[mi][0] <= ct:
            m = marks[mi][1]
            mi += 1
            for k in ("view", "sub", "section", "speed"):
                if k in m:
                    st[k] = m[k]
            if "card" in m:
                b = paint.card(m["card"], m.get("card2", "")).tobytes()
                for _ in range(int(m.get("dur", 5) * a.fps)):
                    emit(b, "")
        while ei < len(events) and events[ei][0] <= ct:
            term.feed(events[ei][1])
            ei += 1
        view = st["view"]
        pim = None
        if view.startswith("panel"):
            part = view.split(":", 1)[1] if ":" in view else "full"
            pim = panel.get(ct + off - a.clock, part)
        key = (
            term.ver if pim is None else None,
            id(pim) if pim is not None else None,
            st["sub"],
            st["section"],
            st["speed"],
            view,
        )
        if key == last_key:
            emit(last_bytes, st["sub"])
        else:
            im = Image.new("RGB", (W, H), BG)
            if pim is not None:
                img, pos = fit(pim, content)
                im.paste(img, pos)
                ImageDraw.Draw(im).rectangle(
                    [pos[0] - 1, pos[1] - 1, pos[0] + img.width, pos[1] + img.height], outline=LINE
                )
            else:
                timg = term.render()
                x0, y0 = tbox, TOP + (H - TOP - BOTTOM - timg.height) // 2
                ImageDraw.Draw(im).rounded_rectangle(
                    [x0 - 22, y0 - 12, x0 + timg.width + 22, y0 + timg.height + 12],
                    radius=14,
                    fill=TERM_BG,
                    outline=LINE,
                    width=2,
                )
                im.paste(timg, (x0, y0))
            paint.chrome(im, st["section"], float(st["speed"]), st["sub"])
            last_bytes, last_key = im.tobytes(), key
            emit(last_bytes, st["sub"])
        ct += float(st["speed"]) / a.fps
    for _, m, _ in marks[mi:]:  # 和 end 同一时刻的片尾卡片
        if "card" in m:
            b = paint.card(m["card"], m.get("card2", "")).tobytes()
            for _ in range(int(m.get("dur", 5) * a.fps)):
                emit(b, "")
            last_bytes = b
    emit(last_bytes, "")
    ff.stdin.close()
    ff.wait()

    def ts(x):
        ms = int(round(x * 1000))
        return f"{ms // 3600000:02d}:{ms // 60000 % 60:02d}:{ms // 1000 % 60:02d},{ms % 1000:03d}"

    Path(a.srt).write_text(
        "".join(f"{i}\n{ts(s)} --> {ts(e)}\n{t}\n\n" for i, (s, e, t) in enumerate(subs, 1)), encoding="utf-8"
    )
    print(f"{a.out}：{n / a.fps:.1f} 秒，{n} 帧；字幕 {len(subs)} 条；面板截图 {len(panel.frames)} 张")


if __name__ == "__main__":
    main()
