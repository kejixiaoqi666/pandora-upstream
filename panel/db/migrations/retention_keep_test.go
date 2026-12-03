package migrations

import (
	"context"
	"database/sql"
	"io/fs"
	"strings"
	"testing"
)

// 00211：已在跑的库（有 7 天前、没有问题的流量上报）升级后「流量上报留档」保持 31 天；只有近几天的上报（新装不久）、
// 或 7 天前的只剩有问题的上报（00200 起它们本来就留 31 天，跑过新程序的库里也有）照旧取代码缺省；管理员存过的值不动。
// Down 只删本迁移种的那一行。在事务里执行 Up、Down 文本，结束回滚，不动维护库。
func TestRetentionKeepTrafficReportsOnUpgrade(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	// 按名字找文件：迁移号与别的线撞号时会改（12-01 从 00207 顺延到 00209，12-02 再到 00211），名字不变
	names, err := fs.Glob(files, "*_retention_keep_traffic_reports.sql")
	if err != nil || len(names) != 1 {
		t.Fatalf("找迁移文件：%v %v", names, err)
	}
	source, err := files.ReadFile(names[0])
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
	// report 写一份上报；invalid、unlisted 是不合规条数与名单外条数，有一个不为 0 就是有问题的上报
	report := func(id, age string, invalid, unlisted int) {
		t.Helper()
		exec(`INSERT INTO node_traffic_reports (server_id, report_id, received_at, entries, content_sha256, entry_count,
			upload_bytes, download_bytes, invalid_count, unlisted_count)
			VALUES ($1, $2, now() - $3::interval, '[]', decode(repeat('ab', 32), 'hex'), $4::int + $5::int, 0, 0, $4, $5)`,
			server, id, age, invalid, unlisted)
	}

	// 只有 6 天内的上报（新装不久的库）：不写，取代码缺省 7 天。6 天 23 小时那条钉住 7 天的界（界改成 6 天就红）
	exec(`SAVEPOINT fresh`)
	report("r-1h", "1 hour", 0, 0)
	report("r-6d23h", "6 days 23 hours", 0, 0)
	exec(up)
	if got := value(); got != "（没有行）" {
		t.Fatalf("只有 7 天内的上报时不该写，得 %s", got)
	}
	exec(`ROLLBACK TO SAVEPOINT fresh`)

	// 7 天前的只有有问题的上报（已在新程序下清过一轮的库：00200 起有问题的上报不管设置都留 31 天）：不写。
	// 不合规、名单外各测一次，判定里漏掉任一列就红
	for _, c := range []struct {
		name              string
		invalid, unlisted int
	}{{"不合规", 1, 0}, {"名单外", 0, 1}} {
		exec(`SAVEPOINT problem`)
		report("r-20d", "20 days", c.invalid, c.unlisted)
		exec(up)
		if got := value(); got != "（没有行）" {
			t.Fatalf("7 天前只有%s的上报时不该写，得 %s", c.name, got)
		}
		exec(`ROLLBACK TO SAVEPOINT problem`)
	}

	// 有 8 天前没有问题的上报（升级前在跑、留满 31 天的库）：种 31，旁边有问题的上报不影响；Down 删掉它
	exec(`SAVEPOINT upgraded`)
	report("r-1h", "1 hour", 0, 0)
	report("r-20d", "20 days", 1, 1)
	report("r-8d", "8 days", 0, 0)
	exec(up)
	if got := value(); got != "31" {
		t.Fatalf("有 8 天前没有问题的上报应种 31，得 %s", got)
	}
	exec(down)
	if got := value(); got != "（没有行）" {
		t.Fatalf("Down 应删掉本迁移种的那一行，得 %s", got)
	}
	exec(`ROLLBACK TO SAVEPOINT upgraded`)

	// 管理员已经设过（后台写 updated_by）：Up 不覆盖；值恰好也是 31 的，Down 也不删
	for _, admin := range []string{"10", "31"} {
		exec(`SAVEPOINT admin`)
		report("r-8d", "8 days", 0, 0)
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

	// Down 的「值仍是 31」：updated_by 同样为空、值不是 31 的行（不是本迁移种的值）留着，Down 只认 updated_by 就红
	exec(`SAVEPOINT other`)
	exec(`INSERT INTO settings (key, value) VALUES ($1, '10'::jsonb)`, key)
	exec(down)
	if got := value(); got != "10" {
		t.Fatalf("Down 只该删值为 31 的那一行，值 10 的得 %s", got)
	}
	exec(`ROLLBACK TO SAVEPOINT other`)
}
