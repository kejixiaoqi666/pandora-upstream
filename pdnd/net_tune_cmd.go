package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"

	"github.com/aegispanel/nodeagent/nettune"
)

// netTuneCommand 是 `pandora-native net-tune`：检测本机网络参数，没开 BBR 才调（已开则不动），不重启。
//
//	--check  只检测、打印方案，不改任何东西（不需要 root）
//	--force  已开 BBR 也按方案重写
//
// root 是文件系统前缀，生产为空串；run 用来 modprobe，测试可替换。
func netTuneCommand(args []string, geteuid func() int, stdout io.Writer, root string, run nettune.Runner) error {
	fs := flag.NewFlagSet("net-tune", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	check := fs.Bool("check", false, "只检测")
	force := fs.Bool("force", false, "已开 BBR 也重写")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("net-tune 参数无效：%w", err)
	}
	if fs.NArg() != 0 {
		return errors.New("net-tune 不收位置参数")
	}
	if !*check {
		if geteuid() != 0 {
			return errors.New("net-tune 应用参数需要 root（只看现状用 --check）")
		}
		nettune.LoadBBR(run)
	}
	snap := nettune.Read(root)
	fmt.Fprintf(stdout, "net: cc=%s qdisc=%s rmem_max=%d mem=%dMB iface=%s mtu=%d mtu_probing=%d partial=%t\n",
		snap.CC, snap.Qdisc, snap.RmemMax, snap.MemMB, snap.DefaultIface, snap.DefaultIfaceMTU, snap.MTUProbing, snap.Partial)
	plan := nettune.BuildPlan(snap, *force)
	if plan.Skip {
		fmt.Fprintln(stdout, "net-tune: 跳过："+plan.Reason)
		return nil
	}
	if *check {
		fmt.Fprintf(stdout, "net-tune: 将调整 %d 项（--check 未改动）\n", len(plan.Settings))
		for _, st := range plan.Settings {
			fmt.Fprintf(stdout, "  %s = %s\n", st.Key, st.Value)
		}
		return nil
	}
	res, err := nettune.Apply(root, plan)
	if err != nil {
		return err
	}
	after := nettune.Read(root)
	fmt.Fprintf(stdout, "net-tune: 已调整 %d 项，跳过 %d 项；现在 cc=%s qdisc=%s rmem_max=%d（还原：pandora-native net-restore）\n",
		len(res.Applied), len(res.Skipped), after.CC, after.Qdisc, after.RmemMax)
	return nil
}

// netRestoreCommand 是 `pandora-native net-restore`：把 net-tune 之前的旧参数写回并删掉持久化配置。
func netRestoreCommand(args []string, geteuid func() int, stdout io.Writer, root string) error {
	if len(args) != 0 {
		return errors.New("net-restore 不收参数")
	}
	if geteuid() != 0 {
		return errors.New("net-restore 需要 root")
	}
	n, err := nettune.Restore(root)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "net-restore: 已还原 %d 项\n", n)
	return nil
}

// execRunner 用真实命令执行 modprobe。
func execRunner(name string, args ...string) error { return exec.Command(name, args...).Run() }
