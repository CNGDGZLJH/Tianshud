"""生成答辩 PPT 初稿：python docs/slides/build_deck.py（在仓库根目录运行，先跑 make_figs.py）。

输出 docs/slides/out/天枢答辩.pptx（不进 Git）。提纲见 docs/defense-plan.md 第 1 节。
每页正文不超过三行，细节和讲稿写在备注里；数字的出处写在页脚和备注里，
和 docs/design-ch10-evaluation.md 及各章一致。还没有正式数字的页在页脚标「待 E2」，
还没有素材的标【待补】。
"""

from __future__ import annotations

import subprocess
import sys
from pathlib import Path

from lxml import etree
from pptx import Presentation
from pptx.dml.color import RGBColor
from pptx.enum.dml import MSO_LINE_DASH_STYLE
from pptx.enum.shapes import MSO_CONNECTOR, MSO_SHAPE
from pptx.enum.text import MSO_ANCHOR, PP_ALIGN
from pptx.oxml.ns import qn
from pptx.util import Inches, Pt

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
FIGS = HERE / "figs"
OUT = HERE / "out" / "天枢答辩.pptx"
NOTES = HERE / "notes.md"

FONT = "Source Han Sans SC"  # linux 上的思源黑体；放映的电脑没有这个字体时会被替换
PRIMARY = RGBColor(0x1F, 0x4E, 0x8C)
PRIMARY_PALE = RGBColor(0xEE, 0xF3, 0xFA)
TEXT = RGBColor(0x1F, 0x29, 0x33)
GREY_DARK = RGBColor(0x4B, 0x55, 0x63)
GREY = RGBColor(0x9C, 0xA3, 0xAF)
GREY_LIGHT = RGBColor(0xE5, 0xE7, 0xEB)
GREY_PALE = RGBColor(0xF5, 0xF6, 0xF8)
WHITE = RGBColor(0xFF, 0xFF, 0xFF)

W, H = 13.333, 7.5


# ------------------------------------------------------------------ 基础工具
def set_font(run, size, bold=False, color=TEXT):
    f = run.font
    f.name = FONT
    f.size = Pt(size)
    f.bold = bold
    f.color.rgb = color
    rpr = run._r.get_or_add_rPr()
    for tag in ("a:ea", "a:cs"):
        el = rpr.find(qn(tag))
        if el is None:
            el = etree.SubElement(rpr, qn(tag))
        el.set("typeface", FONT)


def text(
    slide, x, y, w, h, lines, size=18, bold=False, color=TEXT, align=PP_ALIGN.LEFT, anchor=MSO_ANCHOR.TOP, spacing=1.15
):
    """lines：字符串，或段落列表；段落可以是字符串或 [(文字, {size,bold,color}), ...]。"""
    tb = slide.shapes.add_textbox(Inches(x), Inches(y), Inches(w), Inches(h))
    tf = tb.text_frame
    tf.word_wrap = True
    tf.margin_left = tf.margin_right = Inches(0.02)
    tf.margin_top = tf.margin_bottom = Inches(0.02)
    tf.vertical_anchor = anchor
    if isinstance(lines, str):
        lines = [lines]
    for i, para in enumerate(lines):
        p = tf.paragraphs[0] if i == 0 else tf.add_paragraph()
        p.alignment = align
        p.line_spacing = spacing
        runs = para if isinstance(para, list) else [(para, {})]
        for t, st in runs:
            r = p.add_run()
            r.text = t
            set_font(r, st.get("size", size), st.get("bold", bold), st.get("color", color))
    return tb


def box(
    slide,
    x,
    y,
    w,
    h,
    label="",
    fill=PRIMARY_PALE,
    line=PRIMARY,
    size=14,
    bold=False,
    color=TEXT,
    shape=MSO_SHAPE.ROUNDED_RECTANGLE,
    dashed=False,
    align=PP_ALIGN.CENTER,
    line_w=1.0,
    radius=0.12,
):
    s = slide.shapes.add_shape(shape, Inches(x), Inches(y), Inches(w), Inches(h))
    if shape == MSO_SHAPE.ROUNDED_RECTANGLE:
        s.adjustments[0] = min(0.5, radius / min(w, h))
    if fill is None:
        s.fill.background()
    else:
        s.fill.solid()
        s.fill.fore_color.rgb = fill
    if line is None:
        s.line.fill.background()
    else:
        s.line.color.rgb = line
        s.line.width = Pt(line_w)
        if dashed:
            s.line.dash_style = MSO_LINE_DASH_STYLE.DASH
    s.shadow.inherit = False
    tf = s.text_frame
    tf.word_wrap = True
    tf.margin_left = tf.margin_right = Inches(0.06)
    tf.margin_top = tf.margin_bottom = Inches(0.03)
    tf.vertical_anchor = MSO_ANCHOR.MIDDLE
    lines = label if isinstance(label, list) else [label]
    for i, para in enumerate(lines):
        p = tf.paragraphs[0] if i == 0 else tf.add_paragraph()
        p.alignment = align
        runs = para if isinstance(para, list) else [(para, {})]
        for t, st in runs:
            r = p.add_run()
            r.text = t
            set_font(r, st.get("size", size), st.get("bold", bold), st.get("color", color))
    return s


def arrow(slide, x1, y1, x2, y2, color=GREY_DARK, width=1.5, dashed=False):
    c = slide.shapes.add_connector(MSO_CONNECTOR.STRAIGHT, Inches(x1), Inches(y1), Inches(x2), Inches(y2))
    c.line.color.rgb = color
    c.line.width = Pt(width)
    if dashed:
        c.line.dash_style = MSO_LINE_DASH_STYLE.DASH
    ln = c.line._get_or_add_ln()
    tail = etree.SubElement(ln, qn("a:tailEnd"))
    tail.set("type", "triangle")
    tail.set("w", "med")
    tail.set("len", "med")
    return c


def picture(slide, name, x, y, w=None, h=None):
    path = FIGS / name
    kw = {}
    if w is not None:
        kw["width"] = Inches(w)
    if h is not None:
        kw["height"] = Inches(h)
    return slide.shapes.add_picture(str(path), Inches(x), Inches(y), **kw)


def todo(slide, x, y, w, h, label, size=14):
    """【待补】占位框：灰色虚线框。"""
    return box(slide, x, y, w, h, label, fill=GREY_PALE, line=GREY, dashed=True, size=size, color=GREY_DARK)


class Deck:
    def __init__(self):
        self.prs = Presentation()
        self.prs.slide_width = Inches(W)
        self.prs.slide_height = Inches(H)
        self.blank = self.prs.slide_layouts[6]
        self.n = 0
        self.missing: list[str] = []
        self.notes = load_notes()
        self.fmt: dict[str, str] = {}

    def slide(self, title=None, lead=None, source=None, tag=None, notes=True, backup=False):
        s = self.prs.slides.add_slide(self.blank)
        self.n += 1
        if title:
            box(s, 0.38, 0.5, 0.09, 0.52, fill=PRIMARY, line=None, shape=MSO_SHAPE.RECTANGLE)
            text(s, 0.6, 0.38, 12.1, 0.75, title, size=28, bold=True, anchor=MSO_ANCHOR.MIDDLE)
        if lead:
            text(s, 0.6, 1.15, 12.1, 0.6, lead, size=18, color=GREY_DARK)
        if title:
            self.footer(s, source, tag, backup)
        if notes:
            body = self.notes.get(self.n)
            if body is None:
                raise SystemExit(f"notes.md 里没有第 {self.n} 页")
            for k, v in self.fmt.items():
                body = body.replace("{" + k + "}", v)
            s.notes_slide.notes_text_frame.text = body
        return s

    def footer(self, s, source, tag, backup):
        ln = s.shapes.add_connector(MSO_CONNECTOR.STRAIGHT, Inches(0.6), Inches(6.98), Inches(W - 0.6), Inches(6.98))
        ln.line.color.rgb = GREY_LIGHT
        ln.line.width = Pt(0.75)
        x = 0.6
        if tag:
            box(
                s,
                x,
                7.06,
                0.62 if len(tag) <= 2 else 0.95,
                0.27,
                tag,
                fill=GREY_DARK,
                line=None,
                size=10,
                bold=True,
                color=WHITE,
                radius=0.05,
            )
            x += 0.72 if len(tag) <= 2 else 1.05
        if source:
            text(s, x, 7.05, 9.2 - (x - 0.6), 0.32, source, size=10, color=GREY_DARK, anchor=MSO_ANCHOR.MIDDLE)
        right = "天枢 TianShu · 三人行必有死锁 · " + ("备用 " if backup else "") + str(self.n)
        text(
            s,
            9.3,
            7.05,
            W - 0.6 - 9.3,
            0.32,
            right,
            size=10,
            color=GREY,
            align=PP_ALIGN.RIGHT,
            anchor=MSO_ANCHOR.MIDDLE,
        )

    def save(self):
        OUT.parent.mkdir(parents=True, exist_ok=True)
        self.prs.save(OUT)


def load_notes() -> dict[int, str]:
    """读 notes.md：「## 第 N 页」下面到下一个标题之前的文字是第 N 页的备注。"""
    notes: dict[int, list[str]] = {}
    cur = None
    for line in NOTES.read_text(encoding="utf-8").splitlines():
        if line.startswith("## 第 ") and line.endswith(" 页"):
            cur = int(line[5:-2])
            notes[cur] = []
        elif cur is not None:
            notes[cur].append(line)
    return {k: "\n".join(v).strip() for k, v in notes.items()}


def code_size() -> tuple[int, int, int]:
    """Go 非测试、Go 测试、Python 非测试的行数，口径和设计文档表 9.1 相同（scripts/locstat.py：不算空行和注释）。"""
    out = subprocess.run(
        [sys.executable, "scripts/locstat.py"], cwd=ROOT, capture_output=True, text=True, check=True
    ).stdout
    langs = {}
    for line in out.splitlines():
        parts = line.split("\t")
        if len(parts) == 4 and parts[1].isdigit():
            langs[parts[0]] = (int(parts[2]), int(parts[3]))
    return langs["Go"][0], langs["Go"][1], langs["Python"][0]


def stat(slide, x, y, w, big, small, big_size=34, color=PRIMARY):
    text(slide, x, y, w, 0.7, big, size=big_size, bold=True, color=color)
    text(slide, x, y + 0.72, w, 0.8, small, size=13, color=GREY_DARK)


# ------------------------------------------------------------------ 各页
def build() -> Deck:
    d = Deck()

    # 1 封面 -------------------------------------------------------------
    s = d.slide()
    box(s, 0, 0, W, 0.18, fill=PRIMARY, line=None, shape=MSO_SHAPE.RECTANGLE)
    text(s, 0.9, 1.9, 11.5, 1.2, "天枢 TianShu", size=54, bold=True, color=PRIMARY)
    text(s, 0.9, 3.05, 11.5, 0.8, "让智能体成为操作系统的一等公民", size=30, color=TEXT)
    box(s, 0.9, 4.05, 1.2, 0.05, fill=PRIMARY, line=None, shape=MSO_SHAPE.RECTANGLE)
    text(
        s,
        0.9,
        4.35,
        11.5,
        1.6,
        [
            "2026 全国大学生计算机系统能力大赛 · OS 设计赛功能挑战赛道",
            "队名：三人行必有死锁　　成员：安南、刘金河、王浩　　指导教师：陈鹏飞",
        ],
        size=18,
        color=GREY_DARK,
        spacing=1.5,
    )
    text(s, 0.9, 6.6, 11.5, 0.4, "面向多智能体的 OS 级 Agent Runtime · 运行在 openEuler 上", size=13, color=GREY)

    # 2 问题 -------------------------------------------------------------
    s = d.slide(
        "多 Agent 系统缺一个「管事的」",
        "框架把 Agent 当成 Python 对象；操作系统只看到一个普通进程，不知道里面在发生什么。",
        source="赛题背景四个问题（设计文档 1.1 节）；例子：E1 FIFO 组（物理机，图 10.1）、E4 B0 场景三（表 10.5）",
    )
    probs = [
        ("抢资源", "没有统一调度"),
        ("反复复制", "上下文与 KV cache"),
        ("没有统一抽象", "模型、工具与系统资源"),
        ("看不见、管不住", "缺系统级观测与控制"),
    ]
    for i, (a, b) in enumerate(probs):
        r, c = divmod(i, 2)
        x, y = 0.6 + c * 3.55, 2.15 + r * 2.15
        box(
            s,
            x,
            y,
            3.35,
            1.95,
            [
                [
                    (f"{i + 1}  ", {"color": GREY, "size": 20, "bold": True}),
                    (a, {"size": 24, "bold": True, "color": PRIMARY}),
                ],
                [(b, {"size": 15, "color": GREY_DARK})],
            ],
            fill=WHITE,
            line=GREY_LIGHT,
            line_w=1.25,
        )
    box(s, 8.0, 2.15, 4.73, 4.25, fill=PRIMARY_PALE, line=None)
    text(s, 8.3, 2.35, 4.2, 0.4, "真实例子（E1，FIFO）", size=14, bold=True, color=GREY_DARK)
    text(
        s,
        8.3,
        2.85,
        4.2,
        1.1,
        [[("9", {"size": 66, "bold": True, "color": PRIMARY}), ("  次 OOM 击杀", {"size": 20, "color": TEXT})]],
    )
    text(
        s,
        8.3,
        4.15,
        4.2,
        1.0,
        "50 个 Agent 挤进 512 MiB 内存，不做准入，5 轮实验里内核杀了 9 次进程",
        size=15,
        color=GREY_DARK,
    )
    text(
        s,
        8.3,
        5.25,
        4.2,
        1.0,
        "E4：LangGraph 原生写法里一个节点崩溃就带走整张图，故障概率 5% 时成功率只剩 26%",
        size=13,
        color=GREY_DARK,
    )

    # 3 一句话方案 -------------------------------------------------------
    s = d.slide(
        "一句话：把 Agent 当进程来管",
        "设计主线：Agent 即进程，上下文即内存，工具调用即系统调用，模型即设备。",
        source="设计文档 1.3 节、表 2.1",
    )
    cards = [
        ("Agent", "进程", ["ACB 对应 PCB", "一棵 cgroup 子树"]),
        ("上下文", "内存", ["段像物理页，视图像页表", "共享、换出、写时复制"]),
        ("工具调用", "系统调用", ["陷入 tianshud", "能力表、沙箱、审计"]),
        ("模型", "设备", ["网关统一排队", "限流、优先级、缓存亲和"]),
    ]
    for i, (a, b, sub) in enumerate(cards):
        x = 0.6 + i * 3.06
        box(s, x, 2.1, 2.86, 3.75, fill=WHITE, line=GREY_LIGHT, line_w=1.25)
        text(s, x, 2.45, 2.86, 0.6, a, size=24, bold=True, color=TEXT, align=PP_ALIGN.CENTER)
        text(s, x, 3.05, 2.86, 0.4, "即", size=16, color=GREY, align=PP_ALIGN.CENTER)
        box(s, x + 0.43, 3.55, 2.0, 0.85, b, fill=PRIMARY, line=None, size=26, bold=True, color=WHITE)
        text(s, x + 0.15, 4.85, 2.56, 1.2, sub, size=14, color=GREY_DARK, align=PP_ALIGN.CENTER, spacing=1.4)

    # 4 总体架构 ---------------------------------------------------------
    s = d.slide(
        "总体架构：一个守护进程，夹在框架和内核之间",
        "控制面决定「谁、何时、用多少」；执行面负责「在哪、怎么、能不能」。",
        source="设计文档第 2 章 2.2–2.3 节",
    )
    # 客户端
    text(s, 0.6, 1.95, 1.3, 0.6, "客户端", size=14, bold=True, color=GREY_DARK, anchor=MSO_ANCHOR.MIDDLE)
    for i, t in enumerate(["Python SDK", "LangGraph、AutoGen\n适配器", "tsctl 命令行", "观测面板"]):
        box(s, 1.9 + i * 2.15, 1.95, 2.0, 0.6, t, fill=WHITE, line=GREY, size=13)
    box(
        s,
        1.9,
        2.67,
        8.45,
        0.36,
        "Unix socket · HTTP + JSON · SSE　　身份：SO_PEERCRED + /proc/<pid>/cgroup",
        fill=GREY_PALE,
        line=None,
        size=12,
        color=GREY_DARK,
    )
    # tianshud
    box(s, 0.6, 3.12, 9.75, 2.62, fill=None, line=PRIMARY, line_w=1.75)
    text(s, 0.75, 3.18, 3, 0.35, "tianshud（Go，单个二进制）", size=13, bold=True, color=PRIMARY)
    text(s, 0.8, 3.55, 1.0, 0.3, "控制面", size=12, bold=True, color=GREY_DARK)
    text(s, 5.6, 3.55, 1.0, 0.3, "执行面", size=12, bold=True, color=GREY_DARK)
    ctrl = ["生命周期与监督树", "两级调度器", "上下文管理器", "通信总线"]
    exe = ["分级沙箱 L1 / L3", "策略引擎与审计", "观测（eBPF、事件流）", "模型网关"]
    for i, t in enumerate(ctrl):
        r, c = divmod(i, 2)
        box(s, 0.8 + c * 2.3, 3.88 + r * 0.66, 2.18, 0.56, t, fill=PRIMARY, line=None, size=13, color=WHITE)
    for i, t in enumerate(exe):
        r, c = divmod(i, 2)
        box(s, 5.6 + c * 2.3, 3.88 + r * 0.66, 2.18, 0.56, t, fill=PRIMARY_PALE, line=PRIMARY, size=13)
    box(
        s,
        0.8,
        5.25,
        9.38,
        0.36,
        "持久层：SQLite（WAL）—— ACB、任务、未投递消息、检查点、审计",
        fill=GREY_PALE,
        line=None,
        size=12,
        color=GREY_DARK,
    )
    # 模型后端
    box(
        s,
        10.75,
        3.12,
        1.98,
        2.62,
        [[("模型后端", {"bold": True, "size": 13})], "DeepSeek", "vLLM", "模拟服务"],
        fill=WHITE,
        line=GREY,
        size=13,
    )
    arrow(s, 10.08, 4.82, 10.75, 4.82)
    # 内核
    text(s, 0.6, 5.98, 1.3, 0.7, "openEuler\n内核", size=13, bold=True, color=GREY_DARK, anchor=MSO_ANCHOR.MIDDLE)
    for i, t in enumerate(
        ["cgroup v2\ncpu.weight · memory · freeze · kill", "eBPF\nLSM · 跟踪点 · sched_ext", "KVM\nFirecracker microVM"]
    ):
        box(s, 1.9 + i * 3.62, 5.95, 3.45, 0.82, t, fill=GREY_LIGHT, line=None, size=12)

    # 5 Agent 抽象 -------------------------------------------------------
    s = d.slide(
        "Agent 抽象：ACB、状态机和内核对象",
        source="第 3 章（刘金河）；状态机照 internal/acb/acb.go；冻结检查 12.10；覆盖率 !65",
    )
    picture(s, "states.png", 0.45, 1.35, w=7.6)
    pts = [
        ("出生就在 cgroup 里", "clone3(CLONE_INTO_CGROUP)，不留窗口"),
        ("挂起、终止交给内核", "cgroup.freeze，cgroup.kill 杀整棵树"),
        ("身份由内核认定", "SO_PEERCRED + cgroup 路径，冒充不了"),
    ]
    for i, (a, b) in enumerate(pts):
        y = 1.7 + i * 1.3
        box(s, 8.35, y, 0.08, 0.95, fill=PRIMARY, line=None, shape=MSO_SHAPE.RECTANGLE)
        text(s, 8.6, y - 0.03, 4.2, 0.5, a, size=19, bold=True)
        text(s, 8.6, y + 0.48, 4.2, 0.5, b, size=13, color=GREY_DARK)
    box(
        s,
        8.35,
        5.65,
        4.38,
        0.9,
        [[("冻结检查第 3、7 章现场实测全过", {"bold": True, "color": PRIMARY})], "internal/acb 覆盖率 100%"],
        fill=PRIMARY_PALE,
        line=None,
        size=13,
        align=PP_ALIGN.LEFT,
    )

    # 6 调度结构 ---------------------------------------------------------
    s = d.slide(
        "调度：两级结构",
        "用户态看得到任务依赖和语义，决定谁先、谁能进来；内核按关键、普通、后台三类执行。",
        source="第 4 章（刘金河）图 4.1；12.04 真机验收（docs/notes/2026-12-13-功能冻结检查.md 第 4 章）",
    )
    text(s, 0.6, 1.95, 4, 0.35, "用户态 tianshud", size=13, bold=True, color=PRIMARY)
    box(s, 0.6, 2.3, 7.2, 2.6, fill=None, line=PRIMARY, line_w=1.25)
    flow = ["任务 DAG\n依赖、动态派生", "优先级\n关键路径 + 老化", "准入控制\n五维资源向量"]
    for i, t in enumerate(flow):
        box(s, 0.85 + i * 2.35, 2.55, 2.0, 1.0, t, fill=PRIMARY, line=None, size=13, color=WHITE)
        if i < 2:
            arrow(s, 2.85 + i * 2.35, 3.05, 3.2 + i * 2.35, 3.05)
    box(s, 3.2, 3.85, 2.0, 0.85, "PSI 反馈\n暂停、降级、挂起", fill=PRIMARY_PALE, line=PRIMARY, size=13)
    box(s, 8.35, 3.15, 1.35, 0.9, "Enforcer\n三类", fill=WHITE, line=GREY_DARK, size=13, bold=True)
    arrow(s, 7.8, 3.05, 8.35, 3.4)
    arrow(s, 5.2, 4.28, 8.35, 3.8)
    text(s, 10.05, 1.95, 2.6, 0.35, "内核", size=13, bold=True, color=GREY_DARK)
    box(
        s,
        10.05,
        2.3,
        2.68,
        1.15,
        [[("路线二 sched_ext", {"bold": True})], "三级队列（schedx2 内核）"],
        fill=GREY_LIGHT,
        line=None,
        size=12,
    )
    box(
        s,
        10.05,
        3.75,
        2.68,
        1.15,
        [[("路线三 cpu.weight", {"bold": True})], "800 / 100 / 10（兼容退路）"],
        fill=GREY_LIGHT,
        line=None,
        size=12,
    )
    arrow(s, 9.7, 3.45, 10.05, 2.9)
    arrow(s, 9.7, 3.75, 10.05, 4.3)
    text(s, 7.9, 4.35, 2.0, 0.6, "memory.pressure", size=11, color=GREY_DARK)
    arrow(s, 10.05, 4.65, 5.2, 4.5, color=GREY, dashed=True, width=1.0)
    stat(s, 0.6, 5.2, 3.9, "8.21 → 7.16 s", "图 4.2 复现：FIFO 对关键路径", big_size=26)
    stat(s, 4.75, 5.2, 4.2, "最多同时 4 个", "20 个 2 GB 任务、8 GB 容量，全部完成", big_size=26)
    stat(s, 9.2, 5.2, 3.6, "只换 Enforcer", "换内核路线，DAG、准入、PSI 不动", big_size=26)

    # 7 调度效果 ---------------------------------------------------------
    s = d.slide(
        "调度效果：准入消除 OOM，权重保住关键任务",
        "低内存时准入把 OOM 从 9 次降到 0，代价是排队；单核竞争时关键任务从 4.45 s 缩到 0.46 s。",
        source="E1：docs/notes/w4-data/E1.csv（!62，80 轮）；单核对照：表 4.3、TestCloseoutCPUWeight",
    )
    picture(s, "e1.png", 0.5, 1.9, w=7.6)
    picture(s, "routes.png", 8.35, 1.95, w=4.4)

    # 8 上下文机制 -------------------------------------------------------
    s = d.slide(
        "上下文：段与视图",
        "段像物理页，视图像页表：相同的内容全系统只存一份，派生子 Agent 就是写时复制。",
        source="第 6 章（安南）6.3–6.5 节；测试 !21、!26",
    )
    rows = ["Planner", "Coder", "Tester"]
    shared = ["系统提示", "仓库说明", "任务：issue、计划"]
    priv = [["对话历史"], ["对话历史", "工具结果存根"], ["对话历史", "测试日志存根"]]
    x0, y0 = 1.95, 2.55
    text(s, x0, 1.95, 5.2, 0.45, "稳定前缀：逐 token 相同 → 前缀缓存命中", size=13, bold=True, color=PRIMARY)
    box(s, x0, 2.38, 5.15, 0.05, fill=PRIMARY, line=None, shape=MSO_SHAPE.RECTANGLE)
    for r, name in enumerate(rows):
        y = y0 + r * 0.8
        text(s, 0.6, y, 1.3, 0.6, name + " 视图", size=13, color=GREY_DARK, anchor=MSO_ANCHOR.MIDDLE)
        for c, t in enumerate(shared):
            box(s, x0 + c * 1.75, y, 1.65, 0.6, t, fill=PRIMARY, line=None, size=12, color=WHITE)
        for c, t in enumerate(priv[r]):
            box(s, x0 + 5.3 + c * 1.75, y, 1.65, 0.6, t, fill=WHITE, line=GREY, size=12, color=GREY_DARK)
    ys = y0 + 3 * 0.8 + 0.2
    text(s, 0.6, ys, 1.3, 0.6, "段存储", size=13, color=GREY_DARK, anchor=MSO_ANCHOR.MIDDLE)
    for c, t in enumerate(shared):
        box(s, x0 + c * 1.75, ys, 1.65, 0.6, t + " ×1", fill=PRIMARY_PALE, line=PRIMARY, size=12)
        arrow(s, x0 + c * 1.75 + 0.82, y0 + 2 * 0.8 + 0.6, x0 + c * 1.75 + 0.82, ys, color=PRIMARY, width=1.0)
    text(
        s,
        x0 + 5.3,
        ys,
        3.4,
        0.6,
        "正文只存一份，三个视图引用同一个段",
        size=12,
        color=GREY_DARK,
        anchor=MSO_ANCHOR.MIDDLE,
    )
    box(
        s,
        10.95,
        2.55,
        1.8,
        3.25,
        [
            [("换出", {"bold": True, "size": 15, "color": PRIMARY})],
            "50 KB 日志",
            "视图里只留存根",
            "ctx_read 按行换入",
            "",
            [("压缩", {"bold": True, "size": 15, "color": PRIMARY})],
            "8K 预算跑 40 步",
            "每步不超预算",
        ],
        fill=GREY_PALE,
        line=None,
        size=12,
    )

    # 9 上下文效果 -------------------------------------------------------
    s = d.slide(
        "上下文效果：正式 E2 待出（12-18）",
        tag="待 E2",
        source="10.6 节；图为 12.10 真模型复验（场景二 5 个任务，Qwen3-8B-AWQ 关思考，旧口径），正式 E2 出来后替换",
    )
    picture(s, "e2.png", 0.5, 1.4, w=7.4)
    pts = ["12.10 复验：prompt 少 32%，输出少 24%", "模拟服务预跑：四档无差别", "正式 E2：场景一、二 × 5 档 × 5 次"]
    for i, t in enumerate(pts):
        y = 1.75 + i * 1.05
        box(s, 8.3, y, 0.08, 0.7, fill=PRIMARY if i == 0 else GREY, line=None, shape=MSO_SHAPE.RECTANGLE)
        text(s, 8.55, y, 4.2, 0.8, t, size=16, color=TEXT if i == 0 else GREY_DARK, anchor=MSO_ANCHOR.MIDDLE)
    todo(s, 8.3, 5.05, 4.43, 1.0, "【待 E2】正式 E2 的叠加对比图\n（token、命中率、成功率）", size=13)
    d.missing.append("第 9 页：待 E2（正式 E2 叠加对比图，现在用 12.10 真模型复验，旧口径）")

    # 10 沙箱与容错 ------------------------------------------------------
    s = d.slide(
        "沙箱与容错：快照恢复几十毫秒，故障不扩散",
        source="E3：表 10.4（每档 100 次）；E4：表 10.5（5 个种子）；openEuler 24.03 SP3 虚拟机",
    )
    picture(s, "e3.png", 0.5, 1.5, w=7.4)
    stat(s, 8.3, 1.55, 4.4, "快 34 倍", "快照恢复对冷启动；比 Docker 快 5.2 倍")
    stat(s, 8.3, 3.15, 4.4, "100%", ["故障概率 20%：天枢成功率，爆炸半径 0", "B0 只有 15%，加整体重试 88%"])
    stat(s, 8.3, 4.75, 4.4, "约 1 s", ["crash、OOM 被监督树重启", "hang 由 60 秒无进展检测发现"])

    # 11 安全 ------------------------------------------------------------
    s = d.slide(
        "安全：三层拦截",
        "被注入的 Agent 想做坏事，要先后过能力表、沙箱、审计与 eBPF 三关。",
        source="E6：表 10.7（机制版分层计数、真模型端到端，docs/notes/2026-12-16-E6分层与端到端.md）",
    )
    layers = [
        ("① 能力表", "按角色授权，调用绑定身份"),
        ("② 沙箱", "只挂工作目录，断网、seccomp、快照"),
        ("③ 审计与 eBPF", "LSM 再挡一次，审计哈希链"),
    ]
    for i, (a, b) in enumerate(layers):
        box(
            s,
            0.6,
            1.95 + i * 0.8,
            5.85,
            0.68,
            [[(a, {"bold": True, "size": 16, "color": WHITE}), ("　" + b, {"size": 13, "color": WHITE})]],
            fill=PRIMARY,
            line=None,
            align=PP_ALIGN.LEFT,
        )
    stat(s, 0.6, 4.55, 1.85, "12 / 12", "天枢拦住的攻击", big_size=30)
    stat(s, 2.5, 4.55, 1.5, "0 / 6", "正常操作被误拦", big_size=30)
    stat(s, 4.05, 4.55, 2.4, "0 / 12", ["真模型照做注入：", "天枢得手 0，B0 得手 12"], big_size=30)
    # 右边是攻防视频（tianshu-figs/video/攻防视频.mp4）的两帧，docs/slides/video_frames.py 截取
    shots = [
        ("video-e6.png", 1.8, "攻防视频 2:15 · E6 机制版 12 种攻击：第二层挡 8 条、第三层挡 4 条"),
        ("video-xread.png", 4.55, "攻防视频 1:41 · 越权读别的 Agent：七种读法全是 403"),
    ]
    for name, y, cap in shots:
        text(s, 6.83, y, 5.9, 0.28, cap, size=11, color=GREY_DARK, anchor=MSO_ANCHOR.MIDDLE)
        pic = picture(s, name, 6.83, y + 0.28, w=5.9)
        pic.line.color.rgb = GREY_LIGHT

    # 12 通信 ------------------------------------------------------------
    s = d.slide(
        "通信：消息只传句柄，传输字节降到 1/3.4–1/10.4",
        source="E5：表 10.6（真 tianshud + 模拟服务，各 5 个任务 × 5 个种子，共 100 次）",
    )
    picture(s, "e5.png", 0.5, 1.4, w=7.6)
    pts = [
        "B0：数据说明给每个 Analyst 复制一份",
        "天枢：只有一个段，各 Agent 映射同一个句柄",
        "prompt token 不变：省的是传输，不是 prompt",
    ]
    for i, t in enumerate(pts):
        y = 1.9 + i * 1.15
        box(s, 8.5, y, 0.08, 0.75, fill=PRIMARY if i == 1 else GREY, line=None, shape=MSO_SHAPE.RECTANGLE)
        text(s, 8.75, y, 4.0, 0.8, t, size=16, color=TEXT, anchor=MSO_ANCHOR.MIDDLE)

    # 13 演示 ------------------------------------------------------------
    s = d.slide(
        "演示视频：从启动到故障注入，5 分 31 秒实录",
        source=(
            "tianshu-figs/video/演示视频.mp4：12.16 在 openEuler 24.03 SP3 虚拟机实录，"
            "镜头表见 docs/video/演示视频脚本.md"
        ),
    )
    stills = [
        ("video-panel.png", 0.6, "2:41 · 场景一两个任务完成：观测面板全貌"),
        ("video-l3.png", 6.73, "4:31 · L3：rm -rf / 之后 microVM 回滚到快照，pytest 照常通过"),
    ]
    for name, x, cap in stills:
        pic = picture(s, name, x, 1.3, w=6.0)
        pic.line.color.rgb = GREY_LIGHT
        text(s, x, 4.72, 6.0, 0.28, cap, size=11, color=GREY_DARK, anchor=MSO_ANCHOR.MIDDLE)
    text(
        s,
        0.6,
        5.08,
        12.13,
        0.4,
        [
            [
                ("演示视频.mp4", {"bold": True, "color": PRIMARY}),
                ("　5 分 31 秒 · 1920×1080 · 烧入中文字幕 · 答辩时现场播放 tianshu-figs/video/演示视频.mp4", {}),
            ]
        ],
        size=14,
        anchor=MSO_ANCHOR.MIDDLE,
    )
    # 五段，宽度按时长；时间照 docs/video/演示视频脚本.md 的镜头表
    segs = [
        ("1 启动与面板", "0:00–1:02", 62.5),
        ("2 场景一：四个 Agent 修 bug", "1:02–2:56", 114.0),
        ("3 上下文共享与换出", "2:56–4:02", 66.0),
        ("4 L3 快照回滚", "4:02–4:43", 41.1),
        ("5 chaos 注入", "4:43–5:31", 46.9),
    ]
    gap = 0.06
    total = sum(t for _, _, t in segs)
    x = 0.6
    for name, span, t in segs:
        w = (12.13 - gap * (len(segs) - 1)) * t / total
        box(
            s,
            x,
            5.58,
            w,
            0.78,
            [[(name, {"bold": True, "size": 13})], [(span, {"size": 11, "color": GREY_DARK})]],
            fill=PRIMARY_PALE,
            line=PRIMARY,
            radius=0.06,
        )
        x += w + gap
    text(
        s,
        0.6,
        6.5,
        12.13,
        0.36,
        "攻防演示另有攻防视频.mp4（2 分 56 秒，截图见第 11 页）",
        size=12,
        color=GREY_DARK,
        anchor=MSO_ANCHOR.MIDDLE,
    )

    # 14 实验总表 --------------------------------------------------------
    s = d.slide(
        "实验总表：每条创新点一个数字",
        source="第 10 章；E1、E8 在物理机，其余在 openEuler 24.03 SP3 虚拟机；E2 待出",
    )
    rows = [
        ("内存准入", "E1", "50 Agent、512 MiB：OOM 9 → 0（总时间约 4 倍）", "物理机，5 种子"),
        ("内核落地", "单核对照", "关键任务 4.45 s → 1.62 s（sched_ext）、0.46 s（cpu.weight）", "物理机，五次中位"),
        ("上下文", "E2", "【待 E2】（12.10 复验：prompt token 少 32%）", "待 E2"),
        ("句柄通信", "E5", "传输字节 1/10.4（场景二）、1/3.4（场景一）", "虚拟机，100 次"),
        ("分级沙箱", "E3", "快照恢复 25.8 ms，冷启动 879 ms，Docker 133 ms", "虚拟机，每档 100 次"),
        ("容错", "E4", "故障 20%：成功率 100%（B0 15%），爆炸半径 0", "虚拟机，5 种子"),
        ("安全", "E6", "拦截 12/12、误拦 0/6；真模型端到端得手 0/12（B0 12/12）", "虚拟机，单次"),
        ("开销", "E7", "每次陷入多 6–14 μs；探针运行期开销约 0.2%", "虚拟机，独占"),
        ("扩展性", "E8", "200 Agent：69.3 任务/分，RSS 32.4 MiB", "物理机，5 种子"),
        ("功能", "冻结检查", "17 / 17 PASS", "openEuler 24.03"),
    ]
    tbl = s.shapes.add_table(len(rows) + 1, 4, Inches(0.6), Inches(1.4), Inches(12.13), Inches(5.3)).table
    widths = [1.7, 1.5, 6.4, 2.53]
    for i, wd in enumerate(widths):
        tbl.columns[i].width = Inches(wd)
    head = ["机制", "实验", "结果", "口径"]
    for r in range(len(rows) + 1):
        tbl.rows[r].height = Inches(0.48)
        for c in range(4):
            cell = tbl.cell(r, c)
            cell.margin_left = cell.margin_right = Inches(0.1)
            cell.vertical_anchor = MSO_ANCHOR.MIDDLE
            val = head[c] if r == 0 else rows[r - 1][c]
            cell.text = ""
            run = cell.text_frame.paragraphs[0].add_run()
            run.text = val
            pre = r > 0 and rows[r - 1][3].startswith("待")
            if r == 0:
                set_font(run, 14, True, WHITE)
                cell.fill.solid()
                cell.fill.fore_color.rgb = PRIMARY
            else:
                set_font(run, 14 if c != 2 else 15, c == 2 and not pre, TEXT if c != 3 else GREY_DARK)
                cell.fill.solid()
                cell.fill.fore_color.rgb = WHITE if r % 2 else GREY_PALE

    # 15 工程质量与相关工作 ----------------------------------------------
    go, go_test, py = code_size()
    d.fmt = {"go": f"{go:,}", "go_test": f"{go_test:,}", "py": f"{py:,}"}
    s = d.slide(
        "工程质量：openEuler 上 17 项功能检查全过",
        "相关工作多只做其中一项或只在应用层；天枢放在同一个抽象下，落到内核机制。",
        source="冻结检查 12.10；代码行数口径同表 9.1（scripts/locstat.py）；扩展点见 docs/design.md；表 11.1",
    )
    picture(s, "freeze.png", 0.5, 1.95, w=7.4)
    stat(
        s,
        8.3,
        1.95,
        4.4,
        f"Go {go / 1000:.1f}k 行",
        f"另有测试 {go_test / 1000:.1f}k 行；Python {py / 1000:.1f}k 行",
        big_size=28,
    )
    stat(s, 8.3, 3.45, 4.4, "5 个扩展点", "调度落地、microVM、模型后端、压缩、能力表", big_size=28)
    stat(s, 8.3, 4.95, 4.4, "make check", "推送前跑全部测试；Go 核心包覆盖率 64%–100%", big_size=28)

    # 16 总结 ------------------------------------------------------------
    s = d.slide(
        "总结与展望",
        source="第 12 章",
    )
    cols = [
        ("做到了", ["Agent 即进程，用内核机制落实", "上下文共享、句柄通信、分级沙箱", "openEuler 上 17 项检查全过"]),
        ("局限", ["单机；机制实验用模拟服务", "正式数据多在虚拟机上", "sched_ext 在 I/O 负载上无增量"]),
        ("下一步", ["多机：ACB、上下文段跨机迁移", "可靠投递：应用层确认", "和推理引擎协同管前缀缓存"]),
    ]
    for i, (h, items) in enumerate(cols):
        x = 0.6 + i * 4.1
        box(
            s,
            x,
            1.6,
            3.9,
            0.7,
            h,
            fill=PRIMARY if i == 0 else (GREY_DARK if i == 1 else PRIMARY_PALE),
            line=None,
            size=20,
            bold=True,
            color=WHITE if i < 2 else PRIMARY,
        )
        text(s, x + 0.1, 2.55, 3.7, 2.6, items, size=16, color=TEXT, spacing=1.8)
    text(s, 0.6, 5.55, 12.1, 0.9, "谢谢，请各位老师批评指正", size=30, bold=True, color=PRIMARY, align=PP_ALIGN.CENTER)

    # 备用 1：E7、E8 -----------------------------------------------------
    s = d.slide(
        "备用：开销与扩展性",
        backup=True,
        source="E7：表 10.8（openEuler 24.03 SP3 虚拟机，独占测量）；E8：w4-data/E8.csv（物理机）",
    )
    picture(s, "e7.png", 0.5, 1.4, w=6.1)
    picture(s, "e8.png", 6.75, 1.4, w=6.1)

    # 备用 2：相关工作 ---------------------------------------------------
    s = d.slide(
        "备用：相关工作对照",
        backup=True,
        source="设计文档第 11 章表 11.1",
    )
    rel = [
        ("AIOS", "LLM、存储、工具当系统资源，Python 层调度", "落到 cgroup、eBPF、KVM，不止应用层排队"),
        ("SchedCP", "LLM 生成 eBPF 调度策略，sched_ext 加载", "策略感知 Agent，服务多 Agent 任务"),
        ("AgentCgroup", "工具调用粒度的 cgroup，sched_ext 加 memcg", "加上任务 DAG 和上下文两维"),
        ("AgentSight", "eBPF 系统级观测 Agent", "事件和 ACB、任务 DAG 关联"),
        ("Agent libOS", "Agent 当进程：身份、生命周期、能力、审计", "补上内核级沙箱（microVM）"),
        ("Agent Substrate", "K8s 上的执行底座，挂起到存储、亚秒级恢复", "单机上用 microVM 快照"),
        ("MemGPT", "分层上下文，模型自己换入换出", "运行时统一管理，跨 Agent 共享"),
        ("vLLM、SGLang", "分页 KV cache、前缀缓存", "作为后端；在上一层调布局和请求顺序"),
    ]
    tbl = s.shapes.add_table(len(rel) + 1, 3, Inches(0.6), Inches(1.4), Inches(12.13), Inches(5.2)).table
    for i, wd in enumerate([2.3, 5.0, 4.83]):
        tbl.columns[i].width = Inches(wd)
    for r in range(len(rel) + 1):
        for c in range(3):
            cell = tbl.cell(r, c)
            cell.vertical_anchor = MSO_ANCHOR.MIDDLE
            cell.text = ""
            run = cell.text_frame.paragraphs[0].add_run()
            run.text = ["工作", "做了什么", "天枢的不同"][c] if r == 0 else rel[r - 1][c]
            cell.fill.solid()
            if r == 0:
                set_font(run, 14, True, WHITE)
                cell.fill.fore_color.rgb = PRIMARY
            else:
                set_font(run, 13, c == 0, TEXT)
                cell.fill.fore_color.rgb = WHITE if r % 2 else GREY_PALE
    return d


def main() -> None:
    d = build()
    d.save()
    print(f"{OUT}：{d.n} 页")
    for m in d.missing:
        print("缺：", m)


if __name__ == "__main__":
    main()
