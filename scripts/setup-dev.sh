#!/usr/bin/env bash
# scripts/setup-dev.sh：第一次克隆仓库后运行一次（make setup）。
# 做四件事：检查工具版本、建 .venv 并装开发依赖、装 git 钩子、检查提交身份和签名。
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
warn() { printf '\033[33m[注意]\033[0m %s\n' "$*"; }
ok()   { printf '\033[32m[好了]\033[0m %s\n' "$*"; }

# 1. 工具
command -v go >/dev/null || { echo "没有找到 go（需要 1.22 以上），装法见 CONTRIBUTING.md"; exit 1; }
ok "$(go version)"
python3 -c 'import sys; sys.exit(sys.version_info < (3, 11))' || { echo "需要 Python 3.11 以上"; exit 1; }
ok "Python $(python3 -V | cut -d' ' -f2)"

# 2. Python 虚拟环境
#    国内直连 PyPI 很慢，默认用华为云镜像（清华镜像在 openEuler 虚拟机里会返回 403）；要换就先 export PIP_INDEX_URL=...
[ -d .venv ] || python3 -m venv .venv
.venv/bin/pip install -q --timeout 30 \
  --index-url "${PIP_INDEX_URL:-https://mirrors.huaweicloud.com/repository/pypi/simple}" -r requirements-dev.txt
ok ".venv 和开发依赖（pytest、ruff、PyYAML）"

# 2.5 golangci-lint（2.7 节规定的静态检查，make check 必跑）
if ! command -v golangci-lint >/dev/null; then
  echo "安装 golangci-lint（go install，装到 $(go env GOPATH)/bin，第一次要一两分钟）……"
  GOPROXY="${GOPROXY:-https://goproxy.cn,direct}" go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest
fi
command -v golangci-lint >/dev/null || { echo "golangci-lint 装好了，但 $(go env GOPATH)/bin 不在 PATH 里，请加进去"; exit 1; }
ok "$(golangci-lint --version | head -1)"

# 3. git 钩子：推送前跑 make check
git config core.hooksPath scripts/hooks
ok "git 钩子（scripts/hooks/pre-push）"

# 4. 提交身份和签名：每个人用自己的名字和自己的 GPG 密钥
name=$(git config user.name || true); email=$(git config user.email || true)
key=$(git config user.signingkey || true); sign=$(git config commit.gpgsign || true)
[ -n "$name" ] && [ -n "$email" ] && ok "提交身份：$name <$email>" || warn "没有设置 user.name / user.email"
if [ "$sign" = true ] && [ -n "$key" ]; then
  ok "提交签名已开启（密钥 $key）"
else
  warn "提交签名没有开启。仓库要求所有提交都签名，照 CONTRIBUTING.md 第四节「提交身份与签名」配置："
  echo "      git config user.signingkey <你的密钥指纹>"
  echo "      git config commit.gpgsign true && git config tag.gpgsign true"
fi
