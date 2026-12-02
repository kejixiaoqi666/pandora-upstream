package migrations

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("PANDORA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PANDORA_TEST_DATABASE_URL 未设置")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// downAll 回退到 0，只给往返测试用（二进制只提供逐个回退的 migrate down）。
func downAll(ctx context.Context, db *sql.DB) error {
	p, err := provider(db)
	if err != nil {
		return err
	}
	_, err = p.DownTo(ctx, 0)
	return err
}

func TestRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db); err != nil {
		t.Fatalf("up: %v", err)
	}
	if err := downAll(ctx, db); err != nil {
		t.Fatalf("down all: %v", err)
	}
	if err := Up(ctx, db); err != nil {
		t.Fatalf("up again: %v", err)
	}
	st, err := Status(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(st) == 0 {
		t.Fatal("no migrations found")
	}
	for _, v := range st {
		if !v.Applied {
			t.Fatalf("migration %d %s not applied", v.Version, v.Name)
		}
	}
}

func TestCapsuleBrandMigration(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db); err != nil {
		t.Fatal(err)
	}
	transaction, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()
	if _, err := transaction.ExecContext(ctx, `INSERT INTO site_themes (code, name, skin, tokens) VALUES ('audit-custom', '自定义主题', 'capsule', '{"light":{"--brand":"#355cc2","--bg":"#123456"},"dark":{"--text":"#fff"}}')`); err != nil {
		t.Fatal(err)
	}
	read := func(code string) string {
		t.Helper()
		var value string
		if err := transaction.QueryRowContext(ctx, `SELECT tokens::text FROM site_themes WHERE code = $1`, code).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	custom := read("audit-custom")
	paper := read("paper")
	green := read("capsule")
	source, err := files.ReadFile("00115_capsule_brand_green.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(source), "-- +goose Down")
	if !ok {
		t.Fatal("missing down migration")
	}
	for _, step := range []struct {
		name, sql, brand, onBrand string
	}{
		{"down", down, "#355cc2", "#fff"},
		{"up", up, "#2c5a3f", "#ffffff"},
		{"up again", up, "#2c5a3f", "#ffffff"},
	} {
		if _, err := transaction.ExecContext(ctx, step.sql); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		var brand, onBrand, bg, ink, muted, border, dark string
		if err := transaction.QueryRowContext(ctx, `SELECT tokens->'light'->>'--brand', tokens->'light'->>'--on-brand', tokens->'light'->>'--bg', tokens->'light'->>'--text', tokens->'light'->>'--text-2', tokens->'light'->>'--border', (tokens->'dark')::text FROM site_themes WHERE code = 'capsule'`).Scan(&brand, &onBrand, &bg, &ink, &muted, &border, &dark); err != nil {
			t.Fatal(err)
		}
		if brand != step.brand || onBrand != step.onBrand || bg != "#f5f7fa" || ink != "#333333" || muted != "#666666" || border != "#e8e8e8" || dark != "{}" {
			t.Fatalf("%s: tokens changed unexpectedly: %s", step.name, read("capsule"))
		}
		if read("audit-custom") != custom || read("paper") != paper {
			t.Fatalf("%s changed another theme", step.name)
		}
		if step.name != "down" && read("capsule") != green {
			t.Fatalf("%s did not restore the complete token group", step.name)
		}
	}
}

// 00162 工单收成两状态：先退回六状态造数，再 Up，核对映射、总数与列形状；再 Down 确认能退回。
func TestTicketTwoStatesMigration(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db); err != nil {
		t.Fatal(err)
	}
	transaction, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()
	source, err := files.ReadFile("00162_ticket_two_states.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(source), "-- +goose Down")
	if !ok {
		t.Fatal("missing down migration")
	}
	if _, err := transaction.ExecContext(ctx, down); err != nil {
		t.Fatalf("down: %v", err)
	}

	var userID string
	if err := transaction.QueryRowContext(ctx, `INSERT INTO users (email) VALUES ('mig-two-states@example.test') RETURNING id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	// 六状态下各造一张；列形状按旧 CHECK（closed 带时间与原因，escalated 带升级时间，resolved 带解决时间）
	cases := []struct {
		no, status, extra string
		wantStatus        string
		wantReason        string // 空 = 未解决，三列都应为空
	}{
		{"TK20261120-AAAAAAAA", "open", "", "open", ""},
		{"TK20261120-AAAAAAAB", "pending_user", "", "open", ""},
		{"TK20261120-AAAAAAAC", "pending_agent", "", "open", ""},
		{"TK20261120-AAAAAAAD", "escalated", ", escalated_at = now()", "open", ""},
		{"TK20261120-AAAAAAAE", "resolved", ", resolved_at = now()", "resolved", "agent_closed"},
		{"TK20261120-AAAAAAAF", "closed", ", closed_at = now(), closed_reason = 'withdrawn'", "resolved", "withdrawn"},
		{"TK20261120-AAAAAAAG", "closed", ", closed_at = now(), closed_reason = 'auto_closed'", "resolved", "auto_closed"},
	}
	ids := make([]string, len(cases))
	for i, c := range cases {
		// 先插成默认行再按状态改，避免长 VALUES 里漏列
		if err := transaction.QueryRowContext(ctx, `INSERT INTO tickets (ticket_no, user_id, subject, category, priority, sla_first_response_due, sla_resolution_due)
			VALUES ($1, $2, '迁移映射用工单', 'other', 'normal', now() + interval '1 hour', now() + interval '2 hours') RETURNING id`, c.no, userID).Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
		if _, err := transaction.ExecContext(ctx, `UPDATE tickets SET status = '`+c.status+`'`+c.extra+` WHERE id = $1`, ids[i]); err != nil {
			t.Fatalf("造 %s: %v", c.status, err)
		}
	}

	if _, err := transaction.ExecContext(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}
	var total int
	if err := transaction.QueryRowContext(ctx, `SELECT count(*) FROM tickets WHERE user_id = $1`, userID).Scan(&total); err != nil || total != len(cases) {
		t.Fatalf("迁移前后工单数应一致：得到 %d err=%v", total, err)
	}
	for i, c := range cases {
		var status string
		var reason sql.NullString
		var resolvedAt, closedAt, escalatedAt sql.NullTime
		if err := transaction.QueryRowContext(ctx, `SELECT status, closed_reason, resolved_at, closed_at, escalated_at FROM tickets WHERE id = $1`, ids[i]).Scan(&status, &reason, &resolvedAt, &closedAt, &escalatedAt); err != nil {
			t.Fatal(err)
		}
		if status != c.wantStatus || reason.String != c.wantReason || reason.Valid != (c.wantReason != "") {
			t.Fatalf("%s：应映射为 %s/%q，得到 %s/%v", c.status, c.wantStatus, c.wantReason, status, reason)
		}
		if resolvedAt.Valid != (c.wantStatus == "resolved") || closedAt.Valid != (c.wantStatus == "resolved") {
			t.Fatalf("%s：解决时间与关闭时间应只在已解决时有值", c.status)
		}
		if c.status == "escalated" && !escalatedAt.Valid {
			t.Fatal("升级过的单应保留 escalated_at")
		}
	}

	// 退回：已解决一律成 closed，未解决不变；然后再 Up 回两状态，数不变
	if _, err := transaction.ExecContext(ctx, down); err != nil {
		t.Fatalf("down again: %v", err)
	}
	var closed int
	if err := transaction.QueryRowContext(ctx, `SELECT count(*) FROM tickets WHERE user_id = $1 AND status = 'closed'`, userID).Scan(&closed); err != nil || closed != 3 {
		t.Fatalf("退回后已解决的 3 张应成 closed，得到 %d err=%v", closed, err)
	}
	if _, err := transaction.ExecContext(ctx, up); err != nil {
		t.Fatalf("up after down: %v", err)
	}
}

func TestDenyMutation(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db); err != nil {
		t.Fatalf("up: %v", err)
	}
	stmts := []string{
		`DROP TABLE IF EXISTS migrations_test_append`,
		`CREATE TABLE migrations_test_append (id int PRIMARY KEY)`,
		`CREATE TRIGGER t_append BEFORE UPDATE OR DELETE ON migrations_test_append FOR EACH STATEMENT EXECUTE FUNCTION deny_mutation()`,
		`INSERT INTO migrations_test_append VALUES (1)`,
	}
	for _, s := range stmts {
		if _, err := db.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), `DROP TABLE IF EXISTS migrations_test_append`) })

	for _, s := range []string{`UPDATE migrations_test_append SET id = 2`, `DELETE FROM migrations_test_append`} {
		_, err := db.ExecContext(ctx, s)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23001" {
			t.Fatalf("%s: want restrict_violation, got %v", s, err)
		}
	}
}

// 00116 对存量数据：已有身份的服务器回填主实例（id 等于服务器 id），身份挂到它名下；没有身份的服务器不建实例；回退再升级后仍成立。
func TestServerInstancesBackfill(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db); err != nil {
		t.Fatal(err)
	}
	p, err := provider(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 115); err != nil {
		t.Fatalf("down to 115: %v", err)
	}
	t.Cleanup(func() {
		if err := downAll(ctx, db); err == nil {
			_ = Up(ctx, db)
		}
	})
	var withID, bareID string
	if err := db.QueryRowContext(ctx, `INSERT INTO servers (name, status) VALUES ('mig-srv-a', 'ready') RETURNING id`).Scan(&withID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO servers (name, status) VALUES ('mig-srv-b', 'draft') RETURNING id`).Scan(&bareID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO server_identities (server_id, seq, cert_serial, spki_sha256, cert_pem, source, status, activated_at, issued_at, expires_at)
		VALUES ($1, 1, 'ab12cd', repeat('a', 64), '-----BEGIN CERTIFICATE-----x', 'renew', 'active', now(), now(), now() + interval '1 day')`, withID); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ {
		if err := Up(ctx, db); err != nil {
			t.Fatalf("up (round %d): %v", round, err)
		}
		var inst string
		if err := db.QueryRowContext(ctx, `SELECT instance_id FROM server_identities WHERE cert_serial = 'ab12cd'`).Scan(&inst); err != nil || inst != withID {
			t.Fatalf("round %d: 身份应挂到主实例 %s，得到 %q（%v）", round, withID, inst, err)
		}
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM server_instances WHERE server_id = $1 AND id = $1`, withID).Scan(&n); err != nil || n != 1 {
			t.Fatalf("round %d: 有身份的服务器应有 1 个主实例，得到 %d（%v）", round, n, err)
		}
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM server_instances WHERE server_id = $1`, bareID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("round %d: 没有身份的服务器不应建实例，得到 %d（%v）", round, n, err)
		}
		if round == 0 {
			if _, err := p.DownTo(ctx, 115); err != nil {
				t.Fatalf("down to 115 again: %v", err)
			}
		}
	}
}

// 00164 节点限速列：Up 后可空、拒 0 与超上限；Down 能退回（列与约束都消失），再 Up 回来。
func TestNodeSpeedLimitMigration(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db); err != nil {
		t.Fatal(err)
	}
	source, err := files.ReadFile("00164_node_speed_limit.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(source), "-- +goose Down")
	if !ok {
		t.Fatal("missing down migration")
	}
	transaction, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()

	count := func(q string) int {
		var n int
		if err := transaction.QueryRowContext(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const colQ = `SELECT count(*) FROM information_schema.columns WHERE table_name = 'nodes' AND column_name = 'speed_limit_kbps'`
	const conQ = `SELECT count(*) FROM pg_constraint WHERE conname = 'nodes_speed_limit_range'`
	if count(colQ) != 1 || count(conQ) != 1 {
		t.Fatal("Up 后应有列与约束")
	}
	// 约束口径：NULL 与 1..10000000 合法，0、负数、超上限不合法（只验表达式，不造节点行）
	var def string
	if err := transaction.QueryRowContext(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'nodes_speed_limit_range'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"speed_limit_kbps", "10000000"} {
		if !strings.Contains(def, want) {
			t.Fatalf("约束定义 %q 缺少 %q", def, want)
		}
	}
	if _, err := transaction.ExecContext(ctx, down); err != nil {
		t.Fatalf("down: %v", err)
	}
	if count(colQ) != 0 || count(conQ) != 0 {
		t.Fatal("Down 后列与约束应消失")
	}
	if _, err := transaction.ExecContext(ctx, up); err != nil {
		t.Fatalf("再次 up: %v", err)
	}
	if count(colQ) != 1 || count(conQ) != 1 {
		t.Fatal("再次 Up 后应有列与约束")
	}
}
