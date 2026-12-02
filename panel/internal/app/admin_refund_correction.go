package app

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

func newRefundCorrectionCmd(configPath *string) *cobra.Command {
	var refund, recovery string
	var apply bool
	cmd := &cobra.Command{Use: "correct-recovered-refund", Short: "核验并重分类已扣回的错误退款（默认只校验）", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		f, err := uuid.Parse(refund)
		if err != nil {
			return fmt.Errorf("原退款交易编号不合法")
		}
		r, err := uuid.Parse(recovery)
		if err != nil {
			return fmt.Errorf("余额扣回交易编号不合法")
		}
		return withServices(c.Context(), *configPath, func(ctx context.Context, svc *services) error {
			amount, err := svc.ledger.CorrectRecoveredRefund(ctx, f, r, apply)
			if err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "apply=%t amount=%s refund=%s recovery=%s\n", apply, amount.StringFixed(2), f, r)
			return nil
		})
	}}
	cmd.Flags().StringVar(&refund, "refund", "", "原退款交易 UUID")
	cmd.Flags().StringVar(&recovery, "recovery", "", "余额扣回交易 UUID")
	cmd.Flags().BoolVar(&apply, "apply", false, "确认追加内部科目补偿")
	return cmd
}
