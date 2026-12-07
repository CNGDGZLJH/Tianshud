package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"tianshu/internal/config"
	"tianshu/internal/obs"
	"tianshu/internal/policy"
)

// cmdAudit：tsctl audit verify [--config FILE] [--head HASH] [日志文件]（规划书 8.5 节）。
// 直接读宿主上的审计日志，不经过 tianshud，守护进程没起也能查。
func cmdAudit(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "verify" {
		return errors.New("用法: tsctl audit verify [--config FILE] [--head HASH] [日志文件]")
	}
	fs := flag.NewFlagSet("audit verify", flag.ContinueOnError)
	cfgPath := fs.String("config", "configs/dev.yaml", "tianshud 的配置文件，用来找 data_dir/tool-audit.jsonl")
	head := fs.String("head", "", "tianshud 日志里「审计链末端」的哈希；给了就核对最后一行没被改")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	path := fs.Arg(0)
	if path == "" {
		cfg, err := config.Load(*cfgPath)
		if err != nil {
			return fmt.Errorf("读配置找审计日志: %w", err)
		}
		path = filepath.Join(cfg.DataDir, "tool-audit.jsonl")
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("打开审计日志: %w", err)
	}
	defer func() { _ = f.Close() }()
	rep, err := obs.VerifyAuditLog(f)
	if err != nil {
		return fmt.Errorf("%s：%w（此前 %d 行核对无误）", path, err, rep.Records)
	}
	if *head != "" && !strings.EqualFold(*head, rep.Head) {
		return fmt.Errorf("%s：%w：链本身完整，但末端是 %s，和给定的 %s 不同（最后一行被改动、删除，或之后又追加了记录）",
			path, obs.ErrAuditChain, rep.Head, *head)
	}
	_, _ = fmt.Fprintf(out, "%s：%d 条记录，哈希链完整", path, rep.Records)
	if rep.Legacy > 0 {
		_, _ = fmt.Fprintf(out, "（开头 %d 条是加链以前的旧记录，只能核对格式）", rep.Legacy)
	}
	_, _ = fmt.Fprintf(out, "\n末端 %s\n", rep.Head)
	if *head == "" {
		_, _ = fmt.Fprintln(out, "提示：最后一行没有后继，要确认它没被改，用 --head 对照 tianshud 日志里的「审计链末端」")
	}
	return nil
}

// cmdPolicy：tsctl policy check [目录]，按 tianshud 启动时的同一套规则校验能力表。
func cmdPolicy(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "check" || len(args) > 2 {
		return errors.New("用法: tsctl policy check [能力表目录，默认 policies]")
	}
	dir := "policies"
	if len(args) == 2 {
		dir = args[1]
	}
	d, err := policy.LoadDir(dir)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "%s：%d 份能力表全部校验通过：%s\n", dir, len(d.Roles()), strings.Join(d.Roles(), "、"))
	return nil
}
