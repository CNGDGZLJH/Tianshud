# L1 的第一条工具路径：read_file

此实现只读已分配的普通文件，不是通用命令沙箱。Linux 上需有
`/usr/bin/bwrap`、`/usr/bin/head`、宿主进程可访问的 `/proc/self/fd` 和可用的用户命名空间。
缺少前提就报错，不会改用 L0。

守护进程接入时：

1. 从已验证的连接取得 Agent 身份，从服务端记录取角色；请求只提供工具名和参数。
2. 分配任务时，把可信输入的**只读文件句柄**按 Agent 和工作区相对路径登记到
   `ReadFileRunner.Inputs`。映射必须与实际获准的文件一致；不能把请求路径直接拼到宿主目录上打开。
   运行期间不修改映射、不关闭句柄；任务结束且在途读取完成后由分配方关闭。
3. 在 `policy.Executor` 登记 `"read_file": policy.BuildReadFile` 和这个 L1 执行器。
   例如参数 `{"path":"src/main.go"}` 表示能力表中的 `/work/repo/src/main.go`。
   角色准读和 Agent 已获分配缺一不可。结果字节仍需由 HTTP 接入方转为上下文句柄。

执行器只挂载固定程序和系统运行库，把本次文件作为只读标准输入交给沙箱。
每次读取都有独立的文件位置，分配后改名或替换同名文件不影响已分配的句柄。
单次上限为 1 MiB、5 秒；不接收自选命令、环境、工作目录或 cgroup。
这条路径未实现通用 Landlock/seccomp 策略、cgroup 资源执行或 L3 快照。

在目标机仓库根目录，以运行服务的普通用户验证，无需 sudo：

```bash
bwrap --version
TIANSHU_TEST_BWRAP=1 go test -count=1 -v ./internal/policy -run '^TestReadFileL1$'
```

看到 `--- PASS: TestReadFileL1` 才表示这台机器的真实读取成功；
普通单元测试中该用例默认跳过。
