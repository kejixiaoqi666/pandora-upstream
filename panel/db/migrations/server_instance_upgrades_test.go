package migrations

import (
	"context"
	"strings"
	"testing"
)

// 00226 把在线升级任务搬到按机器的新表：先退回 00226 在旧表 server_upgrades 里造存量，Up 后核对任务原样复制（id 不变，
// 在途任务的回报才对得上）、挂到主实例，没有主实例行的挂最早接入的那台，一台机器都没有的不复制；旧表原样留着。
func TestServerInstanceUpgradesCopy(t *testing.T) {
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
	source, err := files.ReadFile("00226_server_instance_upgrades.sql")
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
	server := func(name string) string {
		t.Helper()
		var id string
		if err := transaction.QueryRowContext(ctx, `INSERT INTO servers (name, status) VALUES ($1, 'ready') RETURNING id`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	instance := func(serverID, id, createdAt string) string {
		t.Helper()
		var got string
		if err := transaction.QueryRowContext(ctx, `INSERT INTO server_instances (id, server_id, created_at) VALUES (COALESCE($2::uuid, uuidv7()), $1, $3) RETURNING id`,
			serverID, nullable(id), createdAt).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	job := func(serverID, status string) string {
		t.Helper()
		var id string
		if err := transaction.QueryRowContext(ctx, `INSERT INTO server_upgrades (server_id, target_version, target_serial, target_sha256, status, finished_at, deadline_at)
			VALUES ($1, 'v9', 9, repeat('b', 64), $2, CASE WHEN $2 = 'sent' THEN NULL ELSE now() END, now() + interval '10 minutes') RETURNING id`,
			serverID, status).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	exec("down", down)

	// 有主实例的服务器：主实例接入得比另一台晚，任务仍挂主实例
	withMain := server("mig-upg-main")
	instance(withMain, "", "2026-01-01T00:00:00Z")
	instance(withMain, withMain, "2026-02-01T00:00:00Z")
	// 没有主实例行的：挂最早接入的那台
	noMain := server("mig-upg-nomain")
	instance(noMain, "", "2026-03-01T00:00:00Z")
	earliest := instance(noMain, "", "2026-01-15T00:00:00Z")
	// 一台机器都没有的：不复制
	bare := server("mig-upg-bare")

	open := job(withMain, "sent")
	done := job(noMain, "succeeded")
	job(bare, "succeeded")
	exec("up", up)

	want := map[string]struct{ server, instance, status string }{
		open: {withMain, withMain, "sent"},
		done: {noMain, earliest, "succeeded"},
	}
	rows, err := transaction.QueryContext(ctx, `SELECT id, server_id, instance_id, status FROM server_instance_upgrades WHERE server_id IN ($1, $2, $3)`,
		withMain, noMain, bare)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		var id, srv, inst, status string
		if err := rows.Scan(&id, &srv, &inst, &status); err != nil {
			t.Fatal(err)
		}
		w, ok := want[id]
		if !ok || w.server != srv || w.instance != inst || w.status != status {
			t.Fatalf("复制出的任务不对：%s %s %s %s，期望 %+v", id, srv, inst, status, w)
		}
		n++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n != len(want) {
		t.Fatalf("复制出 %d 条任务，期望 %d", n, len(want))
	}
	var old int
	if err := transaction.QueryRowContext(ctx, `SELECT count(*) FROM server_upgrades WHERE server_id IN ($1, $2, $3)`, withMain, noMain, bare).Scan(&old); err != nil || old != 3 {
		t.Fatalf("旧表应原样留着 3 条，得到 %d（%v）", old, err)
	}
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
