package service

import (
	"errors"
	"strings"
	"testing"
)

func TestResellerAccountNumber(t *testing.T) {
	cases := []struct {
		email string
		want  int
	}{
		{"shop-000001@example.test", 1},
		{"Shop-001234@Example.TEST", 1234},
		{"shop-1234567@example.test", 1234567},
		{"shop-12345@example.test", 0}, // 不足六位不是我们拼的
		{"shop-00000a@example.test", 0},
		{"shop-000000@example.test", 0},
		{"shop-000001@other.test", 0},
		{"shopx-000001@example.test", 0},
	}
	for _, c := range cases {
		if got := resellerAccountNumber(c.email, "shop", "example.test"); got != c.want {
			t.Errorf("%s: got %d want %d", c.email, got, c.want)
		}
	}
	if got := resellerAccountEmail("shop", "example.test", 7); got != "shop-000007@example.test" {
		t.Fatalf("拼邮箱: %s", got)
	}
}

func TestResellerAccountsNumberingAndReferral(t *testing.T) {
	e, ctx := newEnv(t)
	email := uniqEmail(t, "rs")
	reseller := e.mkUser(t, ctx, email, "Passw0rd!long")
	at := strings.LastIndexByte(email, '@')
	local, domain := email[:at], email[at+1:]
	// 编号 3 已被别人（手工）注册：从 4 往后接
	e.mkUser(t, ctx, resellerAccountEmail(local, domain, 3), "Passw0rd!long")

	prepared, err := e.svc.PrepareResellerAccounts(ctx, reseller.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared) != 2 || prepared[0].Email != resellerAccountEmail(local, domain, 4) || prepared[1].Email != resellerAccountEmail(local, domain, 5) {
		t.Fatalf("编号: %+v", prepared)
	}
	for _, p := range prepared {
		if ok, _, err := verifyPHC(p.Email, p.phc); err != nil || !ok {
			t.Fatalf("口令应等于邮箱: %v %v", ok, err)
		}
	}
	accounts, err := e.svc.InsertResellerAccounts(ctx, reseller.ID, prepared)
	if err != nil || len(accounts) != 2 {
		t.Fatalf("建号: %+v %v", accounts, err)
	}
	for _, a := range accounts {
		ref, ok, err := e.svc.repo.Referrer(ctx, a.ID)
		if err != nil || !ok || ref.ID != reseller.ID {
			t.Fatalf("邀请人应是分销商: %+v %v %v", ref, ok, err)
		}
		var status string
		if err := e.row(ctx, `SELECT status FROM users WHERE id = ?`, a.ID).Scan(&status); err != nil || status != "active" {
			t.Fatalf("应是正常账号: %q %v", status, err)
		}
	}
	// 再准备一次接着编号
	more, err := e.svc.PrepareResellerAccounts(ctx, reseller.ID, 1)
	if err != nil || more[0].Email != resellerAccountEmail(local, domain, 6) {
		t.Fatalf("接着编号: %+v %v", more, err)
	}
	// 同一批再写一次：邮箱已占用，整批回 ErrResellerAccountTaken
	if _, err := e.svc.InsertResellerAccounts(ctx, reseller.ID, prepared); !errors.Is(err, ErrResellerAccountTaken) {
		t.Fatalf("重复写应回占用，got %v", err)
	}
}
