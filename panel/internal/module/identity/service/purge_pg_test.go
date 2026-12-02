package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 彻底删除（00118）：真库逐表核对「该删的删、该留的留、记了指纹、再注册会标出」。
func TestPGPurgeUser(t *testing.T) {
	e, ctx := newEnv(t)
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

	if info.Counts["guard_records"] != 2 {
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
	} {
		if n := count(q, target.ID); n != 0 {
			t.Fatalf("应已清空：%s → %d", q, n)
		}
	}
	if count(`SELECT count(*) FROM ticket_messages WHERE ticket_id = ?`, ticketID) != 0 {
		t.Fatal("工单消息应已删")
	}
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
