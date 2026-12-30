package app

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

// newResellerCmd 是 pandora reseller：分销的服务器本地维护命令。
func newResellerCmd(configPath *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "reseller",
		Short: "分销维护（reset-passwords、sweep-expired）",
	}
	cmd.AddCommand(newResellerResetCmd(configPath), newResellerSweepCmd(configPath))
	return cmd
}

// newResellerResetCmd 是 pandora reseller reset-passwords：12-04 之前建的挂靠账号口令 = 邮箱，换成随机口令（分销中心可看可导出）。
func newResellerResetCmd(configPath *string) *cobra.Command {
	var dryRun bool
	c := &cobra.Command{
		Use:   "reset-passwords",
		Short: "把口令还是邮箱的挂靠账号换成随机口令（客户自己改过的不动，换完踢掉它的登录）",
		RunE: func(c *cobra.Command, _ []string) error {
			return withServices(c.Context(), *configPath, func(ctx context.Context, svc *services) error {
				rep, err := svc.reseller.ResetDefaultPasswords(ctx, dryRun)
				if err != nil {
					return err
				}
				mode := "已执行"
				if dryRun {
					mode = "仅预览（--dry-run，没有写库）"
				}
				fmt.Fprintf(c.OutOrStdout(), "%s：挂靠账号 %d 个，换了口令 %d 个，出错 %d 个\n", mode, rep.Checked, rep.Reset, rep.Failed)
				if rep.Failed > 0 {
					return &exitCodeError{code: 1, msg: "有账号换口令失败，见 worker/serve 日志"}
				}
				return nil
			})
		},
	}
	c.Flags().BoolVar(&dryRun, "dry-run", false, "只数不换")
	return c
}

// newResellerSweepCmd 是 pandora reseller sweep-expired：手动跑一次到期清理（worker 每天 04:17 自动跑）。
func newResellerSweepCmd(configPath *string) *cobra.Command {
	var dryRun bool
	c := &cobra.Command{
		Use:   "sweep-expired",
		Short: "关闭到期满 30 天没续的分销订阅并注销挂靠账号（先记审计）",
		RunE: func(c *cobra.Command, _ []string) error {
			return withServices(c.Context(), *configPath, func(ctx context.Context, svc *services) error {
				rep, err := svc.reseller.SweepExpiredAccounts(ctx, dryRun)
				out := c.OutOrStdout()
				for _, r := range rep.Rows {
					fmt.Fprintf(out, "%s  分销商 %s  账号 %s  到期 %s\n", r.ID, r.Owner, r.AccountUserID, r.PeriodEnd.Format(time.DateOnly))
				}
				mode := "已执行"
				if dryRun {
					mode = "仅预览（--dry-run，没有写库）"
				}
				fmt.Fprintf(out, "%s：到期满 30 天 %d 份，已关闭并注销 %d 份，出错 %d 份\n", mode, rep.Due, rep.Purged, rep.Failed)
				if err != nil {
					// 翻到后面某页查询失败：上面是已处理的部分，这一轮没清完
					return fmt.Errorf("到期清理没跑完（上面只是已处理的部分）: %w", err)
				}
				if rep.Failed > 0 {
					return &exitCodeError{code: 1, msg: "有订阅清理失败，见日志"}
				}
				return nil
			})
		},
	}
	c.Flags().BoolVar(&dryRun, "dry-run", false, "只列不动")
	return c
}
