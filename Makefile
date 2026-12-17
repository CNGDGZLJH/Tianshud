# 天枢的构建入口。CI 和实验脚本都只调用这些目标（规划书 2.4 节）。
# 常用：make setup（第一次）、make check（推送前）、make run（本地起服务）

GO      ?= go
PY      ?= $(shell [ -x .venv/bin/python ] && echo .venv/bin/python || echo python3)
BIN     := bin
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X tianshu/internal/version.Version=$(VERSION)
MOCK_PORT ?= 8900
SOCK    ?= /run/tianshu/tianshud.sock
WEB_PORT ?= 8088

.PHONY: help setup build bpf scx test gotest pytest itest closeout check fmt fmt-check vet lint run mock web bench plots paper rootfs clean

help:  ## 列出全部目标
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  make %-10s %s\n", $$1, $$2}'

setup:  ## 第一次用：建 .venv、装开发依赖、装 git 钩子、检查签名配置
	@bash scripts/setup-dev.sh

build: bpf  ## 编译 tianshud、tsctl、tsagent 到 bin/
	$(GO) build -ldflags "$(LDFLAGS)" -o $(BIN)/ ./cmd/tianshud ./cmd/tsctl ./cmd/tsbpf ./guest/tsagent

bpf:  ## 编译 bpf/*.bpf.c（sched_tianshu 除外，由 make scx 编）到 bpf/build/（要 clang、bpftool 和内核 BTF；缺了就跳过，只影响 eBPF 功能）
	@if ls bpf/*.bpf.c >/dev/null 2>&1; then \
		if command -v clang >/dev/null && command -v bpftool >/dev/null && [ -r /sys/kernel/btf/vmlinux ]; then \
			mkdir -p bpf/build && \
			bpftool btf dump file /sys/kernel/btf/vmlinux format c > bpf/build/vmlinux.h && \
			for f in bpf/*.bpf.c; do \
				case $$f in bpf/sched_tianshu.bpf.c) continue;; esac; \
				clang -g -O2 -target bpf -D__TARGET_ARCH_x86 -Wall -Werror -c $$f -o bpf/build/$$(basename $$f .c).o || exit 1; \
			done; \
		else echo "跳过 eBPF：需要 clang、bpftool 和可读的 /sys/kernel/btf/vmlinux（root 或 openEuler 上 make bpf）"; fi; \
	fi

scx:  ## 编 sched_ext 策略：bpf/sched_tianshu.bpf.o、骨架和 bin/scx_tianshu
	@command -v clang >/dev/null || { echo "需要 clang 才能编 eBPF"; exit 1; }
	@set -e; BPFTOOL=$$(command -v bpftool || echo /usr/sbin/bpftool); \
	  test -f bpf/vmlinux.h || $$BPFTOOL btf dump file /sys/kernel/btf/vmlinux format c > bpf/vmlinux.h; \
	  clang -target bpf -g -O2 -D__TARGET_ARCH_x86 -I bpf -c bpf/sched_tianshu.bpf.c -o bpf/sched_tianshu.bpf.o; \
	  $$BPFTOOL gen skeleton bpf/sched_tianshu.bpf.o > bpf/sched_tianshu.skel.h; \
	  mkdir -p $(BIN); \
	  $(CC) -O2 -Wall -I bpf -o $(BIN)/scx_tianshu bpf/scx_tianshu.c -lbpf -lelf -lz
	@echo "编好 $(BIN)/scx_tianshu；加载：sudo $(BIN)/scx_tianshu"

test: gotest pytest  ## 不需要 root 的单元测试

gotest:
	$(GO) test ./...

pytest:
	$(PY) -m pytest -q

itest:  ## 需要 root 的集成测试（建 cgroup、起 microVM）
	@if [ "$$(id -u)" != 0 ]; then echo "itest 需要 root：sudo make itest"; exit 1; fi
	$(GO) test -tags itest -count=1 ./...

closeout:  ## A 线收尾验收：五组根目录集成测试（root；需 psi=1，CPU 竞争另需 TIANSHU_SCX_LOADER）
	@if [ "$$(id -u)" != 0 ]; then echo "closeout 需要 root：sudo make closeout"; exit 1; fi
	@[ -r /proc/pressure/memory ] || echo "警告：/proc/pressure/memory 不存在，PSI 用例会跳过；需要内核启动参数 psi=1"
	$(GO) test -tags itest -count=1 -v ./cmd/tianshud -run '^TestCloseout'

check: fmt-check vet lint test  ## 推送前的全部检查（pre-push 钩子会跑它）

fmt:  ## 自动格式化 Go 和 Python
	gofmt -w cmd internal guest
	$(PY) -m ruff format .
	$(PY) -m ruff check --fix .

fmt-check:
	@out=$$(gofmt -l cmd internal guest); \
	if [ -n "$$out" ]; then echo "下面的文件没有 gofmt，运行 make fmt："; echo "$$out"; exit 1; fi

vet:
	$(GO) vet ./...

lint:
	$(PY) -m ruff check .
	$(PY) -m ruff format --check .
	@command -v golangci-lint >/dev/null || { echo "没有找到 golangci-lint，先运行 make setup"; exit 1; }
	golangci-lint run ./...

run: build  ## 起模拟模型服务和 tianshud（configs/dev.yaml），Ctrl-C 一起退出
	@mkdir -p run
	@[ -w /run/tianshu ] || { echo "建 /run/tianshu（需要 sudo，只建一次，重启后要重建）"; \
		sudo install -d -m 0755 -o "$$(id -u)" -g "$$(id -g)" /run/tianshu; }
	@$(PY) tools/mock_llm.py --port $(MOCK_PORT) & MOCK=$$!; \
	trap 'kill $$MOCK 2>/dev/null' EXIT INT TERM; \
	$(BIN)/tianshud -config configs/dev.yaml

mock:  ## 只起模拟模型服务
	$(PY) tools/mock_llm.py --port $(MOCK_PORT)

web:  ## 起观测面板 http://127.0.0.1:8088/（连 tianshud 要 sudo；DEMO=1 看演示数据）
	@if [ -n "$(DEMO)" ]; then $(PY) tools/webpanel.py --demo --port $(WEB_PORT); \
	else sudo $(PY) tools/webpanel.py --socket $(SOCK) --port $(WEB_PORT); fi

bench:  ## 跑第 9 章的实验、汇总、出图：make bench，make bench EXP=E2，QUICK=1 只跑 1 个种子 2 个任务估算花费
	@$(PY) bench/run.py $(if $(EXP),--exp $(EXP)) $(if $(QUICK),--quick) $(if $(RESUME),--resume); rc=$$?; \
	$(PY) bench/collect.py && $(PY) bench/plots/make_all.py && exit $$rc

plots:  ## 只重新汇总结果、画图（不跑实验）
	$(PY) bench/collect.py
	$(PY) bench/plots/make_all.py

paper:  ## 把各章合成 PDF：docs/paper/天枢设计文档.pdf（要 typst，不进 Git）；COMMIT=1 在封面写提交号（内部版）
	$(PY) docs/paper/build.py $(if $(COMMIT),--with-commit)

rootfs:  ## 构建 microVM 的只读根盘 run/rootfs.ext4（openEuler 上用 dnf，要 sudo；内核用 Firecracker CI 的 vmlinux，见 internal/sandbox/README.md）
	sudo env GO="$$(command -v $(GO))" scripts/make-rootfs.sh run/rootfs.ext4

clean:  ## 删除编译产物和运行时文件
	rm -rf $(BIN) run
