# openEuler 24.03 虚拟机的几个坑（2026-11-18，安南）

1. **默认是 cgroup v1**。要在启动参数里加 `systemd.unified_cgroup_hierarchy=1`。
   - 坑中坑：官方虚拟机镜像在 QEMU 里用 BIOS 启动，读的是 `/boot/grub2/grub.cfg`；`grubby --update-kernel=ALL --args=...` 改的是 UEFI 那份，重启后不生效。
   - 解决：把参数加进 `/etc/default/grub` 的 `GRUB_CMDLINE_LINUX`，再 `grub2-mkconfig -o /boot/grub2/grub.cfg`。检查：`stat -fc %T /sys/fs/cgroup` 应输出 `cgroup2fs`。花了约 10 分钟。
2. **内核没有 Landlock**：`CONFIG_SECURITY_LANDLOCK` 没打开，`lsm=` 参数救不了。只能换内核（路线二）或用退路。
3. **没有 `patch` 命令**。仓库脚本里需要打补丁的地方一律用 `git apply`。
4. **自带的 Go 是 1.21.4**，低于仓库要求的 1.22。从 <https://golang.google.cn/dl/> 装新版到 `/usr/local/go`。
5. **清华 PyPI 镜像在虚拟机里返回 403**（同一台主机的 Ubuntu 上正常）。`make setup` 已改为默认用华为云镜像。
6. **官方 dnf 源很慢**（刷新索引要一分钟）。把 `/etc/yum.repos.d/openEuler.repo` 里的 `https://repo.openeuler.org/` 换成 `https://mirrors.huaweicloud.com/openeuler/`。
7. 官方虚拟机镜像的 root 默认密码是公开的（`openEuler12#$`）。装好 SSH 公钥以后把 `PasswordAuthentication` 改成 `no`。
8. 镜像的磁盘只有 40 GB。`qemu-img resize disk.qcow2 120G` 以后，在虚拟机里 `echo ", +" | sfdisk --no-reread -N 2 /dev/vda && partx -u /dev/vda && resize2fs /dev/vda2`，不用重启。
