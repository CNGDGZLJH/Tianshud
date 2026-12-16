"""bench/e4_table.py：把 E4 的 runs.csv（可以给几份，比如修复前、修复后）汇总成报告里的表（Markdown）。

每个配置（档 × 场景 × 故障概率）一行：5 个种子的成功率均值和标准差、注入（触发）的故障数、恢复、
恢复时间、爆炸半径、受阻、连带、超时、makespan。列的定义见 bench/e4.py、bench/e4_swe.py 的文件头。
用法：python3 bench/e4_table.py runs.csv [runs-fix.csv ...]
负责人：安南。
"""

from __future__ import annotations

import csv
import statistics
import sys
from pathlib import Path

ARM = {"fix": "天枢（修复后）", "tianshu": "天枢", "b0r": "B0+重试", "b0": "B0"}


def num(v):
    try:
        return float(v)
    except (TypeError, ValueError):
        return None


def split(cfg: str) -> tuple[str, str, str]:
    arm, scen, p = cfg.split("-")
    return arm, scen, p


def fmt_pct(xs):
    if not xs:
        return ""
    m = statistics.fmean(xs)
    sd = statistics.stdev(xs) if len(xs) > 1 else 0.0
    return f"{100 * m:.1f}% ± {100 * sd:.1f}"


def total(rows, col):
    return int(sum(num(r.get(col)) or 0 for r in rows))


def table(rows: list[dict]) -> str:
    groups: dict[str, list[dict]] = {}
    for r in rows:
        if r.get("status", "ok") != "ok":
            continue
        groups.setdefault(r["config"], []).append(r)
    order = {"synth": 0, "swe": 1}
    arms = list(ARM)

    def key(cfg):
        arm, scen, p = split(cfg)
        return (order[scen], int(p[1:]), arms.index(arm))

    out = []
    for scen in ("synth", "swe"):
        cfgs = sorted((c for c in groups if split(c)[1] == scen), key=key)
        if not cfgs:
            continue
        unit = "节点" if scen == "synth" else "任务"
        out.append(
            f"\n**{'场景三（30 个 Agent 的合成 DAG）' if scen == 'synth' else '场景一（20 个修 bug 任务一起跑）'}**\n"
        )
        if scen == "synth":
            cols = ["故障（注入）", "故障节点完成", "恢复时间 均值/最大（秒）", "爆炸半径", "受阻", "连带"]
            cols += ["重启/重试", "超时的运行", "makespan（秒）"]
        else:
            cols = ["故障（计划/触发）", "有故障的任务里通过的", "恢复时间 均值/最大（秒）", "爆炸半径", "走完流程"]
            cols += ["连带", "重启/重试", "超时的任务", "makespan（秒）"]
        head = "| " + " | ".join(["故障概率", "档", "成功率", *cols]) + " |"
        out += [head, "|" + "---|" * (head.count("|") - 1)]
        for c in cfgs:
            rs = groups[c]
            arm, _, p = split(c)
            sr = [num(r.get("success_rate")) for r in rs if num(r.get("success_rate")) is not None]
            rec_mean = [num(r.get("recovery_s_mean")) for r in rs if num(r.get("recovery_s_mean")) is not None]
            rec_max = [num(r.get("recovery_s_max")) for r in rs if num(r.get("recovery_s_max")) is not None]
            rec = f"{statistics.fmean(rec_mean):.2f} / {max(rec_max):.2f}" if rec_mean else "—"
            mk = statistics.fmean(num(r["makespan_s"]) for r in rs)
            n = len(rs)
            if scen == "synth":
                faults = total(rs, "faults")
                cells = [
                    f"{fmt_pct(sr)}",
                    f"{faults}",
                    f"{total(rs, 'recovered')}/{faults}",
                    rec,
                    f"{total(rs, 'blast_radius')}",
                    f"{total(rs, 'blocked')}",
                    f"{total(rs, 'collateral')}",
                    f"{total(rs, 'restarts')}",
                    f"{sum(1 for r in rs if (num(r.get('n_timeout')) or 0) > 0)}/{n}",
                    f"{mk:.1f}",
                ]
            else:
                ft = total(rs, "faulted_tasks")
                cells = [
                    f"{fmt_pct(sr)}",
                    f"{total(rs, 'faults')}/{total(rs, 'fired')}",
                    f"{total(rs, 'recovered')}/{ft}",
                    rec,
                    f"{total(rs, 'blast_radius')}",
                    f"{total(rs, 'completed')}/{total(rs, 'n_tasks')}",
                    f"{total(rs, 'collateral')}",
                    f"{total(rs, 'restarts')}",
                    f"{total(rs, 'n_timeout')}",
                    f"{mk:.1f}",
                ]
            out.append(f"| {p[1:]}% | {ARM[arm]} | " + " | ".join(cells) + " |")
        out.append(f"\n（{unit}数是 5 个种子的合计；成功率是 5 个种子的均值 ± 标准差。）")
    return "\n".join(out)


def main(argv=None) -> int:
    rows = []
    for p in argv if argv is not None else sys.argv[1:]:
        with Path(p).open(encoding="utf-8") as fh:
            rows += list(csv.DictReader(fh))
    print(table(rows))
    return 0


if __name__ == "__main__":
    sys.exit(main())
