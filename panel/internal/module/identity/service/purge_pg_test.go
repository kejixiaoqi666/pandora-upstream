package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 彻底删除（00118）：真库逐表核对「该删的删、该留的留、记了指纹、再注册会标出」。
func TestPGPurgeUser(t *testing.T) {
	e, ctx, _ := adminEnv(t)
	e.svc.UseAccountCloser(&fakeCloser{})
	e.svc.UseOrderCanceller(&fakeCanceller{})
	e.svc.UseCommissionVoider(&fakeVoider{})
	e.svc.UseTelegramUnbinder(&fakeUnbinder{})
	actx := adminCtx(t, e, ctx)

	mustExec := func(sql string, args ...any) {
		t.Helper()
		if err := e.exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	count := func(sql string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := e.row(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}

	email := uniqEmail(t, "purge")
	target := e.mkUser(t, ctx, email, "Passw0rdLong1")

	// 夹具：一个套餐、两份订阅（A 无人引用会被删，B 被订单引用要保留）、各挂事件、凭据、日用量
	var planID, versionID, subA, subB, orderID, ticketID uuid.UUID
	if err := e.row(ctx, `INSERT INTO plans (code, name, kind) VALUES (?, '清除测试套餐', 'subscription') RETURNING id`, "pg-"+uuid.NewString()[:8]).Scan(&planID); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO plan_versions (plan_id, version, max_devices) VALUES (?, 1, 3) RETURNING id`, planID).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	for i, dst := range []*uuid.UUID{&subA, &subB} {
		label := []string{"备用线路", "我的线路"}[i]
		if err := e.row(ctx, `INSERT INTO subscriptions (user_id, plan_id, plan_version_id, label, current_period_start, current_period_end,
			snapshot_amount, snapshot_interval, snapshot_interval_count)
			VALUES (?, ?, ?, ?, now(), now() + interval '30 days', 10, 'month', 1) RETURNING id`, target.ID, planID, versionID, label).Scan(dst); err != nil {
			t.Fatal(err)
		}
		mustExec(`INSERT INTO subscription_events (subscription_id, event_type, to_status, actor_kind) VALUES (?, 'activated', 'active', 'system')`, *dst)
		mustExec(`INSERT INTO subscription_credentials (subscription_id, user_id, token_hash, token_prefix, token_encrypted)
			VALUES (?, ?, ?, 'abcdef123456', '\x01')`, *dst, target.ID, sha256Of(uuid.NewString()))
		mustExec(`INSERT INTO subscription_usage_daily (subscription_id, day, bytes) VALUES (?, current_date, 100)`, *dst)
	}
	if err := e.row(ctx, `INSERT INTO orders (order_no, user_id, kind, subtotal_amount, total_amount, payable_amount, expires_at, subscription_id, subscription_label)
		VALUES (?, ?, 'new', 10, 10, 10, now() + interval '1 day', ?, '我的线路') RETURNING id`, "PG"+strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:10]), target.ID, subB).Scan(&orderID); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO tickets (ticket_no, user_id, subject, category, priority, sla_first_response_due, sla_resolution_due)
		VALUES (?, ?, '清除测试工单', 'other', 'normal', now() + interval '12 hours', now() + interval '72 hours') RETURNING id`, ticketNo(t), target.ID).Scan(&ticketID); err != nil {
		t.Fatal(err)
	}
	mustExec(`INSERT INTO ticket_messages (ticket_id, author_kind, author_id, body) VALUES (?, 'user', ?, '你好')`, ticketID, target.ID)
	mustExec(`INSERT INTO notification_inbox (user_id, template_code, subject, body) VALUES (?, 't', 's', 'b')`, target.ID)
	mustExec(`INSERT INTO guard_verdicts (user_id, verdict, score, rules) VALUES (?, 'watch', 10, 1)`, target.ID)
	mustExec(`INSERT INTO guard_gateway_history (source_id, batch_id, kind, at, user_id, ip, source_quality, summary, evidence, sha256)
		VALUES (?, ?, 'request', now(), ?, '127.0.0.1', 'loopback', '历史来源', '\x01', decode(repeat('00',32),'hex'))`, "legacy:request:"+fmt.Sprint(time.Now().UnixNano()), uuid.New(), target.ID)
	// 分流规则审计（00178）按订阅的 node_uid 记命中次数：两份订阅各一行，另有一行不属于他的对照行要留着。
	// 订阅 A 清除后整行删掉，事后已不能经 subscriptions 查到它的 node_uid，所以先记下两份的 node_uid。
	var auditID int64
	var auditServer uuid.UUID
	if err := e.row(ctx, `INSERT INTO audit_names (name) VALUES (?) RETURNING id`, "pg-"+uuid.NewString()[:8]).Scan(&auditID); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO servers (name) VALUES (?) RETURNING id`, "pg-purge-"+uuid.NewString()[:8]).Scan(&auditServer); err != nil {
		t.Fatal(err)
	}
	var uids [2]int64
	for i, sub := range []uuid.UUID{subA, subB} {
		if err := e.row(ctx, `INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits)
			SELECT node_uid, current_date, ?, ?, 3 FROM subscriptions WHERE id = ? RETURNING node_uid`, auditID, auditServer, sub).Scan(&uids[i]); err != nil {
			t.Fatal(err)
		}
	}
	otherUID := uids[0] + uids[1] + 1_000_000 // 不属于任何订阅的 node_uid，清除时不该被动到
	mustExec(`INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits) VALUES (?, current_date, ?, ?, 7)`, otherUID, auditID, auditServer)
	// 00202（原号 00179）补删的表：在要删的订阅 A、保留的订阅 B 和工单消息上各挂一份（replica 下外键不级联，漏删就是悬空行）
	for i, sub := range []uuid.UUID{subA, subB} {
		mustExec(`INSERT INTO guard_sub_rule_hits (subscription_id, owner_user_id, rule_code, score) VALUES (?, ?, 'pg-rule', 5)`, sub, target.ID)
		mustExec(`INSERT INTO guard_sub_verdicts (subscription_id, owner_user_id, verdict, score, rules) VALUES (?, ?, 'watch', 5, 1)`, sub, target.ID)
		mustExec(`INSERT INTO access_packed_daily (node_uid, day, n, origin_ids, blob)
			SELECT node_uid, current_date - ?::int, 1, '{1}', '\x0102' FROM subscriptions WHERE id = ?`, i, sub)
		mustExec(`INSERT INTO guard_events (scope, verdict, reason, token_hash)
			SELECT 'subscription', 'observe', 'pg', encode(token_hash, 'hex') FROM subscription_credentials WHERE subscription_id = ?`, sub)
	}
	mustExec(`INSERT INTO ticket_message_revisions (message_id, body, version, updated_by)
		SELECT id, '改过的正文', 2, ? FROM ticket_messages WHERE ticket_id = ?`, target.ID, ticketID)
	mustExec(`INSERT INTO guard_insider_account_events (user_id, action, reason) VALUES (?, 'add', '测试')`, target.ID)
	// 注册会话只存明文邮箱：本人的随注销删掉（00202 的触发器，原号 00179），别人的不动
	otherEmail := uniqEmail(t, "purge-other")
	for _, em := range []string{email, otherEmail} {
		mustExec(`INSERT INTO registration_sessions (token_hash, email, status, expires_at)
			VALUES (sha256(convert_to(?, 'UTF8')), ?, 'pending', now() + interval '1 hour')`, em+"-tok", em)
	}
	// 迁入账号可能只有旧口令、没有 user_passwords 行：00093 的清理触发器清不到它
	mustExec(`DELETE FROM user_passwords WHERE user_id = ?`, target.ID)
	mustExec(`INSERT INTO user_legacy_passwords (user_id, algo, hash) VALUES (?, 'bcrypt', ?)`, target.ID, "$2y$10$"+strings.Repeat("a", 53))
	var tokenHashes string
	if err := e.row(ctx, `SELECT string_agg(encode(token_hash, 'hex'), ',') FROM subscription_credentials WHERE user_id = ?`, target.ID).Scan(&tokenHashes); err != nil {
		t.Fatal(err)
	}

	// 预览：只读，条数对得上
	info, err := e.svc.PurgePreview(actx, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info.Counts["tickets"] != 1 || info.Counts["ticket_messages"] != 1 || info.Counts["subscriptions_deleted"] != 1 ||
		info.Counts["subscriptions_kept"] != 1 || info.Counts["subscription_events"] != 2 || info.Counts["orders_kept"] != 1 {
		t.Fatalf("预览条数 %+v", info.Counts)
	}
	if count(`SELECT count(*) FROM tickets WHERE user_id = ?`, target.ID) != 1 {
		t.Fatal("预览不该删任何东西")
	}

	// 访问留证打包块 2 + 分流规则审计日汇总 2（对照行不算）
	if info.Counts["subscription_logs"] != 4 {
		t.Errorf("预览的订阅日志条数应含分流规则审计：%+v", info.Counts)
	}
	// 网关历史 1 + 风控判定 1 + 订阅风控（命中、判定各 2）+ 内鬼组记录 1 + 拦截记录 2
	if info.Counts["guard_records"] != 9 {
		t.Fatalf("预览必须含网关历史：%+v", info.Counts)
	}
	// 原因超长：整笔不动
	if _, err := e.svc.PurgeUser(actx, target.ID, strings.Repeat("长", 501)); err == nil {
		t.Fatal("原因超过 500 字应拒绝")
	}
	if count(`SELECT count(*) FROM tickets WHERE user_id = ?`, target.ID) != 1 {
		t.Fatal("校验失败不该删任何东西")
	}
	// 自己与管理员不能删
	if _, err := e.svc.PurgeUser(actx, authnUserID(t, actx), "试一下删自己"); err == nil {
		t.Fatal("不能删自己")
	}

	res, err := e.svc.PurgeUser(actx, target.ID, "用户要求删除全部数据")
	if err != nil {
		t.Fatal(err)
	}
	if res.Counts["tickets"] != 1 || res.Counts["subscriptions_deleted"] != 1 {
		t.Fatalf("结果条数 %+v", res.Counts)
	}

	// 该删的删了
	for _, q := range []string{
		`SELECT count(*) FROM tickets WHERE user_id = ?`,
		`SELECT count(*) FROM notification_inbox WHERE user_id = ?`,
		`SELECT count(*) FROM guard_verdicts WHERE user_id = ?`,
		`SELECT count(*) FROM guard_gateway_history WHERE user_id = ?`,
		`SELECT count(*) FROM subscription_credentials WHERE user_id = ?`,
		`SELECT count(*) FROM subscription_events WHERE subscription_id IN (SELECT id FROM subscriptions WHERE user_id = ?)`,
		`SELECT count(*) FROM subscription_usage_daily WHERE subscription_id IN (SELECT id FROM subscriptions WHERE user_id = ?)`,
		`SELECT count(*) FROM guard_sub_rule_hits WHERE owner_user_id = ?`,
		`SELECT count(*) FROM guard_sub_verdicts WHERE owner_user_id = ?`,
		`SELECT count(*) FROM access_packed_daily WHERE node_uid IN (SELECT node_uid FROM subscriptions WHERE user_id = ?)`,
		`SELECT count(*) FROM guard_insider_account_events WHERE user_id = ?`,
		`SELECT count(*) FROM user_legacy_passwords WHERE user_id = ?`,
	} {
		if n := count(q, target.ID); n != 0 {
			t.Fatalf("应已清空：%s → %d", q, n)
		}
	}
	// 被删的订阅 A、保留的订阅 B 的命中汇总都要清掉，别人的对照行留着
	for i, uid := range uids {
		if n := count(`SELECT count(*) FROM audit_daily WHERE node_uid = ?`, uid); n != 0 {
			t.Errorf("订阅 %s 的分流规则审计日汇总应已清空，还剩 %d 行", []string{"A（删除）", "B（保留）"}[i], n)
		}
	}
	if count(`SELECT count(*) FROM audit_daily WHERE node_uid = ?`, otherUID) != 1 {
		t.Fatal("不属于他的分流规则审计日汇总不该被删")
	}
	if count(`SELECT count(*) FROM ticket_messages WHERE ticket_id = ?`, ticketID) != 0 {
		t.Fatal("工单消息应已删")
	}
	if count(`SELECT count(*) FROM registration_sessions WHERE email = ?`, email) != 0 ||
		count(`SELECT count(*) FROM registration_sessions WHERE email = ?`, otherEmail) != 1 {
		t.Fatal("应只删本人邮箱的注册会话")
	}
	if count(`SELECT count(*) FROM guard_events WHERE token_hash = ANY(string_to_array(?, ','))`, tokenHashes) != 0 {
		t.Fatal("令牌对应的拦截记录应已删")
	}
	if count(`SELECT count(*) FROM ticket_message_revisions r WHERE NOT EXISTS (SELECT 1 FROM ticket_messages m WHERE m.id = r.message_id)`) != 0 {
		t.Fatal("工单消息的修订应随消息删掉")
	}
	// 等价于 pg_restore --exit-on-error 能恢复：库里任何外键都不指向不存在的行
	assertNoDanglingForeignKeys(t, e, ctx)
	if count(`SELECT count(*) FROM subscriptions WHERE id = ?`, subA) != 0 {
		t.Fatal("没被引用的订阅应整行删除")
	}

	// 该留的留着：被订单引用的订阅（名称清空）、订单、用户空壳
	if count(`SELECT count(*) FROM subscriptions WHERE id = ? AND label IS NULL`, subB) != 1 {
		t.Fatal("被订单引用的订阅应保留且名称清空")
	}
	if count(`SELECT count(*) FROM orders WHERE id = ? AND subscription_id = ? AND subscription_label IS NULL`, orderID, subB) != 1 {
		t.Fatal("订单应保留，订阅引用不变，订阅名称清空")
	}
	var status, mail string
	if err := e.row(ctx, `SELECT status, email FROM users WHERE id = ?`, target.ID).Scan(&status, &mail); err != nil {
		t.Fatal(err)
	}
	if status != StatusDeleted || mail != DeletedEmail(target.ID) {
		t.Fatalf("用户行应是注销空壳：%s %s", status, mail)
	}
	if e.auditCount(ctx, ActionPurged, target.ID) != 1 {
		t.Fatal("应写一条 user.purged 审计")
	}

	// 记了邮箱指纹，没有邮箱明文
	if count(`SELECT count(*) FROM purged_identities WHERE purged_user_id = ? AND email_hmac = decode(?, 'hex')`, target.ID, hex.EncodeToString(e.svc.purgedEmailHMAC(email))) != 1 {
		t.Fatal("应记一条邮箱指纹")
	}

	// 对已注销的空壳再清一遍：不报错、不再记指纹；原因选填（11-10 起），不填也行
	if _, err := e.svc.PurgeUser(actx, target.ID, ""); err != nil {
		t.Fatalf("对已清除的账号再清一遍不该报错：%v", err)
	}
	if count(`SELECT count(*) FROM purged_identities WHERE purged_user_id = ?`, target.ID) != 1 {
		t.Fatal("重复清除不该再记指纹")
	}

	// 同邮箱（大小写不同）再注册：标出来，详情里能查到，写一条审计
	again := e.mkUser(t, ctx, upperFirst(email), "Passw0rdLong1")
	hist, err := e.svc.PurgedHistory(ctx, again.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].PurgedUserID != target.ID || hist[0].Reason != "用户要求删除全部数据" {
		t.Fatalf("再注册应标出此前的彻底删除：%+v", hist)
	}
	if e.auditCount(ctx, ActionReregistered, again.ID) != 1 {
		t.Fatal("应写一条再注册审计")
	}
	// 没删过的邮箱注册不标记
	fresh := e.mkUser(t, ctx, uniqEmail(t, "fresh"), "Passw0rdLong1")
	if hist, _ := e.svc.PurgedHistory(ctx, fresh.ID); len(hist) != 0 {
		t.Fatalf("没删过的邮箱不该被标记：%+v", hist)
	}
}

func sha256Of(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return string(s[0]-32) + s[1:]
}

func authnUserID(t *testing.T, ctx context.Context) uuid.UUID {
	t.Helper()
	p, err := principal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return p.UserID
}

func ticketNo(t *testing.T) string {
	t.Helper()
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "TK20260101-" + base32.StdEncoding.EncodeToString(b)
}

// assertNoDanglingForeignKeys 逐条外键核对：引用列非空、被引用的行却不存在的就报出来。
// replica 下删行不跑外键，这类行在备份恢复（pg_restore --exit-on-error 重建外键）时会让恢复中断。
func assertNoDanglingForeignKeys(t *testing.T, e *env, ctx context.Context) {
	t.Helper()
	var fks []struct {
		Tbl     string `json:"tbl"`
		Cols    string `json:"cols"`
		Ref     string `json:"ref"`
		RefCols string `json:"ref_cols"`
	}
	var raw []byte
	if err := e.row(ctx, `
		SELECT json_agg(f) FROM (SELECT c.conrelid::regclass::text AS tbl, c.confrelid::regclass::text AS ref,
		       (SELECT string_agg(format('%I', a.attname), ',' ORDER BY k.i) FROM unnest(c.conkey) WITH ORDINALITY k(n, i)
		          JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.n) AS cols,
		       (SELECT string_agg(format('%I', a.attname), ',' ORDER BY k.i) FROM unnest(c.confkey) WITH ORDINALITY k(n, i)
		          JOIN pg_attribute a ON a.attrelid = c.confrelid AND a.attnum = k.n) AS ref_cols
		  FROM pg_constraint c JOIN pg_namespace ns ON ns.oid = c.connamespace
		 WHERE c.contype = 'f' AND ns.nspname = 'public') f`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &fks); err != nil {
		t.Fatal(err)
	}
	if len(fks) < 50 {
		t.Fatalf("外键清单不对：只读到 %d 条", len(fks))
	}
	for _, fk := range fks {
		q := fmt.Sprintf(`SELECT count(*) FROM %s x WHERE (%s) IS NOT NULL AND NOT EXISTS (SELECT 1 FROM %s r WHERE (r.%s) = (x.%s))`,
			fk.Tbl, prefixCols("x.", fk.Cols), fk.Ref, strings.ReplaceAll(fk.RefCols, ",", ",r."), strings.ReplaceAll(fk.Cols, ",", ",x."))
		var n int64
		if err := e.row(ctx, q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if n != 0 {
			t.Errorf("%s 有 %d 行指向 %s 里不存在的行", fk.Tbl, n, fk.Ref)
		}
	}
}

func prefixCols(p, cols string) string {
	parts := strings.Split(cols, ",")
	for i := range parts {
		parts[i] = p + parts[i]
	}
	return strings.Join(parts, ",")
}

// 生效中的订阅或余额挡住彻底删除（Q4，用户 11-30 定）：预览列出份数、余额与原因，删除同样拒、什么都不动；
// 订阅只是过期（不生效）不挡；两样都清掉后能删。
func TestPGPurgeBlockedByHoldings(t *testing.T) {
	e, ctx, f := adminEnv(t)
	e.svc.UseAccountCloser(&fakeCloser{})
	e.svc.UseOrderCanceller(&fakeCanceller{})
	e.svc.UseCommissionVoider(&fakeVoider{})
	e.svc.UseTelegramUnbinder(&fakeUnbinder{})
	actx := adminCtx(t, e, ctx)
	target := e.mkUser(t, ctx, uniqEmail(t, "purge-hold"), "Passw0rdLong1")

	f.subs.admin[target.ID] = AdminUserSubs{Subscriptions: []AdminSub{{ID: uuid.New(), Live: true}, {ID: uuid.New(), Live: false}}}
	f.wallets.bal[target.ID] = decimal.RequireFromString("12.30")
	info, err := e.svc.PurgePreview(actx, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info.ActiveSubscriptions != 1 || !info.Balance.Equal(decimal.RequireFromString("12.3")) || len(info.Blockers) != 2 ||
		!strings.Contains(info.Blockers[0], "1 份生效中的订阅") || !strings.Contains(info.Blockers[1], "12.30 元") {
		t.Fatalf("预览 %+v", info)
	}
	if _, err := e.svc.PurgeUser(actx, target.ID, ""); errs.As(err) == nil || errs.As(err).Code != errs.Conflict {
		t.Fatalf("有生效订阅与余额应 409，得 %v", err)
	}
	var status string
	if err := e.row(ctx, `SELECT status FROM users WHERE id = ?`, target.ID).Scan(&status); err != nil || status == StatusDeleted {
		t.Fatalf("拒了就不该注销：%s %v", status, err)
	}

	// 只剩余额：照样拒
	f.subs.admin[target.ID] = AdminUserSubs{Subscriptions: []AdminSub{{ID: uuid.New(), Live: false}}}
	if _, err := e.svc.PurgeUser(actx, target.ID, ""); errs.As(err) == nil || !strings.Contains(errs.As(err).Message, "余额") {
		t.Fatalf("只剩余额也应拒，得 %v", err)
	}
	// 可用余额为 0、但待付订单冻结着钱：彻底删除会取消订单、钱回到余额，照样拒，预览也算进去
	f.wallets.bal[target.ID] = decimal.Zero
	f.wallets.held = map[uuid.UUID]decimal.Decimal{target.ID: decimal.RequireFromString("5")}
	info, err = e.svc.PurgePreview(actx, target.ID)
	if err != nil || !info.Balance.Equal(decimal.RequireFromString("5")) || len(info.Blockers) != 1 ||
		!strings.Contains(info.Blockers[0], "5.00 元冻结在待付订单里") {
		t.Fatalf("冻结的余额也要拦：%+v %v", info, err)
	}
	if _, err := e.svc.PurgeUser(actx, target.ID, ""); errs.As(err) == nil || !strings.Contains(errs.As(err).Message, "待付订单") {
		t.Fatalf("冻结的余额也应拒，得 %v", err)
	}
	f.wallets.held = nil
	info, err = e.svc.PurgePreview(actx, target.ID)
	if err != nil || len(info.Blockers) != 0 {
		t.Fatalf("清掉后不该再有阻挡：%+v %v", info, err)
	}
	if _, err := e.svc.PurgeUser(actx, target.ID, ""); err != nil {
		t.Fatalf("清掉后应能删：%v", err)
	}
}

// purgeRaceCanceller 模拟：取消待付单时，这张单刚被并发结算付掉、开出了一份生效订阅（真实的取消要等结算提交才读得到）。
type purgeRaceCanceller struct {
	f      *opsFakes
	target uuid.UUID
}

func (c *purgeRaceCanceller) CancelUserPending(context.Context, uuid.UUID) (int, error) {
	c.f.subs.admin[c.target] = AdminUserSubs{Subscriptions: []AdminSub{{ID: uuid.New(), Live: true}}}
	return 0, nil
}

func (c *purgeRaceCanceller) CancelUserPendingBySystem(ctx context.Context, userID uuid.UUID) (int, error) {
	return c.CancelUserPending(ctx, userID)
}

// purgeRaceCloser 照真实的 CloseUserSubscriptions 把生效订阅停掉。
type purgeRaceCloser struct {
	f      *opsFakes
	target uuid.UUID
}

func (c *purgeRaceCloser) CloseUserSubscriptions(context.Context, uuid.UUID, string) (int, error) {
	c.f.subs.admin[c.target] = AdminUserSubs{Subscriptions: []AdminSub{{ID: uuid.New(), Live: false}}}
	return 1, nil
}

// TestPGPurgeRechecksAfterCancellingPending：第二次核对持有排在取消待付单之后、停订阅之前（PR #79 审查阻塞 2）。
// 修之前排在整个注销之后，那时订阅已被停掉，核对恒过，并发结算开出的订阅被停掉、物理删除，钱不退。
func TestPGPurgeRechecksAfterCancellingPending(t *testing.T) {
	e, ctx, f := adminEnv(t)
	actx := adminCtx(t, e, ctx)
	target := e.mkUser(t, ctx, uniqEmail(t, "purge-race"), "Passw0rdLong1")
	e.svc.UseAccountCloser(&purgeRaceCloser{f: f, target: target.ID})
	e.svc.UseOrderCanceller(&purgeRaceCanceller{f: f, target: target.ID})
	e.svc.UseCommissionVoider(&fakeVoider{})
	e.svc.UseTelegramUnbinder(&fakeUnbinder{})
	f.subs.admin[target.ID] = AdminUserSubs{}
	_, err := e.svc.PurgeUser(actx, target.ID, "")
	if errs.As(err) == nil || errs.As(err).Code != errs.Conflict || !strings.Contains(errs.As(err).Message, "生效中的订阅") {
		t.Fatalf("注销途中冒出一份生效订阅，应 409，得 %v", err)
	}
	var status string
	if err := e.row(ctx, `SELECT status FROM users WHERE id = ?`, target.ID).Scan(&status); err != nil || status == StatusDeleted {
		t.Fatalf("拒了就整笔回滚、不该注销：%s %v", status, err)
	}
}

// TestPGPurgeBlockedByResellerAndPaidGrants：他卖出的分销订阅还在生效、或还有有效的付费节点授权，也挡着彻底删除（协调线程 12-01 定）。
func TestPGPurgeBlockedByResellerAndPaidGrants(t *testing.T) {
	e, ctx, f := adminEnv(t)
	e.svc.UseAccountCloser(&fakeCloser{})
	e.svc.UseOrderCanceller(&fakeCanceller{})
	e.svc.UseCommissionVoider(&fakeVoider{})
	e.svc.UseTelegramUnbinder(&fakeUnbinder{})
	actx := adminCtx(t, e, ctx)
	target := e.mkUser(t, ctx, uniqEmail(t, "purge-sold"), "Passw0rdLong1")
	f.subs.holdings = map[uuid.UUID]PurgeHoldings{target.ID: {ResellerSubscriptions: 3, PaidNodeGrants: 2}}
	info, err := e.svc.PurgePreview(actx, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info.ResellerSubscriptions != 3 || info.PaidNodeGrants != 2 || len(info.Blockers) != 2 ||
		!strings.Contains(info.Blockers[0], "卖出的 3 份订阅") || !strings.Contains(info.Blockers[1], "2 条付费买的节点授权") {
		t.Fatalf("预览 %+v", info)
	}
	if _, err := e.svc.PurgeUser(actx, target.ID, ""); errs.As(err) == nil || errs.As(err).Code != errs.Conflict {
		t.Fatalf("应 409，得 %v", err)
	}
	f.subs.holdings = map[uuid.UUID]PurgeHoldings{target.ID: {PaidNodeGrants: 1}}
	if _, err := e.svc.PurgeUser(actx, target.ID, ""); errs.As(err) == nil || !strings.Contains(errs.As(err).Message, "节点授权") {
		t.Fatalf("只剩付费授权也应拒，得 %v", err)
	}
	f.subs.holdings = nil
	if _, err := e.svc.PurgeUser(actx, target.ID, ""); err != nil {
		t.Fatalf("都清掉后应能删：%v", err)
	}
}
