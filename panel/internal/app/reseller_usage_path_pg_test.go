package app

import (
	"github.com/google/uuid"
	"testing"
)

func TestResellerUsageCustomerPath(t *testing.T) {
	s := newStack(t)
	owner, token := s.user()
	other, _ := s.user()
	s.exec(`INSERT INTO resellers(user_id) VALUES (?), (?)`, owner, other)
	plan, _ := s.plan(100)
	makeSub := func(user uuid.UUID, resold bool) uuid.UUID {
		var id uuid.UUID
		s.scan(`INSERT INTO subscriptions(user_id,plan_id,plan_version_id,current_period_start,current_period_end,snapshot_amount,snapshot_interval,snapshot_interval_count,reseller,label) SELECT ?,id,current_version_id,now(),now()+interval '4 days',10,'month',1,?,? FROM plans WHERE id=? RETURNING id`, []any{user, resold, randHex(8), plan}, &id)
		return id
	}
	own := makeSub(owner, true)
	for _, id := range []uuid.UUID{makeSub(other, true), makeSub(owner, false), uuid.New()} {
		code, _ := s.api(s.pub, token, "GET", "/v1/me/reseller/subscriptions/"+id.String()+"/usage", "")
		if code != 404 {
			t.Fatalf("非本人分销份返回 %d，期望 404", code)
		}
	}
	code, resp := s.api(s.pub, token, "GET", "/v1/me/reseller/subscriptions/"+own.String()+"/usage", "")
	if code != 200 {
		t.Fatalf("本人摘要 %d %s", code, resp)
	}
	fields := decode[map[string]any](t, resp)
	if len(fields) != 6 || fields["limit"] != float64(3) {
		t.Fatal("摘要字段或设备上限不符")
	}
	for _, key := range []string{"online", "limit", "first_use", "last_pull", "today", "days"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("缺少 %s", key)
		}
	}
	for _, limit := range []string{"50", "500"} {
		code, resp = s.api(s.pub, token, "GET", "/v1/me/reseller/subscriptions?kind=subscription&expiry=7&plan_id="+plan.String()+"&limit="+limit, "")
		if code != 200 {
			t.Fatalf("筛选 %d %s", code, resp)
		}
		page := decode[struct {
			Total int
			Items []struct{ ID uuid.UUID }
		}](t, resp)
		if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != own {
			t.Fatal("列表或导出范围不符")
		}
	}
}
