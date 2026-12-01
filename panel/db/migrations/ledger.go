package migrations

// 迁移账表（RUNBOOK 第 23 章）。goose 的 goose_db_version 只记执行过哪些版本号，不记内容：别人自己构建的程序在库上
// 跑过同号、内容不同的迁移后，号对得上，表结构却不是本项目的，goose 会把它当成已执行跳过，或用本项目的 Down 去退它。
//
// 账表 pandora_migrations.ledger 是迁移执行器自己的元数据，和 goose_db_version 同一类：由这里幂等地建（不走 goose 迁移，
// 也不是 AutoMigrate；以后改它的结构同样在这里幂等地做），schema 与表的属主都是跑迁移的角色。放在专用 schema 里：运行角色
// 没有这个 schema 的 USAGE，configure-app-role.sql（含回滚时换回的旧版）只给 public 下的表授权，碰不到它。
// 每次 up / down 执行完，把 goose 这次真正执行的行（goose 行 id、版本、tstamp 三样当键，三样都对上才算同一次执行）与这一版
// 迁移的文件名、sha256 记进去。下一次 up / down / verify 先拿库里每一条已执行的 goose 行对账：
//   - 版本不在这一版的清单里、或账上的文件名与 sha256 和清单不同：拒绝，确认变量也放不过；
//   - 没有账行（P4b 之前的程序或别人的程序执行的，或退回去之后被别的程序重跑过）：要运维按第 23 章只读核对后，把
//     PANDORA_MIGRATIONS_VERIFIED 设成库里已执行的最高版本才放行，并以 how=confirmed 补记；
//   - 账上有、goose 里已没有的行（被退掉的）：核对时不看，下一次 up / down 时清掉。
// 整个过程（建表、核对、goose、记账）持有 goose 的会话锁，两个迁移不会交错；等锁有上限，等不到报错、不算通过。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pressly/goose/v3"
	"go.uber.org/zap"
)

// lockID 与 goose 缺省的会话锁同号（lock.DefaultLockID，"goose" 的 crc），带会话锁的 goose 程序与本执行器互斥。
// goose 本身不再取锁（provider 没开 WithSessionLocker），否则同一个号在另一条连接上会等自己。
const lockID int64 = 4097083626

// ledgerSchema 是账表所在的 schema；账表的用例换成各自的（ledger_test.go），与 source 同理。
var ledgerSchema = "pandora_migrations"

// 等迁移锁的上限：up / down 与 goose 自带的会话锁同为 5 分钟；verify 在停服之前跑，等 30 秒就报错，不让部署脚本挂住。
var (
	runLockWait    = 5 * time.Minute
	verifyLockWait = 30 * time.Second
)

// ledgerSQL 把语句里的 {L} 换成账表的全名。
func ledgerSQL(q string) string { return strings.ReplaceAll(q, "{L}", ledgerSchema+".ledger") }

// Problem 的种类。
const (
	ProblemUnknown    = "unknown"    // 库里执行过、这一版清单里没有的版本
	ProblemDiffers    = "differs"    // 账上记的文件名或 sha256 与这一版不同
	ProblemUnrecorded = "unrecorded" // 没有账行
)

// Problem 是库里一条对不上的已执行 goose 行。
type Problem struct {
	Kind    string
	GooseID int64
	Version int64
	Tstamp  string // goose_db_version.tstamp，原样文字
	File    string // 这一版清单里的文件名；ProblemUnknown 时为空
	SHA256  string
	// 账上记的（ProblemDiffers）
	LedgerFile, LedgerSHA256 string
}

// Report 是一次对账的结果。
type Report struct {
	DBVersion int64 // 库里已执行的最高版本（不受 upto 限制）
	Latest    int64 // 这一版清单里最高的版本
	Problems  []Problem
}

// 结论
const (
	ResultOK                = "ok"
	ResultNeedsConfirmation = "needs-confirmation"
	ResultMismatch          = "mismatch"
)

// Result 按运维给的确认值（PANDORA_MIGRATIONS_VERIFIED，0 表示没设）给出结论：有 unknown 或 differs 就是 mismatch；
// 只有 unrecorded 时，确认值等于库里的最高版本才 ok。
func (r *Report) Result(confirmed int64) string {
	unrecorded := false
	for _, p := range r.Problems {
		if p.Kind != ProblemUnrecorded {
			return ResultMismatch
		}
		unrecorded = true
	}
	if unrecorded && confirmed != r.DBVersion {
		return ResultNeedsConfirmation
	}
	return ResultOK
}

// Describe 逐行写出对不上的 goose 行与该怎么办，给 migrate verify 打印、给 up / down 的拒绝错误用。
func (r *Report) Describe(confirmed int64) string {
	var b strings.Builder
	for _, p := range r.Problems {
		fmt.Fprintf(&b, "  版本 %d（goose 行 id %d，执行于 %s）：", p.Version, p.GooseID, p.Tstamp)
		switch p.Kind {
		case ProblemUnknown:
			b.WriteString("这一版的迁移里没有这个版本（库比这一版新，或是别的程序执行的迁移）\n")
		case ProblemDiffers:
			fmt.Fprintf(&b, "账上记的是 %s sha256:%.12s，这一版是 %s sha256:%.12s\n", p.LedgerFile, p.LedgerSHA256, p.File, p.SHA256)
		default:
			fmt.Fprintf(&b, "没有账（不是本项目带账表的程序执行的），这一版是 %s\n", p.File)
		}
	}
	for _, p := range r.Problems {
		if p.Kind == ProblemUnknown && p.Version > r.Latest {
			fmt.Fprintf(&b, "库里的迁移已到 %d，这一版只到 %d：回到旧版用 upgrade.sh install，它先用认识这些迁移的程序退迁移（RUNBOOK 第 21 章）\n",
				r.DBVersion, r.Latest)
			break
		}
	}
	switch r.Result(confirmed) {
	case ResultMismatch:
		b.WriteString("库里已执行的迁移与这一版不是同一批。先查 goose_db_version 与对方的迁移原文，由维护者决定顺延还是收编；" +
			"不要手工改 goose_db_version（RUNBOOK 第 23 章）。确认变量放不过这种情况\n")
	case ResultNeedsConfirmation:
		fmt.Fprintf(&b, "这些迁移没有账，没法证明它们与这一版是同一批。按 RUNBOOK 第 23 章只读核对表结构，确认是同一批后设 "+
			"PANDORA_MIGRATIONS_VERIFIED=%d 重跑", r.DBVersion)
		if confirmed != 0 {
			fmt.Fprintf(&b, "（现在设的是 %d，不等于库里已执行的最高版本 %d）", confirmed, r.DBVersion)
		}
		b.WriteString("\n")
	default:
		if len(r.Problems) > 0 {
			fmt.Fprintf(&b, "按 PANDORA_MIGRATIONS_VERIFIED=%d 放行上面没有账的迁移；执行 up / down 时补记为 confirmed\n", confirmed)
		}
	}
	return b.String()
}

// RefusedError 是 up / down 因对账没过而什么都没做。
type RefusedError struct {
	Report    *Report
	Confirmed int64
}

func (e *RefusedError) Error() string {
	return "迁移对账没过，什么都没执行：\n" + strings.TrimSuffix(e.Report.Describe(e.Confirmed), "\n")
}

// Verify 只读地对账：库里已执行的、版本不大于 upto 的每一条 goose 行（upto <= 0 时全部）都要在账上、且与这一版清单相同。
// 不建账表：账表还不存在时每一条都是没有账。
func Verify(ctx context.Context, db *sql.DB, upto int64) (*Report, error) {
	var rep *Report
	err := withLock(ctx, db, verifyLockWait, func(conn *sql.Conn) error {
		var err error
		rep, err = check(ctx, conn, upto)
		return err
	})
	return rep, err
}

// Up 对账后执行全部未执行的迁移。confirmed 是 PANDORA_MIGRATIONS_VERIFIED（0 表示没设）。
func Up(ctx context.Context, db *sql.DB, confirmed int64) error {
	return run(ctx, db, confirmed, func(p *goose.Provider) ([]*goose.MigrationResult, error) { return p.Up(ctx) })
}

// DownOne 对账后回退最近执行的一个迁移。
func DownOne(ctx context.Context, db *sql.DB, confirmed int64) error {
	return run(ctx, db, confirmed, func(p *goose.Provider) ([]*goose.MigrationResult, error) {
		r, err := p.Down(ctx)
		if r == nil {
			return nil, err
		}
		return []*goose.MigrationResult{r}, err
	})
}

// DownTo 对账后把迁移退到 target（不含）之上的全部，一次对账、一次持锁做完。
func DownTo(ctx context.Context, db *sql.DB, target, confirmed int64) error {
	return run(ctx, db, confirmed, func(p *goose.Provider) ([]*goose.MigrationResult, error) { return p.DownTo(ctx, target) })
}

func run(ctx context.Context, db *sql.DB, confirmed int64, migrate func(*goose.Provider) ([]*goose.MigrationResult, error)) error {
	return withLock(ctx, db, runLockWait, func(conn *sql.Conn) error {
		if err := ensureLedger(ctx, conn); err != nil {
			return fmt.Errorf("建迁移账表: %w", err)
		}
		rep, err := check(ctx, conn, 0)
		if err != nil {
			return err
		}
		if rep.Result(confirmed) != ResultOK {
			return &RefusedError{Report: rep, Confirmed: confirmed}
		}
		// 确认过的先补记：之后 goose 中途失败，这些行也已经有账
		if err := recordConfirmed(ctx, conn, rep, confirmed); err != nil {
			return fmt.Errorf("补记确认过的迁移: %w", err)
		}
		p, err := provider(db)
		if err != nil {
			return err
		}
		results, runErr := migrate(p)
		var partial *goose.PartialError
		if errors.As(runErr, &partial) {
			results = partial.Applied
		}
		if err := recordRun(ctx, conn, results); err != nil {
			return errors.Join(runErr, fmt.Errorf("迁移执行了，账没记上（下一次要按 RUNBOOK 第 23 章确认）: %w", err))
		}
		return runErr
	})
}

// withLock 在一条专用连接上持 goose 的会话锁做 fn，最多等 wait。goose 自己用连接池里的别的连接执行迁移。
func withLock(ctx context.Context, db *sql.DB, wait time.Duration, fn func(*sql.Conn) error) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(wait)
	for {
		var got bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, lockID).Scan(&got); err != nil {
			return fmt.Errorf("取迁移锁: %w", err)
		}
		if got {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等了 %s 没拿到迁移锁（goose 会话锁 %d）：另一个 pandora migrate 或 goose 正在跑，等它结束再来", wait, lockID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	defer func() {
		// ctx 可能已取消：用新的 ctx 放锁；放不掉时连接随 Close 断开，锁跟着会话释放
		if _, uerr := conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, lockID); uerr != nil && err == nil {
			err = fmt.Errorf("放迁移锁: %w", uerr)
		}
	}()
	return fn(conn)
}

// ensureLedger 幂等地建账表所在的 schema 与账表并收回别人的权限，同一个事务。表结构以后要改，也在这里幂等地改。
// 属主由 check 核（verify 也核）。
func ensureLedger(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{
		`CREATE SCHEMA IF NOT EXISTS ` + ledgerSchema,
		`REVOKE ALL ON SCHEMA ` + ledgerSchema + ` FROM PUBLIC`,
		`CREATE TABLE IF NOT EXISTS {L} (
			goose_id    bigint      NOT NULL,
			version_id  bigint      NOT NULL CHECK (version_id > 0),
			tstamp      timestamp   NOT NULL,
			file        text        NOT NULL CHECK (file ~ '^[0-9]+_[A-Za-z0-9_.-]+\.sql$'),
			sha256      text        NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
			how         text        NOT NULL CHECK (how IN ('applied', 'confirmed')),
			recorded_at timestamptz NOT NULL DEFAULT now(),
			PRIMARY KEY (goose_id, version_id, tstamp)
		)`,
		`COMMENT ON TABLE {L} IS '迁移账表：goose 每一行执行记录对应的迁移文件名与 sha256，由 pandora migrate 维护（RUNBOOK 第 23 章）'`,
		`REVOKE ALL ON {L} FROM PUBLIC`,
		`DO $$ BEGIN
			IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pandora_app') THEN
				REVOKE ALL ON SCHEMA ` + ledgerSchema + ` FROM pandora_app;
				REVOKE ALL ON {L} FROM pandora_app;
			END IF;
		END $$`,
	} {
		if _, err := tx.ExecContext(ctx, ledgerSQL(q)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// check 对账。goose 表或账表还不存在时按空表算。
func check(ctx context.Context, conn *sql.Conn, upto int64) (*Report, error) {
	manifest, err := Manifest()
	if err != nil {
		return nil, err
	}
	rep := &Report{}
	byVersion := make(map[int64]ManifestEntry, len(manifest))
	for _, e := range manifest {
		byVersion[e.Version] = e
		rep.Latest = max(rep.Latest, e.Version)
	}
	var hasGoose, hasLedger bool
	// 账表存在时，schema 与表的属主都要是跑迁移的角色（同 goose_db_version）：别的角色预先建好的同名对象不认
	var ownedBySelf sql.NullBool
	if err := conn.QueryRowContext(ctx, ledgerSQL(`SELECT to_regclass('goose_db_version') IS NOT NULL,
		to_regclass('{L}') IS NOT NULL,
		(SELECT n.nspowner = r.oid AND c.relowner = r.oid
		   FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_roles r ON r.rolname = current_user
		  WHERE c.oid = to_regclass('{L}'))`)).Scan(&hasGoose, &hasLedger, &ownedBySelf); err != nil {
		return nil, fmt.Errorf("读迁移表: %w", err)
	}
	if hasLedger && !ownedBySelf.Bool {
		return nil, fmt.Errorf("账表 %s.ledger 或它的 schema 的属主不是跑迁移的角色：不是 pandora migrate 建的，不认（RUNBOOK 第 23 章）", ledgerSchema)
	}
	if !hasGoose {
		return rep, nil
	}
	q := `SELECT g.id, g.version_id, to_char(g.tstamp, 'YYYY-MM-DD HH24:MI:SS.US'), NULL::text, NULL::text
		FROM goose_db_version g WHERE g.is_applied AND g.version_id > 0 ORDER BY g.version_id, g.id`
	if hasLedger {
		q = `SELECT g.id, g.version_id, to_char(g.tstamp, 'YYYY-MM-DD HH24:MI:SS.US'), l.file, l.sha256
			FROM goose_db_version g
			LEFT JOIN {L} l ON l.goose_id = g.id AND l.version_id = g.version_id AND l.tstamp = g.tstamp
			WHERE g.is_applied AND g.version_id > 0 ORDER BY g.version_id, g.id`
	}
	rows, err := conn.QueryContext(ctx, ledgerSQL(q))
	if err != nil {
		return nil, fmt.Errorf("读 goose_db_version: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var p Problem
		var file, sum sql.NullString
		if err := rows.Scan(&p.GooseID, &p.Version, &p.Tstamp, &file, &sum); err != nil {
			return nil, err
		}
		rep.DBVersion = max(rep.DBVersion, p.Version)
		if upto > 0 && p.Version > upto {
			continue
		}
		e, ok := byVersion[p.Version]
		p.File, p.SHA256 = e.File, e.SHA256
		switch {
		case !ok:
			p.Kind = ProblemUnknown
		case !file.Valid:
			p.Kind = ProblemUnrecorded
		case file.String != e.File || sum.String != e.SHA256:
			p.Kind, p.LedgerFile, p.LedgerSHA256 = ProblemDiffers, file.String, sum.String
		default:
			continue
		}
		rep.Problems = append(rep.Problems, p)
	}
	return rep, rows.Err()
}

// recordConfirmed 把运维确认过的、没有账的行以 how=confirmed 补记，并留一条日志：谁放的、哪几行、补记成什么。
func recordConfirmed(ctx context.Context, conn *sql.Conn, rep *Report, confirmed int64) error {
	if len(rep.Problems) == 0 {
		return nil
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var dbRole string
	if err := tx.QueryRowContext(ctx, `SELECT session_user`).Scan(&dbRole); err != nil {
		return err
	}
	rows := make([]string, 0, len(rep.Problems))
	for _, p := range rep.Problems {
		if _, err := tx.ExecContext(ctx, ledgerSQL(`INSERT INTO {L} (goose_id, version_id, tstamp, file, sha256, how)
			SELECT id, version_id, tstamp, $3, $4, 'confirmed' FROM goose_db_version WHERE id = $1 AND version_id = $2 AND is_applied
			ON CONFLICT DO NOTHING`), p.GooseID, p.Version, p.File, p.SHA256); err != nil {
			return err
		}
		rows = append(rows, fmt.Sprintf("%d(id %d, %s)=%s sha256:%.12s", p.Version, p.GooseID, p.Tstamp, p.File, p.SHA256))
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	zap.L().Warn("按 PANDORA_MIGRATIONS_VERIFIED 补记没有账的迁移为 confirmed（RUNBOOK 第 23 章）",
		zap.Int64("verified", confirmed), zap.String("db_role", dbRole), zap.Strings("rows", rows))
	return nil
}

// recordRun 记下 goose 这次执行的结果：up 的每个版本记一行 applied（取这个版本最新的那条 goose 行），再清掉 goose 里
// 已经没有的账行（被退掉的、被别的程序退掉重跑过的）。
func recordRun(ctx context.Context, conn *sql.Conn, results []*goose.MigrationResult) error {
	manifest, err := Manifest()
	if err != nil {
		return err
	}
	byVersion := make(map[int64]ManifestEntry, len(manifest))
	for _, e := range manifest {
		byVersion[e.Version] = e
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, r := range results {
		if r == nil || r.Error != nil || r.Direction != "up" {
			continue
		}
		e, ok := byVersion[r.Source.Version]
		if !ok {
			return fmt.Errorf("goose 执行了清单里没有的版本 %d", r.Source.Version)
		}
		if _, err := tx.ExecContext(ctx, ledgerSQL(`INSERT INTO {L} (goose_id, version_id, tstamp, file, sha256, how)
			SELECT id, version_id, tstamp, $2, $3, 'applied' FROM goose_db_version WHERE version_id = $1 AND is_applied
			ORDER BY id DESC LIMIT 1
			ON CONFLICT DO NOTHING`), e.Version, e.File, e.SHA256); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, ledgerSQL(`DELETE FROM {L} l WHERE NOT EXISTS (
		SELECT 1 FROM goose_db_version g
		WHERE g.id = l.goose_id AND g.version_id = l.version_id AND g.tstamp = l.tstamp AND g.is_applied)`)); err != nil {
		return err
	}
	return tx.Commit()
}
