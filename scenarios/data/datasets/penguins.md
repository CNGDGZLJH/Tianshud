# 数据说明：帕尔默企鹅（penguins.csv）

## 来源

南极帕尔默站长期生态研究项目（Palmer Station LTER）2007–2009 年在三座岛上测量的成年企鹅数据，
由 Kristen Gorman 博士采集，Allison Horst 等人整理成 palmerpenguins 数据集，许可证 CC0 1.0（公有领域）。
工作目录里的 `penguins.csv` 就是 palmerpenguins 数据集原始的 CSV 文件，未做修改，MD5 为 `a06a0210251465a86fb970018292304d`。

## 文件格式

- 文件就在工作目录里，路径是 `penguins.csv`（没有子目录）。
- 逗号分隔，UTF-8，第一行是列名，共 344 行数据（每行一只企鹅）。
- 缺失值写成 `NA`。计算平均值、相关系数等统计量时，先去掉相关列为 `NA` 的行。
- 只用 Python 标准库就能读：`csv.DictReader(open("penguins.csv"))`，读出来的值都是字符串，数值列要自己转成 `float`。
- 环境里不保证装有 pandas、numpy，请用标准库（`csv`、`statistics`、`collections`）。`statistics.correlation` 可以算皮尔逊相关系数。

## 列

| 列名 | 含义 | 类型与单位 | 取值范围 | 缺失 |
|---|---|---|---|---|
| `species` | 物种 | 文本：`Adelie`（阿德利企鹅）、`Chinstrap`（帽带企鹅）、`Gentoo`（巴布亚企鹅） | Adelie 152 行，Gentoo 124 行，Chinstrap 68 行 | 0 |
| `island` | 采样岛屿 | 文本：`Biscoe`、`Dream`、`Torgersen` | Biscoe 168 行，Dream 124 行，Torgersen 52 行 | 0 |
| `bill_length_mm` | 喙长（喙从尖端到头骨的长度） | 小数，毫米 | 32.1–59.6 | 2 |
| `bill_depth_mm` | 喙深（喙的上下厚度） | 小数，毫米 | 13.1–21.5 | 2 |
| `flipper_length_mm` | 鳍长 | 整数，毫米 | 172–231 | 2 |
| `body_mass_g` | 体重 | 整数，克 | 2700–6300 | 2 |
| `sex` | 性别 | 文本：`male`、`female` | 雄 168 行，雌 165 行 | 11 |
| `year` | 观测年份 | 整数 | 2007、2008、2009 | 0 |

四个测量列缺失的是同样的 2 行（Adelie、Gentoo 各 1 行）；性别缺失的 11 行里包括这 2 行。

## 约定

- 回答里的数字保留两位小数，计数写整数；写清楚每个数字对应哪个物种、岛屿、性别或年份。
- 「平均」指算术平均；「相关系数」指皮尔逊相关系数。
- 只回答被问到的问题，不要自己另外假设数据。
