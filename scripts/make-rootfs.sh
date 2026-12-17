#!/bin/bash
# scripts/make-rootfs.sh：做 L3 microVM 的根盘（规划书 5.3.1 节、5.5 节第 5 步，make rootfs）。
#
# 在 openEuler 上用宿主的 dnf 软件源，把 bash、coreutils、python3、pytest、git 装进一个临时目录，
# 放入静态编译的 tsagent 作为 /sbin/tsagent（内核参数 init=/sbin/tsagent，它作 PID 1 时挂 /proc、/dev、
# tmpfs 的 /work 和 /tmp），打成 ext4。根盘以只读方式挂给所有 VM 共用。
#
# 用法（openEuler，root，仓库根目录）：
#   sudo scripts/make-rootfs.sh [输出路径，默认 run/rootfs.ext4]
# 软件包可用环境变量 PKGS 改。下载量约 50 MB（2026-12 实测），装好约 200 MB。
set -euo pipefail
cd "$(dirname "$0")/.."
OUT=${1:-run/rootfs.ext4}
PKGS=${PKGS:-"bash coreutils findutils grep sed python3 python3-pytest git"}
[ "$(id -u)" = 0 ] || { echo "要用 root 运行（dnf --installroot）"; exit 2; }
command -v dnf >/dev/null || { echo "需要 dnf（在 openEuler 上运行）"; exit 2; }

root=$(mktemp -d /var/tmp/tianshu-rootfs.XXXXXX)
trap 'rm -rf "$root"' EXIT
mkdir -p "$root/etc/yum.repos.d"
cp /etc/yum.repos.d/*.repo "$root/etc/yum.repos.d/"
# shellcheck disable=SC2086 # PKGS 按空格拆成多个包名
dnf -y -q --installroot="$root" --releasever="$(. /etc/os-release && echo "$VERSION_ID")" \
    --setopt=install_weak_deps=False --nodocs install $PKGS
rm -rf "$root/var/cache/dnf" "$root/var/lib/dnf"

version=$(git describe --always --dirty 2>/dev/null || echo dev)
# sudo 会把 PATH 重置成 secure_path，找不到另装的 Go；make rootfs 用 GO 传进来，直接运行时再找 /usr/local/go
GO=${GO:-$(command -v go || echo /usr/local/go/bin/go)}
CGO_ENABLED=0 "$GO" build -trimpath -ldflags "-X tianshu/internal/version.Version=$version" -o "$root/sbin/tsagent" ./guest/tsagent
mkdir -p "$root/work" "$root/tmp" "$root/proc" "$root/sys" "$root/dev" "$root/root"

# 大小：内容的 1.2 倍再加 64 MB 余量
size=$(( $(du -sm "$root" | cut -f1) * 12 / 10 + 64 ))
mkdir -p "$(dirname "$OUT")"
rm -f "$OUT.tmp"
mke2fs -q -t ext4 -L tianshu-root -d "$root" "$OUT.tmp" "${size}M"
mv "$OUT.tmp" "$OUT"
echo "根盘：$OUT（${size} MB，tsagent $version，软件包：$PKGS）"
sha256sum "$OUT"
