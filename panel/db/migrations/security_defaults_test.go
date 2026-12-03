package migrations

import (
	"context"
	"database/sql"
	"io/fs"
	"strings"
	"testing"
)

// security_defaults_off 迁移（P3.6）：三个开关和节点防御的缺省，按库里是否在用来定——在用的升级后保持工作，
// 新装和没用过的种成关。整条用例在一个回滚事务里：先 Down 回上一版，摆好数据，再 Up，看种出来的值。
func TestSecurityDefaultsSeededByUsage(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	// 按名字找文件：迁移号与别的步骤撞号时会改，名字不变
	names, err := fs.Glob(files, "*_security_defaults_off.sql")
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
			t.Fatalf("%s: %v", strings.TrimSpace(q), err)
		}
	}
	const (
		access = "security.access_evidence"
		device = "security.device_probe"
		intel  = "security.ip_intel_fetch"
	)
	check := func(why string, want map[string]bool, wantDefense string) {
		t.Helper()
		for code, on := range want {
			var enabled bool
			var reason sql.NullString
			if err := tx.QueryRowContext(ctx, `SELECT enabled, reason FROM feature_switches WHERE code = $1`, code).Scan(&enabled, &reason); err != nil {
				t.Fatalf("%s：读开关 %s：%v", why, code, err)
			}
			if enabled != on {
				t.Errorf("%s：%s 种成了 enabled=%v，应为 %v", why, code, enabled, on)
			}
			if on == reason.Valid {
				t.Errorf("%s：%s 的原因 %q：种成关的写原因，种成开的不写", why, code, reason.String)
			}
		}
		var mode string
		if err := tx.QueryRowContext(ctx, `SELECT mode FROM node_defense_settings`).Scan(&mode); err != nil {
			t.Fatal(err)
		}
		if mode != wantDefense {
			t.Errorf("%s：节点防御总开关是 %s，应为 %s", why, mode, wantDefense)
		}
	}
	// reset 回到上一版，并把会被当成「在用」的数据清干净（测试库别的用例可能留下过）
	reset := func() {
		t.Helper()
		exec(down)
		exec(`DELETE FROM access_windows`)
		exec(`DELETE FROM access_status`)
		exec(`DELETE FROM user_device_probes`)
		exec(`DELETE FROM ip_intel_datasets`)
		exec(`DELETE FROM node_defense_status`)
		exec(`DELETE FROM node_defense_rules`)
		exec(`DELETE FROM node_defense_group_settings`)
		exec(`DELETE FROM node_pools WHERE code = 'mig-sec-defaults'`)
		exec(`UPDATE node_defense_policies SET revision = 1`)
		exec(`UPDATE node_defense_settings SET mode = 'enforce', revision = 1, group_revision = 0`)
	}
	var server, user string
	if err := tx.QueryRowContext(ctx, `INSERT INTO servers (name) VALUES ('mig-security-defaults') RETURNING id`).Scan(&server); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO users (email) VALUES ('mig-security-defaults@example.com') RETURNING id`).Scan(&user); err != nil {
		t.Fatal(err)
	}

	// 空库（新装、没用过）：三个开关都关，节点防御关，列缺省值是 off
	reset()
	exec(up)
	check("空库", map[string]bool{access: false, device: false, intel: false}, "off")
	var def string
	if err := tx.QueryRowContext(ctx, `SELECT column_default FROM information_schema.columns WHERE table_name = 'node_defense_settings' AND column_name = 'mode'`).Scan(&def); err != nil || !strings.Contains(def, "'off'") {
		t.Fatalf("mode 的列缺省值应为 off：%q %v", def, err)
	}

	// 三样都在用：升级后都开着；节点防御没人用过，照样关
	reset()
	exec(`INSERT INTO access_windows (server_id, window_start, window_end, buckets) VALUES ($1, now() - interval '10 minutes', now() - interval '5 minutes', 1)`, server)
	exec(`INSERT INTO user_device_probes (user_id, device, ip_hash, ip_enc, first_at, last_at) VALUES ($1, 'd', decode(repeat('00', 32), 'hex'), '\x01', now(), now())`, user)
	exec(`INSERT INTO ip_intel_datasets (id, source, fetched_at, sha256, size_bytes, rows4, rows6, asns, addrs4, data) VALUES (uuidv7(), 'iptoasn', now(), repeat('0', 64), 1, 0, 0, 0, 0, '\x00')`)
	exec(up)
	check("三样都在用", map[string]bool{access: true, device: true, intel: true}, "off")

	// 访问留证的「近期」：只有 35 天前的窗口登记不算在用；只有近期的健康上报（节点开着留证但这段时间没有连接）算
	reset()
	exec(`INSERT INTO access_windows (server_id, window_start, window_end, buckets, received_at) VALUES ($1, now() - interval '61 days', now() - interval '60 days', 1, now() - interval '60 days')`, server)
	exec(up)
	check("只有很久以前的留证", map[string]bool{access: false, device: false, intel: false}, "off")
	reset()
	exec(`INSERT INTO access_status (server_id, reported_at) VALUES ($1, now() - interval '1 day')`, server)
	exec(up)
	check("近期有健康上报", map[string]bool{access: true}, "off")

	// 节点防御：用过的不关。每种「用过」各自都要挡住
	for _, c := range []struct{ why, setup string }{
		{"保存过全局开关", `UPDATE node_defense_settings SET revision = 2`},
		{"保存过策略（封国内机房是另存的，不动全局开关的 revision）", `UPDATE node_defense_policies SET mode = 'enforce', revision = 2 WHERE key = 'cn_datacenter'`},
		{"有节点池覆盖", `WITH p AS (INSERT INTO node_pools (code, name) VALUES ('mig-sec-defaults', '测试池') RETURNING id)
			INSERT INTO node_defense_group_settings (pool_id, mode, level2, level3, level4, level5) SELECT id, 'monitor', 'off', 'off', 'off', 'off' FROM p`},
		{"改过节点池覆盖、后来删光了（全局 revision 仍是 1）", `UPDATE node_defense_settings SET group_revision = 2`},
		{"出过规则", `INSERT INTO node_defense_rules (prefix, level, reason, origin, status, ttl_seconds, created_at, expires_at, activated_at)
			VALUES ('203.0.113.7/32', 4, 1, 'manual', 'active', 3600, now(), now() + interval '1 hour', now())`},
		{"近期有节点回报防御状态", `INSERT INTO node_defense_status (server_id, boot_id, reported_at) VALUES ('` + server + `', 'b', now() - interval '1 day')`},
	} {
		reset()
		exec(c.setup)
		exec(up)
		check(c.why, map[string]bool{}, "enforce")
	}
	// 对照：节点很久以前回报过、之后再没用过，按没用过处理
	reset()
	exec(`INSERT INTO node_defense_status (server_id, boot_id, reported_at) VALUES ($1, 'b', now() - interval '90 days')`, server)
	exec(up)
	check("很久以前回报过", map[string]bool{}, "off")
}
