package migrations

import (
	"context"
	"io/fs"
	"strings"
	"testing"
)

// 出站组迁移的 Down：还有 type=group 的出站时拒绝并说清楚怎么办（不然退回去的 CHECK 只报一句 23514）；
// 没有组时照常退，退回后库再收 group 会被拒。在事务里执行 Down 文本，结束回滚，不动维护库。
// 文件按后缀找，合入前定号改名不用改这里。
func TestNodeOutboundGroupDownGuard(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(files, "*_node_outbound_group.sql")
	if err != nil || len(names) != 1 {
		t.Fatalf("找出站组迁移：%v %v", names, err)
	}
	source, err := files.ReadFile(names[0])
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
	exec := func(q string) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO node_outbounds (tag, type, settings) VALUES ('mig-socks', 'socks', '{"server":"proxy.example.com","server_port":1080}')`)

	exec(`SAVEPOINT with_group`)
	exec(`INSERT INTO node_outbounds (tag, type, settings) VALUES ('mig-best', 'group', '{"members":["mig-socks","direct"]}')`)
	if _, err := tx.ExecContext(ctx, down); err == nil || !strings.Contains(err.Error(), "还有出站组") {
		t.Fatalf("有出站组时应拒绝退回并说明原因，得 %v", err)
	}
	exec(`ROLLBACK TO SAVEPOINT with_group`)

	if _, err := tx.ExecContext(ctx, down); err != nil {
		t.Fatalf("没有出站组时应能退回：%v", err)
	}
	exec(`SAVEPOINT after_down`)
	if _, err := tx.ExecContext(ctx, `INSERT INTO node_outbounds (tag, type) VALUES ('mig-late', 'group')`); err == nil {
		t.Fatal("退回后库不该再收 group")
	}
	exec(`ROLLBACK TO SAVEPOINT after_down`)
}
