package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

// newGatewayHistoryCmd 的输入只从 stdin 读取，一行一条历史，不在 HTTP 开写入口。
func newGatewayHistoryCmd(configPath *string) *cobra.Command {
	var batchText, rollbackText string
	var apply bool
	cmd := &cobra.Command{
		Use:   "gateway-history",
		Short: "迁入旧系统网关历史（默认只校验，NDJSON 从 stdin 读入）",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if rollbackText != "" {
				if apply || batchText != "" {
					return errors.New("撤回不能与导入参数混用")
				}
				batch, err := uuid.Parse(rollbackText)
				if err != nil {
					return errors.New("撤回批次编号不合法")
				}
				return withServices(c.Context(), *configPath, func(ctx context.Context, svc *services) error {
					n, err := svc.security.RollbackGatewayHistory(ctx, batch)
					if err != nil {
						return err
					}
					return json.NewEncoder(c.OutOrStdout()).Encode(map[string]any{"batch_id": batch, "removed": n})
				})
			}
			batch, err := uuid.Parse(batchText)
			if err != nil {
				return errors.New("--batch 必须是 UUID；请给同一份导入保留同一个批次")
			}
			return withServices(c.Context(), *configPath, func(ctx context.Context, svc *services) error {
				scanner := bufio.NewScanner(c.InOrStdin())
				scanner.Buffer(make([]byte, 65536), 65536)
				chunk := []securitysvc.GatewayImportRow{}
				var added, existing int64
				flush := func() error {
					if len(chunk) == 0 {
						return nil
					}
					r, err := svc.security.ImportGatewayHistory(ctx, batch, chunk, apply)
					if err != nil {
						return err
					}
					added += r.Added
					existing += r.Existing
					chunk = nil
					return nil
				}
				line := 0
				for scanner.Scan() {
					line++
					var row securitysvc.GatewayImportRow
					dec := json.NewDecoder(strings.NewReader(scanner.Text()))
					dec.DisallowUnknownFields()
					if err := dec.Decode(&row); err != nil {
						return fmt.Errorf("第 %d 行历史格式不合法（此前完整批次可能已提交）", line)
					}
					var extra any
					if err := dec.Decode(&extra); err != io.EOF {
						return fmt.Errorf("第 %d 行只能包含一个对象", line)
					}
					chunk = append(chunk, row)
					if len(chunk) == 200 {
						if err := flush(); err != nil {
							return err
						}
					}
				}
				if err := scanner.Err(); err != nil {
					return errors.New("历史输入读取失败（此前完整批次可能已提交）")
				}
				if err := flush(); err != nil {
					return err
				}
				return json.NewEncoder(c.OutOrStdout()).Encode(map[string]any{"batch_id": batch, "apply": apply, "added": added, "existing": existing})
			})
		},
	}
	cmd.Flags().StringVar(&batchText, "batch", "", "导入批次 UUID")
	cmd.Flags().BoolVar(&apply, "apply", false, "确认写入，缺省只校验")
	cmd.Flags().StringVar(&rollbackText, "rollback-batch", "", "撤回明确的历史导入批次，保留审计")
	return cmd
}
