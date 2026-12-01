package migrations

import (
	"context"
	"strings"
	"testing"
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

	// 只恢复了核心备份：2 小时前的键有、留档没有
	key("k-restored", "2 hours")
	exec(`SAVEPOINT restored`)
	_, err = tx.ExecContext(ctx, down)
	if err == nil || !strings.Contains(err.Error(), "node_traffic_report_keys") {
		t.Fatalf("恢复核心备份后的库应拒绝退回并说明原因，得 %v", err)
	}
	exec(`ROLLBACK TO SAVEPOINT restored`)
}
