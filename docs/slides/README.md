# 答辩 PPT 初稿

提纲见 [`docs/defense-plan.md`](../defense-plan.md) 第 1 节。

```sh
python docs/slides/make_figs.py   # 出图到 docs/slides/figs/（提交）
python docs/slides/build_deck.py  # 生成 docs/slides/out/天枢答辩.pptx（不提交）
~/venvs/video/bin/python docs/slides/video_frames.py <demo.mp4> <attack.mp4>  # 第 11、13 页的视频截帧（提交）
```

依赖 `python-pptx` 和 `matplotlib`（仓库的 `.venv` 里没有 python-pptx，可以另建一个 venv 装）。

- 16:9，白底，主色深蓝 `#1F4E8C` 加灰阶；字体是思源黑体（`Source Han Sans SC`），放映的电脑没有这个字体时会被替换成别的黑体，版面可能略有出入。
- 每页正文不超过三行，讲稿和每个数字的出处写在备注里。
- 数字以 `docs/design-ch10-evaluation.md` 和各章为准：能从 CSV 读的直接读（E1、E3、E5、E7、E8），其余抄自章节表格，函数注释里写了出处。
- 12.17 起换成正式数据，第 9 页是正式 E2（表 10.3）；还没有素材的地方是灰色虚线框【待补】，`build_deck.py` 运行时会列出来。
- 第 11 页右边、第 13 页的截图是演示视频和攻防视频（成片在 2080 `tianshu-figs/video/`，linux `~/video-out/demo-4`、`attack-2`）的帧，时间点照 `docs/video/*脚本.md` 的镜头表，写在 `video_frames.py` 里；重录后要照新镜头表改。
- 第 17、18 页是备用页（E7/E8、相关工作对照表），答问时用。
