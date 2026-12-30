package app

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
)

// 规则审计的两个读口经真实装配（access → app 的 guardAudit → subscription → security 补邮箱；identity 按账号取订阅号）：
// 安全中心按订阅逐份列出称呼、主人与邮箱，不按账号合并；用户详情每个账号只读到自己全部订阅的命中，读不到别人的。
func TestAuditReadsThroughStackPG(t *testing.T) {
	s := newStack(t)
	ctx := t.Context()
	_, admin := s.admin()
	userA, _ := s.user()
	userB, _ := s.user()
	var emailA, emailB string
	s.scan(`SELECT email FROM users WHERE id = ?`, []any{userA}, &emailA)
	s.scan(`SELECT email FROM users WHERE id = ?`, []any{userB}, &emailB)
	plan, _ := s.plan(100)
	makeSub := func(user uuid.UUID, label any) (uuid.UUID, int64) {
		var id uuid.UUID
		var uid int64
		s.scan(`INSERT INTO subscriptions(user_id,plan_id,plan_version_id,current_period_start,current_period_end,snapshot_amount,snapshot_interval,snapshot_interval_count,label)
			SELECT ?,id,current_version_id,now(),now()+interval '4 days',10,'month',1,? FROM plans WHERE id=? RETURNING id, node_uid`, []any{user, label, plan}, &id, &uid)
		return id, uid
	}
	a1, a1uid := makeSub(userA, "主力")
	a2, a2uid := makeSub(userA, nil)
	b1, b1uid := makeSub(userB, nil)

	name := "栈审计-" + randHex(12)
	ids, err := s.svc.access.EnsureAuditNames(ctx, []string{name})
	if err != nil {
		t.Fatal(err)
	}
	var server uuid.UUID
	s.scan(`INSERT INTO servers (name) VALUES (?) RETURNING id`, []any{"audit-stack-" + randHex(6)}, &server)
	id := ids[strings.ToLower(name)] // 键是小写后的审计名
	if _, err := s.svc.access.IngestAudit(ctx, server, "r-"+randHex(6), []accesssvc.AuditHit{
		{NodeUID: a1uid, AuditID: id, Hits: 5}, {NodeUID: b1uid, AuditID: id, Hits: 4}, {NodeUID: a2uid, AuditID: id, Hits: 3},
	}); err != nil {
		t.Fatal(err)
	}

	code, body := s.api(s.adm, admin, http.MethodGet, "/v1/guard/audit-rules?days=1", "")
	if code != http.StatusOK {
		t.Fatalf("规则审计 %d %s", code, body)
	}
	type top struct {
		SubscriptionID uuid.UUID `json:"subscription_id"`
		Label          string    `json:"label"`
		UserID         uuid.UUID `json:"user_id"`
		Email          string    `json:"email"`
		Hits           int64     `json:"hits"`
	}
	rules := decode[struct {
		Rules []struct {
			Name string
			Hits int64
			Subs int64
			Top  []top
		}
	}](t, body).Rules
	var got *struct {
		Name string
		Hits int64
		Subs int64
		Top  []top
	}
	for i := range rules {
		if rules[i].Name == name {
			got = &rules[i]
		}
	}
	want := []top{
		{SubscriptionID: a1, Label: "主力", UserID: userA, Email: emailA, Hits: 5},
		{SubscriptionID: b1, UserID: userB, Email: emailB, Hits: 4},
		{SubscriptionID: a2, UserID: userA, Email: emailA, Hits: 3},
	}
	if got == nil || got.Hits != 12 || got.Subs != 3 || len(got.Top) != len(want) {
		t.Fatalf("汇总不对：%+v", got)
	}
	for i := range want {
		if got.Top[i] != want[i] {
			t.Fatalf("第 %d 份订阅不对（应逐份列出、不按账号合并，带称呼、主人与邮箱）：得 %+v，应为 %+v", i+1, got.Top[i], want[i])
		}
	}

	for _, c := range []struct {
		user uuid.UUID
		hits int64
	}{{userA, 8}, {userB, 4}} {
		code, body := s.api(s.adm, admin, http.MethodGet, "/v1/users/"+c.user.String()+"/audit-hits?days=1", "")
		if code != http.StatusOK {
			t.Fatalf("用户详情 %d %s", code, body)
		}
		var sum int64
		for _, it := range decode[struct {
			Items []struct {
				Name string
				Hits int64
			}
		}](t, body).Items {
			if it.Name == name {
				sum += it.Hits
			}
		}
		if sum != c.hits {
			t.Fatalf("账号 %s 应只读到自己全部订阅的 %d 次，得 %d", c.user, c.hits, sum)
		}
	}
}
