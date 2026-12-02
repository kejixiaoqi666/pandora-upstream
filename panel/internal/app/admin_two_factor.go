package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"
)

// newResetTwoFactorCmd 是 reset-2fa：管理员自己的验证器和恢复码都丢了、后台进不去时，在服务器上关掉他的两步验证
// （用户 11-13 定：普通用户由后台管理员替他关；管理员自己丢了只走本机命令，不做成 HTTP 接口）。改动照常写审计。
func newResetTwoFactorCmd(configPath *string) *cobra.Command {
	var email string
	cmd := &cobra.Command{
		Use:   "reset-2fa",
		Short: "关闭某个账号的两步验证（验证器与恢复码都丢了时用）",
		RunE: func(c *cobra.Command, _ []string) error {
			if email == "" {
				return errors.New("--email 必填")
			}
			return withServices(c.Context(), *configPath, func(ctx context.Context, svc *services) error {
				if _, err := svc.identity.ResetTwoFactorLocal(ctx, email); err != nil {
					return err
				}
				fmt.Fprintln(c.OutOrStdout(), "已关闭这个账号的两步验证，下次登录只要口令；登录后可在「账号安全」重新开启")
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&email, "email", "", "账号邮箱")
	return cmd
}
