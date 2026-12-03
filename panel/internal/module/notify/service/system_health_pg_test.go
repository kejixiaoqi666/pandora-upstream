package service

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// 系统状态的投递读数：最老排队与送达耗时只看非营销模板，24 小时计数按建立时间。
func TestDeliveryCountsWaitAndLatencyPG(t *testing.T) {
	e := newPG(t)
	if !slices.Contains(marketingCodes(), TemplateBroadcast) {
		t.Fatalf("营销模板应含群发：%v", marketingCodes())
	}
	var n int
	// 事务内清空，测试结束回滚
	if err := e.scan(e.ctx, &n, `WITH d AS (DELETE FROM notification_deliveries RETURNING 1) SELECT count(*) FROM d`); err != nil {
		t.Fatal(err)
	}
	for range 7 {
		e.send(t, "auth.email_verify")
	}
	var ids []uuid.UUID
	if err := e.scan(e.ctx, &ids, `SELECT id FROM notification_deliveries ORDER BY id`); err != nil || len(ids) != 7 {
		t.Fatalf("ids=%d err=%v", len(ids), err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	set := func(id uuid.UUID, q string, args ...any) {
		t.Helper()
		var one int
		if err := e.scan(e.ctx, &one, `UPDATE notification_deliveries SET `+q+` WHERE id = ? RETURNING 1`, append(args, id)...); err != nil || one != 1 {
			t.Fatalf("改 %s：%v", q, err)
		}
	}
	sent := `status = 'sent', payload_enc = NULL, created_at = ?, sent_at = ?, template_code = ?`
	set(ids[0], sent, now.Add(-time.Hour), now.Add(-time.Hour+10*time.Second), "auth.email_verify")
	set(ids[1], sent, now.Add(-2*time.Hour), now.Add(-2*time.Hour+30*time.Second), "auth.email_verify")
	set(ids[2], sent, now.Add(-3*time.Hour), now.Add(-2*time.Hour), TemplateBroadcast)               // 营销：不进耗时
	set(ids[3], sent, now.Add(-30*time.Hour), now.Add(-30*time.Hour+time.Hour), "auth.email_verify") // 24 小时外
	set(ids[4], `created_at = ?`, now.Add(-40*time.Minute))                                          // 最老的非营销排队
	set(ids[5], `created_at = ?, template_code = ?`, now.Add(-5*time.Hour), TemplateBroadcast)       // 营销排队：不算等待
	set(ids[6], `status = 'failed', payload_enc = NULL, created_at = ?`, now.Add(-2*time.Hour))

	m, err := e.svc.DeliveryCountsByChannel(e.ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	c := m["email"]
	if c.Queued != 2 || c.Failed != 1 || c.Failed24h != 1 || c.Sent24h != 3 {
		t.Fatalf("计数 %+v", c)
	}
	if c.OldestQueuedAt == nil || !c.OldestQueuedAt.Equal(now.Add(-40*time.Minute)) {
		t.Fatalf("最老排队应是 40 分钟前那条：%v", c.OldestQueuedAt)
	}
	if c.SentP50 == nil || *c.SentP50 != 20 || c.SentP95 == nil || *c.SentP95 != 29 {
		t.Fatalf("耗时只算两条非营销（10、30 秒）：p50=%v p95=%v", c.SentP50, c.SentP95)
	}
}

// 系统组件告警进告警中心：来源 system（迁移 00133 的 CHECK 放行）、级别严重，同一组件同一天只一条。
func TestRaiseSystemAlertPG(t *testing.T) {
	e := newPG(t)
	e.st.tg = settingssvc.Telegram{Enabled: false}
	comp := "task_queues_" + uuid.NewString()[:8]
	in := SystemAlert{Component: comp, Name: "任务队列", Message: "没有在运行的 worker", Day: "20261110"}
	for range 2 {
		if err := e.svc.RaiseSystemAlert(e.ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	a := alertByTitle(t, e, "系统组件不可用：任务队列")
	if a.Source != AlertSourceSystem || a.Severity != AlertCritical || a.Hits != 2 || a.Detail != "没有在运行的 worker" {
		t.Fatalf("系统告警 %+v", a)
	}
	in.Day = "20261111"
	if err := e.svc.RaiseSystemAlert(e.ctx, in); err != nil {
		t.Fatal(err)
	}
	page, err := e.svc.ListAlerts(e.ctx, true, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	same := 0
	for _, x := range page.Items {
		if x.Title == a.Title {
			same++
		}
	}
	if same != 2 {
		t.Fatalf("换一天应是新的一条，现在 %d 条", same)
	}
	if err := e.svc.RaiseSystemAlert(e.ctx, SystemAlert{Component: comp, Day: "bad"}); err == nil {
		t.Fatal("日期不对应报错")
	}
}

// 收款异常进告警中心：来源 payment（迁移 00185 的 CHECK 放行）、级别警告，同一去重键（同一条渠道事件）只一条。
func TestRaisePaymentAlertPG(t *testing.T) {
	e := newPG(t)
	title := "渠道退款没有自动处理：" + uuid.NewString()[:8]
	in := paymentsvc.Alert{Key: "payment_refund:" + uuid.NewString(), Title: title, Detail: "退款 9.90 元", Advice: "人工核对"}
	for range 2 {
		if err := e.svc.RaisePaymentAlert(e.ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	a := alertByTitle(t, e, title)
	if a.Source != AlertSourcePayment || a.Severity != AlertWarn || a.Hits != 2 || a.Detail != "退款 9.90 元" {
		t.Fatalf("收款告警 %+v", a)
	}
}
