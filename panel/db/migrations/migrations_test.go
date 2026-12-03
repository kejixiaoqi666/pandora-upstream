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

// downAll 回退到 0，只给往返测试用。
func downAll(ctx context.Context, db *sql.DB) error {
	return DownTo(ctx, db, 0, 0)
}

func TestRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatalf("up: %v", err)
	}
	if err := downAll(ctx, db); err != nil {
		t.Fatalf("down all: %v", err)
	}
	if err := Up(ctx, db, 0); err != nil {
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

func TestTopnavBrandMigration(t *testing.T) {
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
	if _, err := transaction.ExecContext(ctx, `INSERT INTO site_themes (code, name, tokens) VALUES ('audit-custom', '自定义主题', '{"light":{"--brand":"#355cc2","--bg":"#123456"},"dark":{"--text":"#fff"}}')`); err != nil {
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
	green := read("topnav")
	source, err := files.ReadFile("00115_topnav_brand_green.sql")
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
		if err := transaction.QueryRowContext(ctx, `SELECT tokens->'light'->>'--brand', tokens->'light'->>'--on-brand', tokens->'light'->>'--bg', tokens->'light'->>'--text', tokens->'light'->>'--text-2', tokens->'light'->>'--border', (tokens->'dark')::text FROM site_themes WHERE code = 'topnav'`).Scan(&brand, &onBrand, &bg, &ink, &muted, &border, &dark); err != nil {
			t.Fatal(err)
		}
		if brand != step.brand || onBrand != step.onBrand || bg != "#f5f7fa" || ink != "#333333" || muted != "#666666" || border != "#e8e8e8" || dark != "{}" {
			t.Fatalf("%s: tokens changed unexpectedly: %s", step.name, read("topnav"))
		}
		if read("audit-custom") != custom || read("paper") != paper {
			t.Fatalf("%s changed another theme", step.name)
		}
		if step.name != "down" && read("topnav") != green {
			t.Fatalf("%s did not restore the complete token group", step.name)
		}
	}
}

// 00162 工单收成两状态：先退回六状态造数，再 Up，核对映射、总数与列形状；再 Down 确认能退回。
func TestTicketTwoStatesMigration(t *testing.T) {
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

// 00163 删内部备注列之前先删内部备注消息及挂在上面的附件、修订：只删标记会让客服之间的备注变成用户看得见。
func TestTicketInternalNoteDropMigration(t *testing.T) {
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
	source, err := files.ReadFile("00163_ticket_drop_assign_note.sql")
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

	var userID, ticketID string
	if err := transaction.QueryRowContext(ctx, `INSERT INTO users (email) VALUES ('mig-internal-note@example.test') RETURNING id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := transaction.QueryRowContext(ctx, `INSERT INTO tickets (ticket_no, user_id, subject, category, priority, sla_first_response_due, sla_resolution_due)
		VALUES ('TK20261130-AAAAAAAA', $1, '内部备注迁移用工单', 'other', 'normal', now() + interval '1 hour', now() + interval '2 hours') RETURNING id`, userID).Scan(&ticketID); err != nil {
		t.Fatal(err)
	}
	msg := func(kind, body string, internal bool) string {
		t.Helper()
		var id string
		if err := transaction.QueryRowContext(ctx, `INSERT INTO ticket_messages (ticket_id, author_kind, author_id, body, internal_note)
			VALUES ($1, $2, $3, $4, $5) RETURNING id`, ticketID, kind, userID, body, internal).Scan(&id); err != nil {
			t.Fatalf("造消息 %s: %v", body, err)
		}
		return id
	}
	public := msg("user", "用户看得见的消息", false)
	note := msg("agent", "客服之间的备注", true)
	for _, m := range []string{public, note} {
		var att string
		if err := transaction.QueryRowContext(ctx, `INSERT INTO ticket_attachments (ticket_id, message_id, user_id, mime, width, height, byte_size, thumb_width, thumb_height, thumb_size, sha256)
			VALUES ($1, $2, $3, 'image/png', 1, 1, 1, 1, 1, 1, decode(repeat('ab', 32), 'hex')) RETURNING id`, ticketID, m, userID).Scan(&att); err != nil {
			t.Fatalf("造附件: %v", err)
		}
		if _, err := transaction.ExecContext(ctx, `INSERT INTO ticket_attachment_blobs (attachment_id, data, thumb) VALUES ($1, '\x01', '\x01')`, att); err != nil {
			t.Fatalf("造附件内容: %v", err)
		}
		if _, err := transaction.ExecContext(ctx, `INSERT INTO ticket_message_revisions (message_id, body, version, updated_by) VALUES ($1, '改过的正文', 2, $2)`, m, userID); err != nil {
			t.Fatalf("造修订: %v", err)
		}
	}

	if _, err := transaction.ExecContext(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}
	for _, c := range []struct {
		q    string
		want int
	}{
		{`SELECT count(*) FROM ticket_messages WHERE id = $1`, 1},
		{`SELECT count(*) FROM ticket_attachments WHERE message_id = $1`, 1},
		{`SELECT count(*) FROM ticket_attachment_blobs b JOIN ticket_attachments a ON a.id = b.attachment_id WHERE a.message_id = $1`, 1},
		{`SELECT count(*) FROM ticket_message_revisions WHERE message_id = $1`, 1},
	} {
		for _, m := range []struct {
			id   string
			want int
		}{{public, c.want}, {note, 0}} {
			var n int
			if err := transaction.QueryRowContext(ctx, c.q, m.id).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != m.want {
				t.Fatalf("%s（消息 %s）：期望 %d，得到 %d", c.q, m.id, m.want, n)
			}
		}
	}
	var orphans int
	if err := transaction.QueryRowContext(ctx, `SELECT count(*) FROM ticket_attachment_blobs b WHERE NOT EXISTS (SELECT 1 FROM ticket_attachments a WHERE a.id = b.attachment_id)`).Scan(&orphans); err != nil || orphans != 0 {
		t.Fatalf("不应留下没有附件的附件内容：%d err=%v", orphans, err)
	}
}

func TestDenyMutation(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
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
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	if err := DownTo(ctx, db, 115, 0); err != nil {
		t.Fatalf("down to 115: %v", err)
	}
	t.Cleanup(func() {
		if err := downAll(ctx, db); err == nil {
			_ = Up(ctx, db, 0)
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
		if err := Up(ctx, db, 0); err != nil {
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
			if err := DownTo(ctx, db, 115, 0); err != nil {
				t.Fatalf("down to 115 again: %v", err)
			}
		}
	}
}

// 00164 节点限速列：Up 后可空、拒 0 与超上限；Down 能退回（列与约束都消失），再 Up 回来。
func TestNodeSpeedLimitMigration(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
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

// 00210 三个售卖入口的发布开关按迁移那一刻库里是否在用来种：空库全关；有数据但不算在用的仍关；在用的种成开。
// 每一轮退回它的上一个版本、改数据、再升级，读 feature_switches。
func TestReleaseBillingSwitchesSeed(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	// 00107、00108、00119 的 Down 在表里有数据时拒绝回退：收尾先删掉这几张表里的行，再整库退到底重建
	const wipe = `DELETE FROM node_product_prices; DELETE FROM node_products; DELETE FROM node_grants;
		DELETE FROM plan_boosts; DELETE FROM payment_providers WHERE adapter = 'epay'`
	t.Cleanup(func() {
		if _, err := db.ExecContext(ctx, wipe); err != nil {
			t.Errorf("收尾清数据: %v", err)
		}
		if err := downAll(ctx, db); err != nil {
			t.Errorf("收尾 down all: %v", err)
			return
		}
		if err := Up(ctx, db, 0); err != nil {
			t.Errorf("收尾 up: %v", err)
		}
	})
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	id := func(q string, args ...any) string {
		t.Helper()
		var v string
		if err := db.QueryRowContext(ctx, q, args...).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	// 按名字找版本：迁移号与别的线撞号时会改（12-01 从 00181 顺延到 00208，12-02 再到 00210），名字不变
	manifest, err := Manifest()
	if err != nil {
		t.Fatal(err)
	}
	var version int64
	for _, e := range manifest {
		if strings.HasSuffix(e.File, "_settings_release_billing_switches.sql") {
			version = e.Version
		}
	}
	if version == 0 {
		t.Fatal("找不到 settings_release_billing_switches 迁移")
	}
	// reseed 退回上一个版本再升级，返回三个开关种成了什么
	reseed := func() map[string]bool {
		t.Helper()
		if err := DownTo(ctx, db, version-1, 0); err != nil {
			t.Fatalf("down to %d: %v", version-1, err)
		}
		if err := Up(ctx, db, 0); err != nil {
			t.Fatalf("up: %v", err)
		}
		rows, err := db.QueryContext(ctx, `SELECT code, enabled FROM feature_switches WHERE code LIKE 'release.billing.%'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]bool{}
		for rows.Next() {
			var code string
			var on bool
			if err := rows.Scan(&code, &on); err != nil {
				t.Fatal(err)
			}
			got[code] = on
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 {
			t.Fatalf("应种三个开关，得到 %v", got)
		}
		return got
	}
	const node, boost, chain = "release.billing.node_shop", "release.billing.traffic_boost", "release.billing.onchain"
	want := func(step string, got map[string]bool, wNode, wBoost, wChain bool) {
		t.Helper()
		if got[node] != wNode || got[boost] != wBoost || got[chain] != wChain {
			t.Fatalf("%s：node_shop=%v traffic_boost=%v onchain=%v，期望 %v %v %v",
				step, got[node], got[boost], got[chain], wNode, wBoost, wChain)
		}
	}

	// 先清掉可能残留的相关行，保证从「没用过」起步
	exec(wipe)
	want("空库", reseed(), false, false, false)

	// 有数据但不算在用：下架的节点商品、后台赠的授权、买来但已到期或已撤销的授权；
	// 停用的 usdt 渠道、启用但只收支付宝的渠道、methods 非空时 default_method 里的 usdt 不作数
	server := id(`INSERT INTO servers (name, status) VALUES ('mig-sw-srv', 'ready') RETURNING id`)
	nodeID := id(`INSERT INTO nodes (name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4,
		protocol_schema_version, protocol_config) VALUES ('mig-sw-node', '节点', $1, 'active', 'vless', 'node.example.test', 24001, 'tcp', 1, '{}'::jsonb) RETURNING id`, server)
	product := id(`INSERT INTO node_products (node_id, name, status) VALUES ($1, '下架商品', 'archived') RETURNING id`, nodeID)
	userA := id(`INSERT INTO users (email) VALUES ('mig-sw-a@example.com') RETURNING id`)
	userB := id(`INSERT INTO users (email) VALUES ('mig-sw-b@example.com') RETURNING id`)
	userC := id(`INSERT INTO users (email) VALUES ('mig-sw-c@example.com') RETURNING id`)
	exec(`INSERT INTO node_grants (node_id, user_id, source, status) VALUES ($1, $2, 'admin', 'active')`, nodeID, userA)
	exec(`INSERT INTO node_grants (node_id, user_id, source, status, expires_at) VALUES ($1, $2, 'order', 'active', now() - interval '1 day')`, nodeID, userB)
	exec(`INSERT INTO node_grants (node_id, user_id, source, status, revoked_at) VALUES ($1, $2, 'order', 'revoked', now())`, nodeID, userC)
	exec(`INSERT INTO payment_providers (code, adapter, display_name, methods, default_method, enabled)
		VALUES ('mig-sw-off', 'epay', '停用的链上渠道', '["usdt.tron"]'::jsonb, 'usdt.tron', false)`)
	exec(`INSERT INTO payment_providers (code, adapter, display_name, methods, default_method, enabled)
		VALUES ('mig-sw-ali', 'epay', '只收支付宝', '["alipay"]'::jsonb, 'usdt.tron', true)`)
	want("有数据但不算在用", reseed(), false, false, false)

	// 各自只满足一条判定：买来的有效授权、套餐配了加油包档位、启用渠道的 methods 里有 usdt 方式
	exec(`UPDATE node_grants SET expires_at = now() + interval '10 days' WHERE user_id = $1`, userB)
	want("买来的有效授权", reseed(), true, false, false)
	exec(`UPDATE node_grants SET expires_at = now() - interval '1 day' WHERE user_id = $1`, userB)
	plan := id(`INSERT INTO plans (code, name, kind) VALUES ('mig-sw-plan', '套餐', 'subscription') RETURNING id`)
	exec(`INSERT INTO plan_boosts (plan_id, traffic_bytes, price) VALUES ($1, 1073741824, 5)`, plan)
	want("配了加油包档位", reseed(), false, true, false)
	exec(`UPDATE payment_providers SET methods = '["alipay", "usdt.polygon"]'::jsonb, default_method = 'alipay' WHERE code = 'mig-sw-ali'`)
	want("启用渠道开了 usdt 方式", reseed(), false, true, true)

	// 上架的节点商品；methods 为空时看 default_method
	exec(`UPDATE node_products SET status = 'active' WHERE id = $1`, product)
	exec(`UPDATE payment_providers SET methods = '[]'::jsonb, default_method = 'usdt' WHERE code = 'mig-sw-ali'`)
	want("都在用", reseed(), true, true, true)
}

// 旧版订阅地址的发布开关（00186）按库里是不是从 Xboard 迁入的来种：空库种成关（带原因）；
// 有迁入的旧订单、或有迁入账号的旧口令哈希，任一成立就种成开（不带原因）。在用的站点升级后旧链接不能被关掉。
func TestLegacyLinkSwitchSeededByXboardData(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	source, err := files.ReadFile("00186_subscription_legacy_link_switch.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(source), "-- +goose Down")
	if !ok {
		t.Fatal("missing down migration")
	}
	const code = "release.subscription.legacy_link"

	for _, tc := range []struct {
		name string
		// seed 在回退之后、重新 Up 之前往库里放数据；拿到一个刚建的用户 id
		seed        string
		wantEnabled bool
	}{
		{name: "空库：关"},
		{
			name: "有迁入的旧订单：开",
			seed: `INSERT INTO legacy_orders (source, source_order_id, trade_no, user_id, kind, status, period, total_amount, created_at, paid_at)
			       VALUES ('xboard', 1, 'mig-legacy-link-1', $1, 'new', 'completed', 'monthly', 10, now() - interval '90 days', now() - interval '90 days')`,
			wantEnabled: true,
		},
		{
			name:        "有迁入账号的旧口令哈希：开",
			seed:        `INSERT INTO user_legacy_passwords (user_id, algo, hash) VALUES ($1, 'bcrypt', '$2a$10$' || repeat('a', 53))`,
			wantEnabled: true,
		},
		{
			// 旧订单、旧口令都已清掉的迁入库：期初佣金只追加、不会被清，也要判成迁入过
			name: "只有迁入的期初佣金：开",
			seed: `WITH k AS (SELECT gen_random_uuid() AS id),
			       t AS (INSERT INTO ledger_transactions (kind, source_type, source_id, actor_kind)
			             SELECT 'commission_opening', 'commission_opening', k.id, 'system' FROM k RETURNING id, source_id)
			       INSERT INTO commission_openings (id, user_id, amount, source, ledger_txn_id) SELECT t.source_id, $1, 10, 'xboard', t.id FROM t`,
			wantEnabled: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transaction, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = transaction.Rollback() }()
			if _, err := transaction.ExecContext(ctx, down); err != nil {
				t.Fatalf("down: %v", err)
			}
			// 这个包直接用维护库：别的用例都在事务里回滚，正常是空的；清一遍让判定只取决于本用例放的数据（随事务回滚）
			for _, table := range []string{"legacy_orders", "user_legacy_passwords"} {
				if _, err := transaction.ExecContext(ctx, "DELETE FROM "+table); err != nil {
					t.Fatalf("清 %s: %v", table, err)
				}
			}
			// commission_openings 只追加（触发器拒删），只能确认它本来就是空的
			var openings int
			if err := transaction.QueryRowContext(ctx, `SELECT count(*) FROM commission_openings`).Scan(&openings); err != nil || openings != 0 {
				t.Fatalf("维护库的 commission_openings 应为空：%d 行，%v", openings, err)
			}
			if tc.seed != "" {
				var userID string
				if err := transaction.QueryRowContext(ctx, `INSERT INTO users (email) VALUES ('mig-legacy-link@example.test') RETURNING id`).Scan(&userID); err != nil {
					t.Fatal(err)
				}
				if _, err := transaction.ExecContext(ctx, tc.seed, userID); err != nil {
					t.Fatalf("seed: %v", err)
				}
			}
			if _, err := transaction.ExecContext(ctx, up); err != nil {
				t.Fatalf("up: %v", err)
			}
			var enabled bool
			var reason sql.NullString
			if err := transaction.QueryRowContext(ctx, `SELECT enabled, reason FROM feature_switches WHERE code = $1`, code).Scan(&enabled, &reason); err != nil {
				t.Fatal(err)
			}
			if enabled != tc.wantEnabled {
				t.Fatalf("enabled = %v，应为 %v", enabled, tc.wantEnabled)
			}
			if enabled == reason.Valid {
				t.Fatalf("关着要有原因、开着不写原因：enabled=%v reason=%q", enabled, reason.String)
			}
		})
	}
}
