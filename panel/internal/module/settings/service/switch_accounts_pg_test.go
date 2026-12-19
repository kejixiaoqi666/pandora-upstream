package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/google/uuid"
)

// 名单在真库上往返：按邮箱加入、列表带邮箱与 active、移出；库里只收 release.* 的开关；彻底删除用户时名单行跟着删。
func TestSwitchAccountsRoundTripPG(t *testing.T) {
	d := testkit.DB(t)
	svc, _, ctx, al := newPG(t)
	var id uuid.UUID
	if err := d.Conn(ctx).Raw(`INSERT INTO users (email) VALUES (?) RETURNING id`, "sw-"+uuid.NewString()[:8]+"@example.test").Row().Scan(&id); err != nil {
		t.Fatal(err)
	}
	a := SwitchAccount{UserID: id, Email: "list@example.test", Active: true}
	svc.UseAccountDirectory(newFakeDirectory(a))

	if err := svc.AddSwitchAccount(ctx, SwitchReleaseNodeShop, a.Email); err != nil {
		t.Fatal(err)
	}
	if err := svc.AddSwitchAccount(ctx, SwitchReleaseNodeShop, a.Email); err != nil || len(al.entries) != 1 {
		t.Fatalf("重复加入 err %v 审计 %d", err, len(al.entries))
	}
	rows, err := svc.Switches(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.Code == SwitchReleaseNodeShop {
			found = len(r.Accounts) == 1 && r.Accounts[0] == a && r.AccountScoped
		}
	}
	if !found {
		t.Fatalf("列表里没有这个账号：%+v", rows)
	}
	if on, err := svc.SwitchEnabledFor(ctx, SwitchReleaseNodeShop, id); err != nil || !on {
		t.Fatalf("名单里的账号 got %v err %v", on, err)
	}
	if err := svc.RemoveSwitchAccount(ctx, SwitchReleaseNodeShop, id); err != nil || len(al.entries) != 2 {
		t.Fatalf("移出 err %v 审计 %d", err, len(al.entries))
	}

	// 库里只收发布开关
	if err := d.Conn(ctx).Exec(`SAVEPOINT s`).Error; err != nil {
		t.Fatal(err)
	}
	if err := d.Conn(ctx).Exec(`INSERT INTO feature_switch_accounts (switch_code, user_id) VALUES (?, ?)`, SwitchBillingCheckout, id).Error; err == nil {
		t.Fatal("降级开关不该收名单")
	}
	if err := d.Conn(ctx).Exec(`ROLLBACK TO SAVEPOINT s`).Error; err != nil {
		t.Fatal(err)
	}
	// 彻底删除用户：名单行跟着删
	if err := d.Conn(ctx).Exec(`INSERT INTO feature_switch_accounts (switch_code, user_id) VALUES (?, ?)`, SwitchReleaseOnchain, id).Error; err != nil {
		t.Fatal(err)
	}
	if err := d.Conn(ctx).Exec(`DELETE FROM users WHERE id = ?`, id).Error; err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := d.Conn(ctx).Raw(`SELECT count(*) FROM feature_switch_accounts WHERE user_id = ?`, id).Row().Scan(&n); err != nil || n != 0 {
		t.Fatalf("删用户后名单还剩 %d 行 err %v", n, err)
	}
}
