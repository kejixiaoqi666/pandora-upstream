package service

import (
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/notify/model"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// 日报：开关关着不写；开着写一条管理员投递（user_id 空），变量按昨日对前日；同一天再写撞去重键。
func TestNotifyAdminsDailyPG(t *testing.T) {
	e := newPG(t)
	chat := int64(-1001987654399)
	e.st.tg = settingssvc.Telegram{Enabled: true, BotUsername: "admin_bot", BotToken: "123:abc", HasToken: true, AdminChatID: &chat}
	r := DailyReport{
		Date: time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC),
		Day: DailyDay{OrderRevenue: decimal.RequireFromString("100"), TopupRevenue: decimal.RequireFromString("20"),
			NewOrders: 3, RenewOrders: 5, Signups: 7, TicketsNew: 2},
		Prev:        DailyDay{OrderRevenue: decimal.RequireFromString("100"), NewOrders: 1, RenewOrders: 5, Signups: 9, TicketsNew: 2},
		TicketsOpen: 4, NodesOnline: 48, NodesTotal: 50,
	}

	if sent, err := e.svc.NotifyAdminsDaily(e.ctx, r); err != nil || sent {
		t.Fatalf("开关关着：sent=%v err=%v", sent, err)
	}

	e.st.tgx = settingssvc.TelegramExtras{AdminDailyReport: true}
	if sent, err := e.svc.NotifyAdminsDaily(e.ctx, r); err != nil || !sent {
		t.Fatalf("开关开着：sent=%v err=%v", sent, err)
	}
	if sent, err := e.svc.NotifyAdminsDaily(e.ctx, r); err != nil || sent {
		t.Fatalf("同一天第二次应撞去重键：sent=%v err=%v", sent, err)
	}

	var rows []struct {
		ID         uuid.UUID
		UserID     *uuid.UUID
		PayloadEnc []byte
	}
	if err := e.scan(e.ctx, &rows, `SELECT id, user_id, payload_enc FROM notification_deliveries WHERE template_code = ?`, codeAdminDailyReport); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].UserID != nil {
		t.Fatalf("应有 1 条无用户的日报投递，实际 %+v", rows)
	}
	p := noticeOpenPayload(t, e, model.Delivery{ID: rows[0].ID, PayloadEnc: rows[0].PayloadEnc})
	want := map[string]string{
		"date":           "2026-11-28",
		"revenue":        "120.00 元（↑ 20.00 元，+20.0%）",
		"revenue_orders": "100.00 元（持平）",
		"revenue_topup":  "20.00 元（↑ 20.00 元）",
		"new_orders":     "3 单（↑ 2）",
		"renew_orders":   "5 单（持平）",
		"signups":        "7（↓ 2）",
		"tickets_new":    "2（持平）",
		"tickets_open":   "4",
		"nodes":          "48 / 50",
	}
	for k, v := range want {
		if p.Vars[k] != v {
			t.Errorf("%s = %q，应为 %q", k, p.Vars[k], v)
		}
	}
}
