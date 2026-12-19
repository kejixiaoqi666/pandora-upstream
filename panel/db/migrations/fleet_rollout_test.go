package migrations

import (
	"context"
	"strings"
	"testing"
)

// 00242 的两张表：种下的那一行缺省只判定、跟随新包、没有目标；约束挡住半截的目标、第二行与写错的模式；
// Down 后表都没了，再 Up 回到同样的缺省。整段在一个回滚的事务里做，不留痕迹。
func TestFleetRolloutMigration(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	transaction, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()
	source, err := files.ReadFile("00242_fleet_rollout.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(source), "-- +goose Down")
	if !ok {
		t.Fatal("missing down migration")
	}
	exec := func(step, q string, args ...any) {
		t.Helper()
		if _, err := transaction.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	// rejected 在保存点里执行，断言被库拒绝，外层事务照常可用。
	rejected := func(step, q string, args ...any) {
		t.Helper()
		exec(step, "SAVEPOINT rollout_sp")
		if _, err := transaction.ExecContext(ctx, q, args...); err == nil {
			t.Fatalf("%s：应被约束拒绝", step)
		}
		exec(step, "ROLLBACK TO SAVEPOINT rollout_sp")
	}
	seeded := func(step string) {
		t.Helper()
		var mode string
		var follow, noTarget bool
		var pilots, rows int
		if err := transaction.QueryRowContext(ctx, `SELECT mode, follow, cardinality(pilots),
			num_nulls(target_manifest_sha, target_version, target_serial, target_since) = 4, (SELECT count(*) FROM fleet_rollout)
			FROM fleet_rollout WHERE id = 1`).Scan(&mode, &follow, &pilots, &noTarget, &rows); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		// 缺省跟随：有新的节点版本就自己跟上，不要人再指定目标（xiaobai 12-19）
		if mode != "observe" || !follow || pilots != 0 || !noTarget || rows != 1 {
			t.Fatalf("%s：种下的行不对 mode=%s follow=%v pilots=%d 没有目标=%v 行数=%d", step, mode, follow, pilots, noTarget, rows)
		}
	}
	seeded("up")

	rejected("第二行", `INSERT INTO fleet_rollout (id) VALUES (2)`)
	rejected("写错的模式", `UPDATE fleet_rollout SET mode = 'auto'`)
	rejected("半截的目标", `UPDATE fleet_rollout SET target_version = 'v9', target_serial = 9`)
	rejected("大写的摘要", `UPDATE fleet_rollout SET target_manifest_sha = repeat('A', 64), target_version = 'v9', target_serial = 9, target_since = now()`)
	rejected("序号为 0", `UPDATE fleet_rollout SET target_manifest_sha = repeat('a', 64), target_version = 'v9', target_serial = 0, target_since = now()`)
	// on 留给下一步：库里收，程序这一版拒
	exec("完整的目标", `UPDATE fleet_rollout SET mode = 'on', target_manifest_sha = repeat('a', 64), target_version = 'v9', target_serial = 9, target_since = now()`)

	var server string
	if err := transaction.QueryRowContext(ctx, `INSERT INTO servers (name, status) VALUES ('mig-rollout', 'ready') RETURNING id`).Scan(&server); err != nil {
		t.Fatal(err)
	}
	rejected("空原因", `INSERT INTO fleet_rollout_excluded (server_id, reason) VALUES ($1, '')`, server)
	rejected("超长原因", `INSERT INTO fleet_rollout_excluded (server_id, reason) VALUES ($1, repeat('x', 201))`, server)
	rejected("不存在的服务器", `INSERT INTO fleet_rollout_excluded (server_id, reason) VALUES (uuidv7(), 'x')`)
	exec("暂不升", `INSERT INTO fleet_rollout_excluded (server_id, reason) VALUES ($1, repeat('原', 200))`, server)
	rejected("同一台两行", `INSERT INTO fleet_rollout_excluded (server_id, reason) VALUES ($1, 'x')`, server)

	exec("down", down)
	var left int
	if err := transaction.QueryRowContext(ctx, `SELECT count(*) FROM pg_class
		WHERE relnamespace = 'public'::regnamespace AND relname IN ('fleet_rollout', 'fleet_rollout_excluded')`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("Down 之后两张表应都删掉，还剩 %d 张", left)
	}
	exec("up again", up)
	seeded("up again")
}
