package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	resellersvc "github.com/aegispanel/aegis/internal/module/reseller/service"
)

// 分销到期清理走真实装配（identity → order → subscription → commission 的注销链路，合入前审查致命 2）：
// 到期满 30 天的分销订阅与挂靠账号在同一个事务里关、注销，审计记 system；注销被拒（账号有余额）时整份回滚，
// 订阅照旧开着、账号还在，再跑一次状态也不变。原来以空主体调注销，order、commission 回 401，订阅却已单独关掉。
func TestResellerSweepPurgesExpiredAccountAsSystem(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	owner, _ := s.user()
	s.exec(`INSERT INTO resellers(user_id) VALUES (?)`, owner)
	plan, _ := s.plan(100)

	account := func() uuid.UUID {
		u, err := s.svc.identity.CreateUser(ctx, "rs-acc-"+randHex(10)+"@example.test", testPass)
		if err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	// 到期 31 天的分销订阅，挂在 acc 上（记在分销商名下）
	expiredSub := func(acc uuid.UUID) uuid.UUID {
		var id uuid.UUID
		s.scan(`INSERT INTO subscriptions(user_id,plan_id,plan_version_id,current_period_start,current_period_end,snapshot_amount,snapshot_interval,snapshot_interval_count,reseller,label,account_user_id)
			SELECT ?,id,current_version_id,now()-interval '61 days',now()-interval '31 days',10,'month',1,true,?,? FROM plans WHERE id=? RETURNING id`,
			[]any{owner, randHex(8), acc, plan}, &id)
		return id
	}
	subState := func(id uuid.UUID) string {
		var status string
		var closed bool
		s.scan(`SELECT status, renewal_closed_at IS NOT NULL FROM subscriptions WHERE id = ?`, []any{id}, &status, &closed)
		return fmt.Sprintf("%s/closed=%v", status, closed)
	}
	userStatus := func(id uuid.UUID) string {
		var status string
		s.scan(`SELECT status FROM users WHERE id = ?`, []any{id}, &status)
		return status
	}

	okAcc, richAcc := account(), account()
	okSub, richSub := expiredSub(okAcc), expiredSub(richAcc)
	// richAcc 有 12.34 元余额：彻底删除照常拒绝（不吞余额）
	_, adminToken := s.admin()
	if code, resp := s.api(s.adm, adminToken, http.MethodPost, "/v1/users/"+richAcc.String()+"/balance", `{"amount":1234,"reason":"测试：挂靠账号有余额"}`); code != http.StatusOK {
		t.Fatalf("加余额 %d %s", code, resp)
	}
	richBefore := subState(richSub)

	for round := 1; round <= 2; round++ {
		rep, err := s.svc.reseller.SweepExpiredAccounts(ctx, false)
		if err != nil {
			t.Fatalf("第 %d 次清理: %v", round, err)
		}
		if rep.Failed < 1 {
			t.Fatalf("第 %d 次清理：有余额的那份应注销失败：%+v", round, rep)
		}
		if round == 1 && rep.Purged < 1 {
			t.Fatalf("第 1 次清理：没余额的那份应注销：%+v", rep)
		}
		// 注销被拒：订阅没被关、账号还在，也不留「即将注销」的审计
		if got := subState(richSub); got != richBefore {
			t.Fatalf("第 %d 次清理：注销被拒时订阅不该被关：%s → %s", round, richBefore, got)
		}
		if st := userStatus(richAcc); st != identitysvc.StatusActive {
			t.Fatalf("第 %d 次清理：有余额的账号应还在：%s", round, st)
		}
		if n := s.count(`SELECT count(*) FROM audit_events WHERE resource_id = ? AND action IN (?, ?, ?)`,
			richAcc, resellersvc.ActionAccountExpired, identitysvc.ActionDeleted, identitysvc.ActionPurged); n != 0 {
			t.Fatalf("第 %d 次清理：注销被拒时不该留审计：%d", round, n)
		}
	}

	// 注销成功的那份：订阅关了、账号注销了，审计都记 system
	if got := subState(okSub); got != "expired/closed=true" {
		t.Fatalf("到期的分销订阅应关掉：%s", got)
	}
	if st := userStatus(okAcc); st != identitysvc.StatusDeleted {
		t.Fatalf("挂靠账号应已注销：%s", st)
	}
	for _, action := range []string{resellersvc.ActionAccountExpired, identitysvc.ActionDeleted, identitysvc.ActionPurged} {
		if n := s.count(`SELECT count(*) FROM audit_events WHERE resource_id = ? AND action = ? AND actor_kind = 'system' AND actor_id IS NULL`, okAcc, action); n != 1 {
			t.Fatalf("审计 %s 应记一条 system：%d", action, n)
		}
	}
	// 第二次清理不再选到已注销的那份
	if n := s.count(`SELECT count(*) FROM audit_events WHERE resource_id = ? AND action = ?`, okAcc, resellersvc.ActionAccountExpired); n != 1 {
		t.Fatalf("已注销的不该被再清一次：%d", n)
	}
	s.assertLedgerBalanced()
}

// 分销中心详情走真实路由：挂了账号的那份带出账号邮箱，没挂的那份照常 200、不带账号。
// 原来 ResellerAccountOf 直接 Scan 进 *uuid.UUID，GORM 当成字节数组，挂了账号的一份必回 500（生产 12-04 日志）。
func TestResellerDetailShowsLinkedAccount(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	owner, ownerToken := s.user()
	s.exec(`INSERT INTO resellers(user_id) VALUES (?)`, owner)
	plan, _ := s.plan(100)
	acc, err := s.svc.identity.CreateUser(ctx, "rs-detail-"+randHex(10)+"@example.test", testPass)
	if err != nil {
		t.Fatal(err)
	}
	sub := func(account any) uuid.UUID {
		var id uuid.UUID
		s.scan(`INSERT INTO subscriptions(user_id,plan_id,plan_version_id,current_period_start,current_period_end,snapshot_amount,snapshot_interval,snapshot_interval_count,reseller,label,account_user_id)
			SELECT ?,id,current_version_id,now(),now()+interval '30 days',10,'month',1,true,?,? FROM plans WHERE id=? RETURNING id`,
			[]any{owner, randHex(8), account, plan}, &id)
		return id
	}
	detail := func(id uuid.UUID) (int, string) {
		return s.api(s.pub, ownerToken, http.MethodGet, "/v1/me/reseller/subscriptions/"+id.String()+"/detail", "")
	}

	code, body := detail(sub(acc.ID))
	if code != http.StatusOK {
		t.Fatalf("挂了账号的详情应 200：%d %s", code, body)
	}
	var got struct {
		Account *struct {
			ID    string `json:"id"`
			Email string `json:"email"`
		} `json:"account"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("详情响应 %s: %v", body, err)
	}
	if got.Account == nil || got.Account.ID != acc.ID.String() || got.Account.Email != acc.Email {
		t.Fatalf("详情应带出挂靠账号 %s：%s", acc.Email, body)
	}

	code, body = detail(sub(nil))
	if code != http.StatusOK || strings.Contains(body, `"account":{`) {
		t.Fatalf("没挂账号的详情应 200 且不带账号：%d %s", code, body)
	}
}
