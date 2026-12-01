package migrations

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// 00207：已在跑的库（有 7 天前的流量上报）升级后「流量上报留档」保持 31 天；只有近几天的上报（新装不久）照旧取代码缺省；
// 管理员存过的值不动。Down 只删本迁移种的那一行。在事务里执行 Up、Down 文本，结束回滚，不动维护库。
func TestRetentionKeepTrafficReportsOnUpgrade(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	source, err := files.ReadFile("00207_retention_keep_traffic_reports.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(source), "-- +goose Down")
	if !ok {
		t.Fatal("missing down migration")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	const key = "retention.traffic_reports_days"
	value := func() string {
		t.Helper()
		var v sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT value::text FROM settings WHERE key = $1`, key).Scan(&v)
		if err == sql.ErrNoRows {
			return "（没有行）"
		}
		if err != nil {
			t.Fatal(err)
		}
		return v.String
	}
	// 测试库上本迁移已经跑过：先确认没有行（空库不该种），各场景再从「没有行」开始
	exec(`DELETE FROM settings WHERE key = $1`, key)
	var server string
	if err := tx.QueryRowContext(ctx, `INSERT INTO servers (name) VALUES ('mig-retention-keep') RETURNING id`).Scan(&server); err != nil {
		t.Fatal(err)
	}
	report := func(id, age string) {
		exec(`INSERT INTO node_traffic_reports (server_id, report_id, received_at, entries, content_sha256, entry_count,
			upload_bytes, download_bytes, invalid_count, unlisted_count)
			VALUES ($1, $2, now() - $3::interval, '[]', decode(repeat('ab', 32), 'hex'), 0, 0, 0, 0, 0)`, server, id, age)
	}

	// 只有 6 天内的上报（新装不久的库）：不写，取代码缺省 7 天。6 天 23 小时那条钉住 7 天的界（界改成 6 天就红）
	exec(`SAVEPOINT fresh`)
	report("r-1h", "1 hour")
	report("r-6d23h", "6 days 23 hours")
	exec(up)
	if got := value(); got != "（没有行）" {
		t.Fatalf("只有 7 天内的上报时不该写，得 %s", got)
	}
	exec(`ROLLBACK TO SAVEPOINT fresh`)

	// 有 8 天前的上报（升级前在跑、留满 31 天的库）：种 31；Down 删掉它
	exec(`SAVEPOINT upgraded`)
	report("r-1h", "1 hour")
	report("r-8d", "8 days")
	exec(up)
	if got := value(); got != "31" {
		t.Fatalf("有 8 天前的上报应种 31，得 %s", got)
	}
	exec(down)
	if got := value(); got != "（没有行）" {
		t.Fatalf("Down 应删掉本迁移种的那一行，得 %s", got)
	}
	exec(`ROLLBACK TO SAVEPOINT upgraded`)

	// 管理员已经设过（后台写 updated_by）：Up 不覆盖；值恰好也是 31 的，Down 也不删
	for _, admin := range []string{"10", "31"} {
		exec(`SAVEPOINT admin`)
		report("r-8d", "8 days")
		exec(`INSERT INTO settings (key, value, updated_by) VALUES ($1, $2::jsonb, uuidv7())`, key, admin)
		exec(up)
		if got := value(); got != admin {
			t.Fatalf("管理员设的 %s 不该被改，得 %s", admin, got)
		}
		exec(down)
		if got := value(); got != admin {
			t.Fatalf("Down 不该删管理员设的 %s，得 %s", admin, got)
		}
		exec(`ROLLBACK TO SAVEPOINT admin`)
	}
}
