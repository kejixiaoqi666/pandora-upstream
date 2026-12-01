package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"text/tabwriter"

	migrations "github.com/aegispanel/aegis/db/migrations"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/spf13/cobra"
)

func newMigrateCmd(configPath *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "数据库迁移（goose SQL）",
	}
	cmd.AddCommand(newMigrateUpCmd(configPath))
	cmd.AddCommand(newMigrateDownCmd(configPath))
	cmd.AddCommand(newMigrateStatusCmd(configPath))
	cmd.AddCommand(newMigrateVerifyCmd(configPath))
	cmd.AddCommand(newMigrateManifestCmd())
	return cmd
}

// migrate manifest 打印内嵌迁移的清单，每行「版本 文件名 sha256」、按版本升序。只读：不读配置、不连库。
// 发布包随附它的输出 deploy/MIGRATE-MANIFEST，install.sh 核对两者一致（发布包与程序是同一份，RUNBOOK 第 23 章）；
// 行格式是契约，改了要同步 build-release.sh 与 install-lib.sh。
func newMigrateManifestCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "manifest",
		Short: "打印内嵌迁移的清单（版本 文件名 sha256），不连库",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			entries, err := migrations.Manifest()
			if err != nil {
				return fmt.Errorf("读迁移清单: %w", err)
			}
			w := cmd.OutOrStdout()
			for _, e := range entries {
				if _, err := fmt.Fprintf(w, "%d %s %s\n", e.Version, e.File, e.SHA256); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// migrationsVerified 读运维的确认 PANDORA_MIGRATIONS_VERIFIED（RUNBOOK 第 23 章）：没设是 0；设了必须是正整数，
// 等于库里已执行的最高版本时放行没有账的迁移。它是一次性的人工确认，不进配置文件。
func migrationsVerified() (int64, error) {
	raw := os.Getenv("PANDORA_MIGRATIONS_VERIFIED")
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("PANDORA_MIGRATIONS_VERIFIED=%q 不是正整数（要设成库里已执行的最高迁移版本）", raw)
	}
	return v, nil
}

// 对账结论的退出码：needs-confirmation 3、mismatch 4（其余错误 1）。verify 与 up / down 的拒绝同一套
func ledgerExit(err error) error {
	var refused *migrations.RefusedError
	if !errors.As(err, &refused) {
		return err
	}
	code := exitMigrationsNeedConfirmation
	if refused.Report.Result(refused.Confirmed) == migrations.ResultMismatch {
		code = exitMigrationsMismatch
	}
	return &exitCodeError{code: code, msg: err.Error()}
}

const (
	exitMigrationsNeedConfirmation = 3
	exitMigrationsMismatch         = 4
)

func newMigrateUpCmd(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "up",
		Short: "对账后执行全部待执行的迁移",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			confirmed, err := migrationsVerified()
			if err != nil {
				return err
			}
			db, closeFn, err := openMigrationDB(cmd.Context(), *configPath)
			if err != nil {
				return err
			}
			defer closeFn()
			if err := migrations.Up(cmd.Context(), db, confirmed); err != nil {
				return ledgerExit(fmt.Errorf("迁移 up: %w", err))
			}
			return nil
		},
	}
}

func newMigrateDownCmd(configPath *string) *cobra.Command {
	var to int64
	cmd := &cobra.Command{
		Use:   "down",
		Short: "对账后回退一个迁移版本；--to N 一次退到 N（不含 N 本身）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			confirmed, err := migrationsVerified()
			if err != nil {
				return err
			}
			db, closeFn, err := openMigrationDB(cmd.Context(), *configPath)
			if err != nil {
				return err
			}
			defer closeFn()
			if cmd.Flags().Changed("to") {
				if to < 0 {
					return fmt.Errorf("--to 不能是负数")
				}
				err = migrations.DownTo(cmd.Context(), db, to, confirmed)
			} else {
				err = migrations.DownOne(cmd.Context(), db, confirmed)
			}
			if err != nil {
				return ledgerExit(fmt.Errorf("迁移 down: %w", err))
			}
			return nil
		},
	}
	cmd.Flags().Int64Var(&to, "to", 0, "退到这个版本（它本身保留）")
	return cmd
}

// verifyOutput 是 migrate verify 打印的全文与它的退出码（见 newMigrateVerifyCmd）。
func verifyOutput(rep *migrations.Report, confirmed int64) (string, error) {
	result := rep.Result(confirmed)
	line := result
	if result == migrations.ResultNeedsConfirmation {
		line = fmt.Sprintf("%s %d", result, rep.DBVersion)
	}
	out := fmt.Sprintf("%sverify-result: %s\n", rep.Describe(confirmed), line)
	switch result {
	case migrations.ResultMismatch:
		return out, &exitCodeError{code: exitMigrationsMismatch, msg: "迁移对账：库里已执行的迁移与本程序不是同一批"}
	case migrations.ResultNeedsConfirmation:
		return out, &exitCodeError{code: exitMigrationsNeedConfirmation, msg: "迁移对账：有没有账的迁移，要按 RUNBOOK 第 23 章确认"}
	}
	return out, nil
}

// migrate verify 只读地对账（RUNBOOK 第 23 章）：库里已执行的每一条迁移（--upto N 时只看号不大于 N 的）都要在账表上、
// 且与本程序内嵌的是同一份。先逐行打印对不上的，最后一行固定是「verify-result: ok」「verify-result: needs-confirmation <V>」
// 或「verify-result: mismatch」，退出码 0 / 3 / 4。部署脚本只认这一行：不认识 verify 的旧程序打印帮助、退 0，没有这一行。
// 行格式是 install-lib.sh 与 upgrade.sh 的契约。
func newMigrateVerifyCmd(configPath *string) *cobra.Command {
	var upto int64
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "只读对账：库里已执行的迁移是不是本程序的同一批（最后一行 verify-result: …）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			confirmed, err := migrationsVerified()
			if err != nil {
				return err
			}
			if upto < 0 {
				return fmt.Errorf("--upto 不能是负数")
			}
			db, closeFn, err := openMigrationDB(cmd.Context(), *configPath)
			if err != nil {
				return err
			}
			defer closeFn()
			rep, err := migrations.Verify(cmd.Context(), db, upto)
			if err != nil {
				return fmt.Errorf("迁移对账: %w", err)
			}
			out, verr := verifyOutput(rep, confirmed)
			if _, err := fmt.Fprint(cmd.OutOrStdout(), out); err != nil {
				return err
			}
			return verr
		},
	}
	cmd.Flags().Int64Var(&upto, "upto", 0, "只对号不大于 N 的已执行迁移（0 为全部）")
	return cmd
}

func newMigrateStatusCmd(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "列出迁移版本与执行状态",
		RunE: func(cmd *cobra.Command, args []string) error {
			db, closeFn, err := openMigrationDB(cmd.Context(), *configPath)
			if err != nil {
				return err
			}
			defer closeFn()
			versions, err := migrations.Status(cmd.Context(), db)
			if err != nil {
				return fmt.Errorf("查询迁移状态: %w", err)
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "版本\t名字\t已执行")
			for _, v := range versions {
				applied := "否"
				if v.Applied {
					applied = "是"
				}
				fmt.Fprintf(w, "%d\t%s\t%s\n", v.Version, v.Name, applied)
			}
			return w.Flush()
		},
	}
}

func openMigrationDB(ctx context.Context, configPath string) (*sql.DB, func(), error) {
	cfg, _, err := loadBase(configPath)
	if err != nil {
		return nil, nil, err
	}
	dsn := cfg.Database.MigrationURL.Reveal()
	if dsn == "" {
		return nil, nil, fmt.Errorf("迁移需要 PANDORA_DATABASE_MIGRATION_URL")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("打开迁移数据库: %w", err)
	}
	closeFn := func() { _ = db.Close() }
	if err := db.PingContext(ctx); err != nil {
		closeFn()
		return nil, nil, fmt.Errorf("连接迁移数据库: %w", err)
	}
	return db, closeFn, nil
}
