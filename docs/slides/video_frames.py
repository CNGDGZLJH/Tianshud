"""从演示视频、攻防视频里截答辩 PPT 用的帧：第 11、13 页。

在仓库根目录运行（要 Pillow 和 imageio-ffmpeg，录视频用的 ~/venvs/video 里都有）：

    ~/venvs/video/bin/python docs/slides/video_frames.py ~/video-out/demo-4/demo.mp4 ~/video-out/attack-2/attack.mp4

时间点照 docs/video/演示视频脚本.md、攻防视频脚本.md 的镜头表取（镜头结束前、输出都打完的那一刻）；
重录以后镜头时间变了，要照新的镜头表改下面的 FRAMES。输出到 docs/slides/figs/video-*.png。
"""

from __future__ import annotations

import subprocess
import sys
import tempfile
from pathlib import Path

import imageio_ffmpeg
from PIL import Image

OUT = Path(__file__).resolve().parent / "figs"

# (输出名, 哪段视频, 时间, 裁切框 (左, 上, 右, 下)；None 表示整帧缩到 1440×810)
FRAMES = [
    # 攻防视频镜头 11（1:31.8–1:42.6）：越权读，七种读法全是 403
    ("video-xread.png", "attack", "1:41.5", (80, 75, 1840, 590)),
    # 攻防视频镜头 15（2:07.4–2:15.9）：E6 机制版 12 种攻击的三层拦截表
    ("video-e6.png", "attack", "2:15.5", (80, 147, 1290, 605)),
    # 演示视频镜头 16（2:34.9–2:42.4）：两个任务完成后的面板全貌
    ("video-panel.png", "demo", "2:41", None),
    # 演示视频镜头 26（4:20.1–4:32.3）：rm -rf 后 microVM 回滚到快照、pytest 照常通过
    ("video-l3.png", "demo", "4:31.5", None),
]


def grab(video: str, at: str, dst: Path) -> None:
    ff = imageio_ffmpeg.get_ffmpeg_exe()
    subprocess.run([ff, "-loglevel", "error", "-y", "-ss", at, "-i", video, "-frames:v", "1", str(dst)], check=True)


def main() -> None:
    if len(sys.argv) != 3:
        raise SystemExit("用法：video_frames.py <演示视频 demo.mp4> <攻防视频 attack.mp4>")
    videos = {"demo": sys.argv[1], "attack": sys.argv[2]}
    with tempfile.TemporaryDirectory() as tmp:
        for name, which, at, box in FRAMES:
            raw = Path(tmp) / name
            grab(videos[which], at, raw)
            im = Image.open(raw).convert("RGB")
            im = im.crop(box) if box else im.resize((1440, 810), Image.LANCZOS)
            im.save(OUT / name, optimize=True)
            print(f"{OUT / name}：{im.size[0]}×{im.size[1]}，{(OUT / name).stat().st_size // 1024} KB")


if __name__ == "__main__":
    main()
