// docs/paper/paper.typ：入口。make paper 先由 build.py 生成 build/body.typ，再编译这个文件。
#import "main.typ": *

#let meta = (
  title: "天枢 TianShu",
  subtitle: "面向多智能体的 OS 级 Agent Runtime",
  doc: "设计文档",
  version: sys.inputs.at("version", default: "v0.9 初稿"),
  contest: "2026 全国大学生计算机系统能力大赛 · 操作系统设计赛（功能挑战赛道）",
  team: "三人行必有死锁",
  members: "安南　刘金河　王浩",
  advisor: "陈鹏飞",
  date: sys.inputs.at("date", default: ""),
  commit: sys.inputs.at("commit", default: ""),
)

#show: template.with(meta)
#include "build/body.typ"
