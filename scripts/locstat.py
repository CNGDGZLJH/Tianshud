#!/usr/bin/env python3
"""统计仓库代码规模：只算 git ls-files 里的文件；空行、整行注释不计；第三方代码单列。"""

import collections
import subprocess

files = subprocess.run(
    ["git", "-c", "core.quotepath=off", "ls-files"], capture_output=True, text=True, check=True
).stdout.splitlines()
LANG = {
    ".go": "Go",
    ".py": "Python",
    ".c": "C",
    ".h": "C",
    ".sh": "Shell",
    ".js": "JavaScript",
    ".html": "HTML/CSS",
    ".css": "HTML/CSS",
    ".yaml": "YAML",
    ".yml": "YAML",
    ".md": "Markdown",
}
CMT = {
    "Go": ("//",),
    "C": ("//", "/*", "*", "*/"),
    "JavaScript": ("//", "/*", "*", "*/"),
    "Python": ("#",),
    "Shell": ("#",),
    "YAML": ("#",),
}


def lang_of(f):
    if f == "Makefile":
        return "Make"
    if f.startswith("scripts/hooks/"):
        return "Shell"
    for ext, lang in LANG.items():
        if f.endswith(ext):
            return lang
    return None


def is_test(f, lang):
    if lang == "Go":
        return f.endswith("_test.go")
    if lang == "Python":
        return "/tests/" in f or f.split("/")[-1].startswith("test_")
    return False


def module(f):
    p = f.split("/")
    if p[0] in ("internal", "cmd", "guest") and len(p) > 2:
        return "/".join(p[:2])
    if p[0] == "scenarios" and len(p) > 2:
        return "/".join(p[:2])
    return p[0] if len(p) > 1 else "（根目录）"


def count(f, lang):
    code = 0
    try:
        lines = open(f, encoding="utf-8", errors="replace").read().splitlines()
    except (IsADirectoryError, FileNotFoundError):
        return 0
    in_doc = False
    for s in (x.strip() for x in lines):
        if not s:
            continue
        if lang == "Python" and (s.startswith('"""') or s.startswith("'''")):
            q = s[:3]
            if not (len(s) > 3 and s.endswith(q)):
                in_doc = not in_doc
            continue
        if in_doc:
            if s.endswith('"""') or s.endswith("'''"):
                in_doc = False
            continue
        if lang in CMT and s.startswith(CMT[lang]):
            continue
        code += 1
    return code


by_lang = collections.defaultdict(lambda: [0, 0, 0])  # 文件数, 代码行(非测试), 测试行
by_mod = collections.defaultdict(lambda: [0, 0])
third = collections.Counter()
for f in files:
    lang = lang_of(f)
    if not lang:
        continue
    n = count(f, lang)
    if f.startswith("scenarios/swe/repos/"):
        third[lang] += n
        continue
    t = is_test(f, lang)
    by_lang[lang][0] += 1
    by_lang[lang][2 if t else 1] += n
    if lang in ("Go", "Python", "C", "Shell", "JavaScript", "HTML/CSS", "Make"):
        by_mod[module(f)][1 if t else 0] += n
print("== 按语言（文件数、非测试代码行、测试代码行）")
for lang, (nf, c, t) in sorted(by_lang.items(), key=lambda x: -(x[1][1] + x[1][2])):
    print(f"{lang}\t{nf}\t{c}\t{t}")
print("== 按模块（非测试、测试；只算程序代码）")
for m, (c, t) in sorted(by_mod.items(), key=lambda x: -(x[1][0] + x[1][1])):
    print(f"{m}\t{c}\t{t}")
print("== 第三方（scenarios/swe/repos，不计入上面）", dict(third))
