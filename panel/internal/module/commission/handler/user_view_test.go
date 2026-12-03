package handler

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/commission/service"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// 后台按路径里的用户读「我的佣金」：读的是路径里的人，形状与用户端一致，第 2、3 级不带来源。
func TestAdminUserCommission(t *testing.T) {
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	f := &fakeSvc{my: service.MyCommission{
		Summary: service.Summary{Scope: "every_order", RatePercent: 10, TotalEarned: decimal.RequireFromString("5.50")},
		Entries: []service.EntryView{
			{Amount: decimal.RequireFromString("5.50"), Base: decimal.RequireFromString("55"), RateBP: 1000, Level: 1, SharePercent: 100, Status: "available", CreatedAt: now, FrozenUntil: now, OrderNo: "N1", From: "al***@x.test"},
		},
		Withdrawals: []service.WithdrawalView{},
		Transfers:   []service.TransferView{},
	}}
	e := newEngine(f, true, nil)
	id := uuid.New()
	w := do(e, http.MethodGet, "/v1/users/"+id.String()+"/commission", "")
	if w.Code != http.StatusOK {
		t.Fatalf("状态 %d %s", w.Code, w.Body)
	}
	if f.gotMyUser != id {
		t.Fatalf("应读路径里的用户 %s，读了 %s", id, f.gotMyUser)
	}
	for _, want := range []string{`"total_earned":550`, `"order_no":"N1"`, `"from":"al***@x.test"`, `"transfers":[]`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("响应缺 %s：%s", want, w.Body)
		}
	}
	if w := do(e, http.MethodGet, "/v1/users/not-a-uuid/commission", ""); w.Code != http.StatusNotFound {
		t.Fatalf("坏 id 应 404，得到 %d", w.Code)
	}
}
