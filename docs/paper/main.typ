// docs/paper/main.typ：天枢设计文档的 Typst 模板（样式和几个排版函数）。
// paper.typ 套用 template()，再 include 由 build.py 从 Markdown 生成的 build/body.typ。

#let serif = ("Libertinus Serif", "Source Han Serif SC", "Noto Serif CJK SC")
#let sans = ("Source Han Sans SC", "Noto Sans CJK SC")
#let mono = ("DejaVu Sans Mono", "Source Han Sans SC")
#let accent = rgb("#2b5d8c")
#let rule = luma(200)

// ---------------------------------------------------------------- 排版函数（body.typ 里调用）

// 表格：三线表风格，表头浅灰底；caption 是“表 6.1 …”这一行。
#let tbl(caption: none, columns: auto, header: (), ..rows) = {
  let body = rows.pos().flatten()
  let t = {
    set text(size: 8.8pt)
    set par(justify: false, first-line-indent: 0pt, leading: 0.55em)
    show raw: set text(size: 0.95em)
    table(
      columns: columns,
      stroke: none,
      inset: (x: 5pt, y: 4.2pt),
      align: left + top,
      fill: (_, y) => if y == 0 { luma(236) } else if calc.even(y) { luma(249) },
      table.hline(stroke: 0.9pt),
      table.header(..header.map(c => text(font: sans, weight: "medium", c))),
      table.hline(stroke: 0.5pt),
      ..body,
      table.hline(stroke: 0.9pt),
    )
  }
  if caption != none {
    block(sticky: true, above: 1.2em, below: 0.5em, width: 100%,
      align(center, text(font: sans, size: 9.5pt, weight: "medium", caption)))
  }
  block(above: if caption != none { 0.4em } else { 1em }, below: 1.1em, align(center, t))
}

// 图：不带图注的图跟着正文排；带图注的（转换器打包成 #fig）做成浮动体，
// 当前页放不下就让正文先排、图挪到页顶或页底，图注和图始终在一起。
#let figimg(img) = block(width: 100%, above: 1em, below: 0.6em, align(center, img))
#let fig(img, caption) = place(auto, float: true, clearance: 1.4em, block(width: 100%, {
  align(center, img)
  v(0.5em)
  set par(first-line-indent: 0pt, justify: true)
  set text(size: 9.5pt)
  align(left, caption)  // place 会把居中对齐传下来，图注两端对齐的最后一行会被居中
}))

// 引用块：章首的说明、待补的提示。
#let note-box(body) = block(
  width: 100%, inset: (left: 10pt, right: 8pt, y: 6pt), above: 0.9em, below: 0.9em,
  fill: luma(247), stroke: (left: 2.2pt + accent.lighten(30%)),
  {
    set text(size: 9.3pt, fill: luma(55))
    set par(first-line-indent: 0pt)
    body
  },
)

// Mermaid 图：typst 画不了，先放源码，正式版换成导出的图片。
#let mermaid-box(src) = block(
  width: 100%, inset: 8pt, radius: 3pt, above: 1em, below: 1em,
  stroke: (paint: luma(170), thickness: 0.6pt, dash: "dashed"),
  {
    set par(first-line-indent: 0pt)
    text(font: sans, size: 8.5pt, fill: luma(110))[【图】Mermaid 源码，PDF 版待换成导出的图片]
    v(2pt)
    text(size: 7.5pt, raw(block: true, lang: "mermaid", src))
  },
)

// 还没写的章节：一页占位。
#let placeholder(owner: [], points: []) = {
  v(2em)
  block(width: 100%, inset: 14pt, radius: 4pt, fill: luma(246), stroke: 0.6pt + luma(210), {
    set par(first-line-indent: 0pt)
    text(font: sans, size: 12pt, weight: "medium")[本章正在撰写]
    v(0.4em)
    [执笔：#owner]
    v(0.2em)
    [内容要点：#points]
    v(0.2em)
    text(size: 9pt, fill: luma(100))[合入 main 以后重新运行 #raw("make paper") 即可替换这一页。]
  })
}

// ---------------------------------------------------------------- 封面
#let cover(meta) = {
  set page(header: none, footer: none, numbering: none)
  set par(first-line-indent: 0pt)
  v(3.2cm)
  align(center)[
    #text(font: sans, size: 11pt, fill: luma(90), meta.contest)
    #v(2.4cm)
    #text(font: sans, size: 34pt, weight: "bold", meta.title)
    #v(0.5cm)
    #text(font: sans, size: 15pt, meta.subtitle)
    #v(0.9cm)
    #line(length: 40%, stroke: 0.8pt + accent)
    #v(0.5cm)
    #text(font: sans, size: 22pt, weight: "medium", meta.doc)
    #v(0.3cm)
    #text(size: 11pt, fill: luma(90), meta.version)
  ]
  v(1fr)
  align(center, block(width: 62%, {
    set text(size: 12pt)
    grid(columns: (auto, 1fr), column-gutter: 1.2em, row-gutter: 0.9em, align: (right, left),
      text(font: sans)[队#h(2em)名], meta.team,
      text(font: sans)[成#h(2em)员], meta.members,
      text(font: sans)[指导教师], meta.advisor,
      text(font: sans)[日#h(2em)期], meta.date,
    )
  }))
  v(1.6cm)
  if meta.commit != "" {
    align(center, text(size: 8pt, fill: luma(130))[由仓库提交 #raw(meta.commit) 生成])
  }
  pagebreak()
}

// ---------------------------------------------------------------- 全文样式
#let template(meta, body) = {
  set document(title: meta.title + " " + meta.doc, author: meta.members)
  set text(font: serif, size: 10.5pt, lang: "zh", region: "cn", fallback: true)
  set par(justify: true, leading: 0.78em, spacing: 0.95em, first-line-indent: (amount: 2em, all: true))
  set page(paper: "a4", margin: (x: 2.5cm, top: 2.6cm, bottom: 2.4cm))

  show raw: set text(font: mono)
  // 行内代码不用 box 包：box 不能断行，长路径会把整行字距撑开
  show raw.where(block: false): it => highlight(
    fill: luma(240), top-edge: 0.95em, bottom-edge: -0.28em, radius: 1.5pt,
    text(size: 0.88em, it))
  show raw.where(block: true): it => block(
    width: 100%, inset: (x: 9pt, y: 7pt), radius: 3pt, above: 0.9em, below: 1em,
    fill: luma(247), stroke: 0.5pt + luma(222),
    { set par(justify: false, first-line-indent: 0pt); text(size: 8.3pt, it) })
  show link: it => text(fill: accent, it)
  show strong: set text(font: ("Libertinus Serif", "Source Han Sans SC"), weight: "medium")

  // 列表
  set list(indent: 1.2em, body-indent: 0.5em, marker: ([•], [◦], [–]))
  set enum(indent: 1.2em, body-indent: 0.5em)
  show list: set par(first-line-indent: 0pt)
  show enum: set par(first-line-indent: 0pt)
  show list: set block(above: 0.8em, below: 0.9em)
  show enum: set block(above: 0.8em, below: 0.9em)

  // 标题：正文里已经写了“第 6 章”“6.3.2”，不再自动编号
  set heading(numbering: none)
  show heading: set text(font: sans, weight: "bold")
  show heading: set par(first-line-indent: 0pt, justify: false)
  show heading.where(level: 1): it => {
    pagebreak(weak: true)
    v(1.6cm)
    block(below: 1.4em, {
      text(size: 21pt, it.body)
      v(-0.3em)
      line(length: 100%, stroke: 0.8pt + accent)
    })
  }
  show heading.where(level: 2): set text(size: 14pt)
  show heading.where(level: 2): set block(above: 1.6em, below: 0.9em)
  show heading.where(level: 3): set text(size: 12pt)
  show heading.where(level: 3): set block(above: 1.3em, below: 0.8em)
  show heading.where(level: 4): set text(size: 10.5pt)

  cover(meta)

  // 目录（罗马数字页码）
  set page(numbering: "i", footer: context align(center, text(size: 9pt, counter(page).display("i"))))
  counter(page).update(1)
  {
    show outline.entry.where(level: 1): it => {
      v(0.55em, weak: true)
      text(font: sans, weight: "medium", it)
    }
    set outline.entry(fill: repeat([.], gap: 0.25em))
    outline(title: text(size: 21pt)[目录], depth: 2, indent: 1.5em)
  }

  // 正文（阿拉伯数字页码，章首页不放页眉）
  set page(
    numbering: "1",
    header: context {
      let p = here().page()
      let starts = query(heading.where(level: 1)).filter(h => h.location().page() == p)
      if starts.len() == 0 {
        let prev = query(heading.where(level: 1).before(here()))
        set text(font: sans, size: 8.5pt, fill: luma(110))
        grid(columns: (1fr, auto), meta.title + " " + meta.doc,
          if prev.len() > 0 { prev.last().body })
        v(-0.55em)
        line(length: 100%, stroke: 0.4pt + rule)
      }
    },
    footer: context align(center, text(size: 9pt, counter(page).display("1"))),
  )
  pagebreak()
  counter(page).update(1)
  body
}
