#!/usr/bin/env python3
"""docs/paper/build.py：把 docs/design.md 列出的各章 Markdown 合成一份 PDF（天枢设计文档）。

用法（仓库根目录）：
    make paper                       # 给老师的版本，等价于 python3 docs/paper/build.py
    make paper COMMIT=1              # 内部版本：封面底下写“由仓库提交 … 生成”（--with-commit）
    python3 docs/paper/build.py --typ-only   # 只生成 docs/paper/build/body.typ，不调 typst
    python3 docs/paper/build.py --prune      # 顺便删掉 docs/paper/figs 里不再用到的 Mermaid 图

做法：按 docs/design.md 的章节表找每章的文件（表里没写链接的，按 docs/design-ch<n>-*.md 找；
都找不到就放一页占位），第 12 章之后按文件名接上附录 docs/design-app*.md，
用下面的小转换器把 Markdown 转成 Typst，再用 docs/paper/main.typ
（封面、目录、页眉页码、表格和代码样式）编译成 docs/paper/天枢设计文档.pdf。
不依赖 pandoc 和联网下载的 Typst 包，只要 python3 和 typst。

转换器只覆盖设计文档实际用到的 Markdown：标题、段落、有序/无序列表（可嵌套）、表格、
代码块、行内代码、粗体、斜体、链接、引用块、分隔线、TeX 数学（$…$、$$…$$）。
Mermaid 代码块：按源码加渲染配置的 SHA-256 前 12 位导出成 docs/paper/figs/mermaid-<哈希>.png（提交进 Git），
改了源码或配置哈希就变，会重新导出；图已经在的不用再导出，所以没装 mermaid-cli 的机器也能排版。
导出用 mermaid-cli（mmdc）加本机的 Chrome：按 $MMDC、PATH 里的 mmdc、~/tools/mmdc 的顺序找，
Chrome 按 $PUPPETEER_EXECUTABLE_PATH、/usr/bin/google-chrome 找。找不到又缺图时，排成占位框加源码。
流程图缩得太小时会换个方向再导一份，两份都留在 figs/ 里当缓存（没选上的那份下次不用再导）。
导出 PNG 而不是 SVG：mermaid 的 SVG 把文字放在 foreignObject 里，typst 显示不出来。
"""

import argparse
import datetime
import glob
import hashlib
import json
import os
import re
import shutil
import struct
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
DOCS = os.path.dirname(HERE)
ROOT = os.path.dirname(DOCS)

# ---------------------------------------------------------------- TeX 数学 → Typst 数学
TEX_SYMBOLS = {
    "alpha": "alpha",
    "beta": "beta",
    "gamma": "gamma",
    "delta": "delta",
    "epsilon": "epsilon",
    "lambda": "lambda",
    "mu": "mu",
    "sigma": "sigma",
    "tau": "tau",
    "theta": "theta",
    "pi": "pi",
    "rho": "rho",
    "omega": "omega",
    "Delta": "Delta",
    "Sigma": "Sigma",
    "le": "<=",
    "leq": "<=",
    "ge": ">=",
    "geq": ">=",
    "ne": "!=",
    "neq": "!=",
    "times": "times",
    "cdot": "dot.op",
    "approx": "approx",
    "in": "in",
    "notin": "in.not",
    "leftarrow": "<-",
    "rightarrow": "->",
    "to": "->",
    "Leftarrow": "<=",
    "Rightarrow": "=>",
    "infty": "infinity",
    "sum": "sum",
    "prod": "product",
    "max": "max",
    "min": "min",
    "log": "log",
    "ln": "ln",
    "exp": "exp",
    "lim": "lim",
    "ldots": "...",
    "cdots": "dots.c",
    "quad": "quad",
    "qquad": "wide",
    ",": "thin",
    ";": "med",
    "!": "",
    " ": "space",
    "%": "%",
    "{": "{",
    "}": "}",
    "_": "\\_",
    "lfloor": "floor.l",
    "rfloor": "floor.r",
    "lceil": "ceil.l",
    "rceil": "ceil.r",
    "mid": "|",
    "pm": "plus.minus",
}
TEX_FUNCS1 = {
    "hat": "hat",
    "bar": "overline",
    "overline": "overline",
    "tilde": "tilde",
    "vec": "arrow",
    "sqrt": "sqrt",
    "boldsymbol": "bold",
    "mathbf": "bold",
    "mathit": "italic",
    "mathcal": "cal",
}


def _tex_group(s, i):
    """从 s[i] 读一个参数：{…} 或单个字符/命令。返回（内容，下一个位置）。"""
    while i < len(s) and s[i] == " ":
        i += 1
    if i >= len(s):
        return "", i
    if s[i] == "{":
        depth, j = 0, i
        while j < len(s):
            if s[j] == "{":
                depth += 1
            elif s[j] == "}":
                depth -= 1
                if depth == 0:
                    return s[i + 1 : j], j + 1
            j += 1
        return s[i + 1 :], len(s)
    if s[i] == "\\":
        m = re.match(r"\\([A-Za-z]+|.)", s[i:])
        return m.group(0), i + len(m.group(0))
    return s[i], i + 1


def tex2typ(s):
    out, i = [], 0
    while i < len(s):
        c = s[i]
        if c == "\\":
            m = re.match(r"\\([A-Za-z]+|.)", s[i:])
            name = m.group(1)
            i += len(m.group(0))
            if name in ("mathrm", "text", "operatorname", "textrm"):
                arg, i = _tex_group(s, i)
                out.append(' "{}"'.format(arg.replace('"', '\\"')))  # 引号里的文字在 Typst 数学里就是正体
            elif name in TEX_FUNCS1:
                arg, i = _tex_group(s, i)
                out.append(f" {TEX_FUNCS1[name]}({tex2typ(arg)}) ")
            elif name == "frac":
                a, i = _tex_group(s, i)
                b, i = _tex_group(s, i)
                out.append(f" frac({tex2typ(a)}, {tex2typ(b)}) ")
            elif name in ("left", "right"):
                pass
            elif name in TEX_SYMBOLS:
                out.append(f" {TEX_SYMBOLS[name]} ")
            else:
                out.append(f' "\\\\{name}" ')  # 不认识的命令原样显示出来，方便发现
        elif c in "_^":
            arg, i = _tex_group(s, i + 1)
            out.append(f"{c}({tex2typ(arg)})")
        elif c == "{":
            arg, i = _tex_group(s, i)
            out.append(f"({tex2typ(arg)})")
        elif c.isalpha():
            m = re.match(r"[A-Za-z]+", s[i:])
            w = m.group(0)
            i += len(w)
            # TeX 里相邻字母是各自的变量；Typst 里会当成一个标识符，所以拆开
            out.append(" " + " ".join(w) + " ")
        elif c == "%":
            out.append("%")
            i += 1
        elif c in '"#$':
            out.append("\\" + c)
            i += 1
        else:
            out.append(c)
            i += 1
    t = re.sub(r" +", " ", "".join(out)).strip()
    t = re.sub(r"\s+([_^])", r"\1", t)  # 上下标紧贴前面的元素
    t = re.sub(r'"\s+\(', '"(', t)
    return t


# ---------------------------------------------------------------- 行内元素
ESC = set("\\*_`$#<>@[]~/=+-\"'")


def esc(text):
    return "".join("\\" + ch if ch in ESC else ch for ch in text)


def tstr(s):
    return '"' + s.replace("\\", "\\\\").replace('"', '\\"') + '"'


INLINE = re.compile(
    r"(?P<code>`+)(?P<codebody>.+?)(?P=code)"
    r"|!\[(?P<ialt>[^\]]*)\]\((?P<isrc>[^)\s]+)\)"
    r"|\$(?P<math>[^$\s][^$]*?)\$"
    r"|\[(?P<ltext>[^\]]+)\]\((?P<lurl>[^)\s]+)\)"
    r"|\*\*(?P<bold>.+?)\*\*"
    r"|(?<![\w*])\*(?P<em>[^*\s][^*]*?)\*(?!\w)"
    r"|<br\s*/?>"
)


CUR_DIR = DOCS  # 正在转换的 Markdown 所在目录，图片的相对路径按它算


def image(src, alt):
    """图片排成带图题的 figure；路径换成相对仓库根目录的绝对路径（typst --root 是仓库根目录）。"""
    if re.match(r"https?://", src):
        return f"【图：{esc(alt)}（外部图片 {esc(src)}，PDF 里不显示）】"
    path = os.path.normpath(os.path.join(CUR_DIR, src))
    if not os.path.exists(path):
        return f"【缺图：{esc(os.path.relpath(path, ROOT))}】"
    rel = "/" + os.path.relpath(path, ROOT).replace(os.sep, "/")
    # 不用 figure 的自动图题：文档自己在图下面写“图 8.2 …”，alt 只作替代文字
    img = f"image({tstr(rel)}, width: 92%, alt: {tstr(alt)})"
    return f"#figimg({img})"


def inline(s):
    out, pos = [], 0
    for m in INLINE.finditer(s):
        out.append(esc(s[pos : m.start()]))
        if m.group("code"):
            body = m.group("codebody")
            if len(m.group("code")) == 1 or True:
                body = body.strip() if body.startswith(" ") and body.endswith(" ") else body
            out.append("#raw({})".format(tstr(body.replace("\\|", "|"))))
        elif m.group("isrc") is not None:
            out.append(image(m.group("isrc"), m.group("ialt")))
        elif m.group("math") is not None:
            out.append("${}$".format(tex2typ(m.group("math"))))
        elif m.group("ltext") is not None:
            url, txt = m.group("lurl"), inline(m.group("ltext"))
            if re.match(r"https?://", url):
                out.append(f"#link({tstr(url)})[{txt}]")
            else:
                out.append(txt)  # 仓库内的相对链接在 PDF 里没有意义，只留文字
        elif m.group("bold") is not None:
            out.append("#strong[{}]".format(inline(m.group("bold"))))
        elif m.group("em") is not None:
            out.append("#emph[{}]".format(inline(m.group("em"))))
        else:
            out.append("#linebreak()")
        pos = m.end()
    out.append(esc(s[pos:]))
    return "".join(out)


# ---------------------------------------------------------------- 块级元素
def split_row(line):
    line = line.strip()
    if line.startswith("|"):
        line = line[1:]
    if line.endswith("|") and not line.endswith("\\|"):
        line = line[:-1]
    cells, cur, in_code = [], "", False
    i = 0
    while i < len(line):
        ch = line[i]
        if ch == "\\" and i + 1 < len(line) and line[i + 1] == "|":
            cur += "\\|"
            i += 2
            continue
        if ch == "`":
            in_code = not in_code
        if ch == "|" and not in_code:
            cells.append(cur.strip())
            cur = ""
        else:
            cur += ch
        i += 1
    cells.append(cur.strip())
    return [c.replace("\\|", "|") if "`" not in c else c for c in cells]


def disp_width(s):
    s = re.sub(r"\]\([^)]*\)", "]", s)
    s = re.sub(r"[`*]", "", s)
    return sum(2 if ord(ch) > 0x2E7F else 1 for ch in s)


def table(lines, caption):
    rows = [split_row(ln) for ln in lines if not re.match(r"^\s*\|?\s*:?-{2,}", ln)]
    ncol = max(len(r) for r in rows)
    rows = [r + [""] * (ncol - len(r)) for r in rows]
    widths = []
    for j in range(ncol):
        w = max(disp_width(r[j]) for r in rows)
        widths.append(min(max(w, 6), 60))
    # 窄列（编号、章号、结果这类）按内容自适应，宽列按最长内容分配剩余宽度
    total = sum(w for w in widths if w > 16) or 1
    cols = ", ".join("auto" if w <= 16 else "%.2ffr" % (w / total * 10) for w in widths)

    def cell(c):
        return f"[{inline(c)}]"

    head = ", ".join(cell(c) for c in rows[0])
    body = ",\n  ".join(", ".join(cell(c) for c in r) for r in rows[1:])
    cap = f"caption: [{inline(caption)}], " if caption else ""
    return f"#tbl({cap}columns: ({cols},),\n  header: ({head}),\n  {body},\n)\n"


LIST_RE = re.compile(r"^(\s*)([-*+]|\d+[.)])\s+(.*)$")


def convert_list(lines):
    items = []  # (level, marker, text)
    base = None
    indents = []
    for ln in lines:
        m = LIST_RE.match(ln)
        if m:
            ind = len(m.group(1).replace("\t", "    "))
            if base is None:
                base = ind
            while indents and ind < indents[-1]:
                indents.pop()
            if not indents or ind > indents[-1]:
                indents.append(ind)
            level = len(indents) - 1
            mk = m.group(2)
            items.append([level, "-" if mk in "-*+" else mk.rstrip(".)") + ".", m.group(3)])
        elif items:
            items[-1][2] += ln.strip() if re.match(r"[\u2E80-\uFFFF]", ln.strip()[:1] or "a") else " " + ln.strip()
    return "".join("{}{} {}\n".format("  " * lv, mk, inline(t)) for lv, mk, t in items) + "\n"


FIGS = os.path.join(HERE, "figs")
MERMAID_SCALE = 3  # 导出 3 倍像素，打印清楚
MERMAID_CONFIG = {
    "theme": "neutral",
    "themeVariables": {"fontFamily": "Source Han Sans SC, Noto Sans CJK SC, sans-serif", "fontSize": "15px"},
    # 按自然尺寸画，不要被 mmdc 的 800 像素页面压窄；缩放统一由 mermaid() 按版心算
    "flowchart": {"useMaxWidth": False},
    "sequence": {"useMaxWidth": False, "wrap": True, "width": 130, "actorMargin": 30},  # 长消息换行，图不被撑宽
    "state": {"useMaxWidth": False},
}
USED_FIGS = set()
_mmdc_missing_warned = False


def find_mmdc():
    for c in (os.environ.get("MMDC"), shutil.which("mmdc"), os.path.expanduser("~/tools/mmdc/node_modules/.bin/mmdc")):
        if c and os.access(c, os.X_OK):
            return c
    return None


def export_mermaid(src, out):
    """用 mmdc 把一段 Mermaid 导出成 PNG。成功返回 True。"""
    global _mmdc_missing_warned
    mmdc = find_mmdc()
    if not mmdc:
        if not _mmdc_missing_warned:
            print("没找到 mermaid-cli（mmdc），缺的 Mermaid 图排成占位框", file=sys.stderr)
            _mmdc_missing_warned = True
        return False
    chrome = os.environ.get("PUPPETEER_EXECUTABLE_PATH") or "/usr/bin/google-chrome"
    with tempfile.TemporaryDirectory() as d:
        mmd, cfg, pp = (os.path.join(d, n) for n in ("in.mmd", "config.json", "puppeteer.json"))
        with open(mmd, "w", encoding="utf-8") as fp:
            fp.write(src)
        with open(cfg, "w", encoding="utf-8") as fp:
            json.dump(MERMAID_CONFIG, fp)
        with open(pp, "w", encoding="utf-8") as fp:
            json.dump({"executablePath": chrome, "args": ["--no-sandbox", "--disable-gpu"]}, fp)
        cmd = [
            mmdc,
            "-q",
            "-i",
            mmd,
            "-o",
            out,
            "-s",
            str(MERMAID_SCALE),
            "-b",
            "white",
            "-c",
            cfg,
            "-p",
            pp,
        ]
        r = subprocess.run(cmd, capture_output=True, text=True)
    if r.returncode != 0 or not os.path.exists(out):
        print("导出 Mermaid 图失败：", r.stderr.strip()[-500:], file=sys.stderr)
        return False
    print("导出了", os.path.relpath(out, ROOT))
    return True


def png_size(path):
    with open(path, "rb") as fp:
        head = fp.read(24)
    return struct.unpack(">II", head[16:24])


def _mermaid_png(src):
    """按源码哈希找（或导出）PNG，返回（路径, 缩放比例, 宽 pt）；导不出来返回 None。"""
    # 哈希算源码加渲染配置：改了源码或配置都会重新导出
    key = src + json.dumps(MERMAID_CONFIG, sort_keys=True)
    name = "mermaid-{}.png".format(hashlib.sha256(key.encode("utf-8")).hexdigest()[:12])
    path = os.path.join(FIGS, name)
    USED_FIGS.add(name)
    if not os.path.exists(path):
        os.makedirs(FIGS, exist_ok=True)
        if not export_mermaid(src, path):
            return None
    w, h = png_size(path)
    wpt, hpt = w / MERMAID_SCALE * 0.75, h / MERMAID_SCALE * 0.75  # 1 CSS 像素 = 0.75 pt
    k = min(1.0, 450 / wpt, 600 / hpt)  # 版心约 160 mm 宽；太高的图也压一压，留出图题
    return path, k, wpt


def mermaid(src):
    """Mermaid 代码块换成导出的图；缩到版心以内，小图不放大。
    流程图缩得太小（不到 0.65 倍）时，换个方向（LR 和 TB 互换）再导出一份，哪个字大用哪个。"""
    best = _mermaid_png(src)
    if best is None:
        return f"#mermaid-box({tstr(src)})\n"
    m = re.match(r"\s*(flowchart|graph)\s+(LR|TB|TD)\b", src)
    if best[1] < 0.65 and m:
        flip = "TB" if m.group(2) == "LR" else "LR"
        alt = _mermaid_png(src[: m.start(2)] + flip + src[m.end(2) :])
        if alt and alt[1] > best[1]:
            best = alt
    path, k, wpt = best
    rel = "/" + os.path.relpath(path, ROOT).replace(os.sep, "/")
    img = f"image({tstr(rel)}, width: {wpt * k:.0f}pt)"
    return f"#figimg({img})\n"


def convert(md):
    lines = md.replace("\r\n", "\n").split("\n")
    out, i = [], 0
    pending_caption = None
    while i < len(lines):
        line = lines[i]
        s = line.strip()
        if not s:
            i += 1
            continue
        m = re.match(r"^(\s*)(`{3,}|~{3,})\s*([\w+-]*)", line)
        if m:
            fence, lang, ind = m.group(2), m.group(3), len(m.group(1))
            body = []
            i += 1
            while i < len(lines) and not lines[i].strip().startswith(fence):
                body.append(lines[i][ind:] if lines[i][:ind].strip() == "" else lines[i])
                i += 1
            i += 1
            src = "\n".join(body)
            if lang == "mermaid":
                out.append(mermaid(src))
            else:
                out.append("#raw(block: true, {}{})\n".format(f"lang: {tstr(lang)}, " if lang else "", tstr(src)))
            continue
        m = re.match(r"^(#{1,6})\s+(.*?)\s*#*$", s)
        if m:
            out.append("{} {}\n".format("=" * len(m.group(1)), inline(m.group(2))))
            i += 1
            continue
        if re.match(r"^(-{3,}|\*{3,}|_{3,})$", s):
            out.append("#line(length: 100%, stroke: 0.4pt + luma(200))\n")
            i += 1
            continue
        if s.startswith(">"):
            block = []
            while i < len(lines) and lines[i].strip().startswith(">"):
                block.append(re.sub(r"^\s*>\s?", "", lines[i]))
                i += 1
            out.append("#note-box[\n{}]\n".format(convert("\n".join(block))))
            continue
        if s.startswith("|") and i + 1 < len(lines) and re.match(r"^\s*\|?\s*:?-{2,}", lines[i + 1]):
            block = []
            while i < len(lines) and lines[i].strip().startswith("|"):
                block.append(lines[i])
                i += 1
            out.append(table(block, pending_caption))
            pending_caption = None
            continue
        if LIST_RE.match(line):
            block = []
            while (
                i < len(lines)
                and lines[i].strip()
                and (LIST_RE.match(lines[i]) or lines[i].startswith(" "))
                and not re.match(r"^\s*(`{3,}|~{3,})", lines[i])
            ):
                block.append(lines[i])
                i += 1
            out.append(convert_list(block))
            continue
        if s.startswith("$$"):
            buf = s[2:]
            while not buf.rstrip().endswith("$$") and i + 1 < len(lines):
                i += 1
                buf += " " + lines[i].strip()
            i += 1
            out.append(f"$ {tex2typ(buf.rstrip()[:-2])} $\n")
            continue
        # 普通段落：连续的非空、非块级行
        para = [s]
        i += 1
        while (
            i < len(lines)
            and lines[i].strip()
            and not re.match(r"^\s*(#{1,6}\s|>|\||`{3}|~{3}|\$\$)", lines[i])
            and not LIST_RE.match(lines[i])
        ):
            nxt = lines[i].strip()
            para.append(nxt)
            i += 1
        text = para[0]
        for p in para[1:]:
            text += ("" if re.match(r"[\u2E80-\uFFFF]", p[:1]) and re.search(r"[\u2E80-\uFFFF]$", text) else " ") + p
        # “表 6.1 标题”紧挨着表格时当表题
        j = i
        while j < len(lines) and not lines[j].strip():
            j += 1
        # 有的章把表题写成粗体（**表 10.4 …**），去掉外层的 ** 再认
        cap = re.sub(r"^\*\*(.+)\*\*$", r"\1", text)
        if re.match(r"^表\s*\d+(\.\d+)*\s", cap) and j < len(lines) and lines[j].strip().startswith("|"):
            pending_caption = cap
            continue
        out.append(inline(text) + "\n")
    return "\n".join(float_figures(out))


def float_figures(out):
    """图片后面紧跟“图 x.y …”的图注段落时，把图和图注打成一个浮动体（#fig），
    图放不下时正文接着排、图挪到本页顶部或底部、或下一页，不再在页面里留大块空白。"""
    res, i = [], 0
    while i < len(out):
        cur = out[i].strip()
        nxt = out[i + 1].strip() if i + 1 < len(out) else ""
        if cur.startswith("#figimg(") and cur.endswith(")") and re.match(r"^#strong\[图\s*\d", nxt):
            res.append(f"#fig({cur[len('#figimg(') : -1]})[{nxt}]\n")
            i += 2
            continue
        res.append(out[i])
        i += 1
    return res


# ---------------------------------------------------------------- 章节表
def chapters():
    """读 docs/design.md 的章节表：[(章号, 标题, 内容要点, 执笔, 文件或 None)]。"""
    res = []
    for line in open(os.path.join(DOCS, "design.md"), encoding="utf-8"):
        m = re.match(r"^\|\s*(\d+)\s+([^|]+?)\s*\|\s*([^|]+?)\s*\|\s*([^|]+?)\s*\|\s*([^|]+?)\s*\|", line)
        if not m:
            continue
        n, title, desc, _score, owner = m.groups()
        link = re.search(r"\]\((design-ch[^)]+\.md)\)", desc)
        f = os.path.join(DOCS, link.group(1)) if link else None
        if not f or not os.path.exists(f):
            cand = sorted(glob.glob(os.path.join(DOCS, f"design-ch{n}-*.md")))
            f = cand[0] if cand else None
        desc = re.sub(r"（初稿：.*?）", "", desc)
        desc = re.sub(r"[，,]\s*$", "", desc)
        res.append((int(n), title, desc, owner, f))
    return res


def placeholder(n, title, desc, owner):
    return f"= 第 {n} 章 {esc(title)}\n\n#placeholder(owner: [{esc(owner)}], points: [{inline(desc)}])\n"


def git(*args):
    try:
        return subprocess.run(["git", "-C", ROOT, *args], capture_output=True, text=True, check=True).stdout.strip()
    except (subprocess.CalledProcessError, FileNotFoundError):
        return ""


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--typ-only", action="store_true", help="只生成 Typst 源文件")
    ap.add_argument("--out", default=os.path.join(HERE, "天枢设计文档.pdf"))
    ap.add_argument("--version", default="v0.9 初稿")
    ap.add_argument("--with-commit", action="store_true", help="封面底下写生成时的提交号（内部版本；给老师的版本不写）")
    ap.add_argument("--prune", action="store_true", help="删掉 docs/paper/figs 里不再用到的 Mermaid 图")
    args = ap.parse_args()

    build = os.path.join(HERE, "build")
    os.makedirs(build, exist_ok=True)
    parts, have, missing = [], [], []
    for n, title, desc, owner, f in chapters():
        if f:
            global CUR_DIR
            CUR_DIR = os.path.dirname(f)
            parts.append("// ---- {}\n{}".format(os.path.relpath(f, ROOT), convert(open(f, encoding="utf-8").read())))
            have.append(n)
        else:
            parts.append(placeholder(n, title, desc, owner))
            missing.append(n)
    # 附录：docs/design-app<字母>-*.md，按文件名排在第 12 章之后；文件里自己写「# 附录 A …」
    apps = sorted(glob.glob(os.path.join(DOCS, "design-app*.md")))
    for f in apps:
        CUR_DIR = os.path.dirname(f)
        parts.append("// ---- {}\n{}".format(os.path.relpath(f, ROOT), convert(open(f, encoding="utf-8").read())))
    with open(os.path.join(build, "body.typ"), "w", encoding="utf-8") as fp:
        fp.write('// 由 docs/paper/build.py 生成，不要手改\n#import "../main.typ": *\n\n' + "\n".join(parts))
    print("章节：已有 {}；占位 {}；附录 {}".format(have, missing or "无", [os.path.basename(f) for f in apps] or "无"))
    stale = sorted(set(os.path.basename(f) for f in glob.glob(os.path.join(FIGS, "mermaid-*.png"))) - USED_FIGS)
    for f in stale:
        if args.prune:
            os.remove(os.path.join(FIGS, f))
    if stale:
        print(("删掉了" if args.prune else "不再用到的 Mermaid 图（--prune 删掉）："), " ".join(stale))
    if args.typ_only:
        return 0
    typst = shutil.which("typst") or "/usr/local/bin/typst"
    commit = ""
    if args.with_commit:
        commit = git("rev-parse", "--short", "HEAD")
        if git("status", "--porcelain", "--", "docs"):
            commit += "（docs 有未提交改动）"
    today = datetime.date.today()
    cmd = [
        typst,
        "compile",
        "--root",
        ROOT,
        "--input",
        "commit=" + commit,
        "--input",
        "version=" + args.version,
        "--input",
        f"date={today.year} 年 {today.month} 月 {today.day} 日",
        os.path.join(HERE, "paper.typ"),
        args.out,
    ]
    r = subprocess.run(cmd)
    if r.returncode == 0:
        print("已生成", os.path.relpath(args.out, ROOT))
    return r.returncode


if __name__ == "__main__":
    sys.exit(main())
