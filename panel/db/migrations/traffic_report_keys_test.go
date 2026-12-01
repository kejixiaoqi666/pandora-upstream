package migrations

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// 00202 的 Down 删去重键表之前先看有没有「3 天内、却没有对应留档」的键：那是只恢复了核心备份的库
// （留档表只备结构，恢复后是空的），这时退回旧版本，去重只剩空的留档表，节点 48 小时内重发的同一份会再扣一次。
// 有就拒绝回退；正常库（键都有留档，或没留档的键已过 3 天）照常退。在事务里执行 Down 文本，结束回滚，不动维护库。
func TestTrafficReportKeysDownGuard(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	source, err := files.ReadFile("00202_traffic_report_keys.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, down, ok := strings.Cut(string(source), "-- +goose Down")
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
	var server string
	if err := tx.QueryRowContext(ctx, `INSERT INTO servers (name) VALUES ('mig-report-keys') RETURNING id`).Scan(&server); err != nil {
		t.Fatal(err)
	}
	key := func(id, age string) {
		exec(`INSERT INTO node_traffic_report_keys (server_id, report_id, received_at, content_sha256)
			VALUES ($1, $2, now() - $3::interval, decode(repeat('ab', 32), 'hex'))`, server, id, age)
	}
	archive := func(id, age string) {
		exec(`INSERT INTO node_traffic_reports (server_id, report_id, received_at, entries, content_sha256, entry_count,
			upload_bytes, download_bytes, invalid_count, unlisted_count)
			VALUES ($1, $2, now() - $3::interval, '[]', decode(repeat('ab', 32), 'hex'), 0, 0, 0, 0, 0)`, server, id, age)
	}

	// 正常库：3 天内的键都有留档；没有留档的键已过 3 天（节点不会再重发它）
	key("k-recent", "1 hour")
	archive("k-recent", "1 hour")
	key("k-old-orphan", "4 days")
	exec(`SAVEPOINT normal`)
	if _, err := tx.ExecContext(ctx, down); err != nil {
		t.Fatalf("正常库应能退回：%v", err)
	}
	exec(`ROLLBACK TO SAVEPOINT normal`)

	// 只恢复了核心备份：键有、留档没有，就该拒绝。60 小时前的那条把 3 天的窗口钉住（缩到 2 天就红）；
	// 47 小时前的那条还在节点 48 小时的重发时限里。各在自己的保存点里插、测完撤掉，互不遮挡
	for _, c := range []struct{ id, age string }{{"k-restored-60h", "60 hours"}, {"k-restored-47h", "47 hours"}} {
		exec(`SAVEPOINT orphan`)
		key(c.id, c.age)
		_, err = tx.ExecContext(ctx, down)
		if err == nil || !strings.Contains(err.Error(), "node_traffic_report_keys") {
			t.Fatalf("恢复核心备份后（%s 前的键没有留档）应拒绝退回，得 %v", c.age, err)
		}
		exec(`ROLLBACK TO SAVEPOINT orphan`)
	}

	// 再来一条 2 小时前的：最早能退的时间按最新一条算（满 3 天，向上取整到分钟、UTC），写在错误正文里。
	// pandora migrate down 只打印正文和 SQLSTATE、不打印 HINT，时间放在 HINT 里运维看不到。
	newest := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	exec(`INSERT INTO node_traffic_report_keys (server_id, report_id, received_at, content_sha256)
		VALUES ($1, 'k-restored-2h', $2, decode(repeat('ab', 32), 'hex'))`, server, newest)
	exec(`SAVEPOINT restored`)
	exec(`SET LOCAL TimeZone = 'Asia/Shanghai'`) // 会话时区不是 UTC 时也按 UTC 写
	_, err = tx.ExecContext(ctx, down)
	want := newest.Add(72*time.Hour).Truncate(time.Minute).Add(time.Minute).Format("2006-01-02 15:04") + " UTC"
	if err == nil || !strings.Contains(err.Error(), "1 条") || !strings.Contains(err.Error(), want) {
		t.Fatalf("应拒绝退回，正文写明 1 条与最早能退的时间 %s，得 %v", want, err)
	}
	exec(`ROLLBACK TO SAVEPOINT restored`)

	// RUNBOOK 第 22 章「补空留档」：给 3 天内没有留档的键补一条空留档（摘要照抄键），之后能退回，
	// 旧版本按留档认出这些编号、不再扣；再 up 时键从留档回填回来
	runbook, err := os.ReadFile("../../deploy/RUNBOOK.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(runbook), fillEmptyArchive) {
		t.Fatal("RUNBOOK 第 22 章「补空留档」的 SQL 应与 fillEmptyArchive 逐字相同")
	}
	exec(fillEmptyArchive)
	if _, err := tx.ExecContext(ctx, down); err != nil {
		t.Fatalf("补空留档后应能退回：%v", err)
	}
}

// fillEmptyArchive 与 RUNBOOK 第 22 章「补空留档」的 SQL 逐字相同（用例核对），改一边要改另一边。
const fillEmptyArchive = `INSERT INTO node_traffic_reports (server_id, report_id, received_at, entries, content_sha256,
       entry_count, upload_bytes, download_bytes, invalid_count, unlisted_count)
SELECT k.server_id, k.report_id, k.received_at, '[]', k.content_sha256, 0, 0, 0, 0, 0
  FROM node_traffic_report_keys k
 WHERE k.received_at >= now() - interval '3 days'
   AND NOT EXISTS (SELECT 1 FROM node_traffic_reports a
                    WHERE a.server_id = k.server_id AND a.report_id = k.report_id);`
