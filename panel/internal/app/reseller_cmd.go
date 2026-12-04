package app

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"
)

// newResellerCmd 是 pandora reseller：分销的服务器本地维护命令。
func newResellerCmd(configPath *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "reseller",
		Short: "分销维护（backfill-accounts）",
	}
	var dryRun bool
	backfill := &cobra.Command{
		Use:   "backfill-accounts",
		Short: "给全部分销商名下还没挂靠账号的分销订阅补建账号（邮箱 = 分销商邮箱-六位编号，口令同邮箱，邀请人 = 分销商）",
		Long: "订阅仍记在分销商名下，扣款、续费、退款与分销中心的操作都不变；只是每份订阅挂上一个普通账号。\n" +
			"可重复执行：已挂上的跳过。先用 --dry-run 看每位分销商还有几份没挂。",
		RunE: func(c *cobra.Command, _ []string) error {
			return withServices(c.Context(), *configPath, func(ctx context.Context, svc *services) error {
				reports, err := svc.reseller.BackfillAccounts(ctx, dryRun)
				if err != nil {
					return err
				}
				out := c.OutOrStdout()
				created, remaining, failed := 0, 0, 0
				for _, r := range reports {
					line := fmt.Sprintf("%s  新建 %d  剩余 %d", r.ResellerID, r.Created, r.Remaining)
					if r.Err != nil {
						line += "  出错：" + r.Err.Error()
						failed++
					}
					fmt.Fprintln(out, line)
					created += r.Created
					remaining += r.Remaining
				}
				mode := "已执行"
				if dryRun {
					mode = "仅预览（--dry-run，没有写库）"
				}
				fmt.Fprintf(out, "%s：涉及分销商 %d 位，新建账号 %d 个，剩余未挂 %d 份，出错 %d 位\n", mode, len(reports), created, remaining, failed)
				if failed > 0 {
					return &exitCodeError{code: 1, msg: "有分销商补建失败，见上面的出错行"}
				}
				return nil
			})
		},
	}
	backfill.Flags().BoolVar(&dryRun, "dry-run", false, "只数不建")
	cmd.AddCommand(backfill)
	return cmd
}
