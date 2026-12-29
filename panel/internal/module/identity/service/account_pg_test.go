package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestPGGetCarriesUserGroup：Get、GetMany 带回用户组，默认组（没有分组）是 nil。
// 订阅拉取按 Get 的结果过滤线路，不再另读一次用户组。
func TestPGGetCarriesUserGroup(t *testing.T) {
	e, ctx := newEnv(t)

	var groupID uuid.UUID
	if err := e.row(ctx, `INSERT INTO user_groups (code, name) VALUES (?, ?) RETURNING id`,
		randGroupCode(t), "测试组").Scan(&groupID); err != nil {
		t.Fatal(err)
	}
	grouped := e.mkUser(t, ctx, uniqEmail(t, "grp"), "Passw0rdLong1")
	if err := e.exec(ctx, `UPDATE users SET user_group_id = ? WHERE id = ?`, groupID, grouped.ID); err != nil {
		t.Fatal(err)
	}
	plain := e.mkUser(t, ctx, uniqEmail(t, "nogrp"), "Passw0rdLong1")

	u, err := e.svc.Get(ctx, grouped.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.UserGroupID == nil || *u.UserGroupID != groupID {
		t.Fatalf("有组用户的 UserGroupID 是 %v，期望 %s", u.UserGroupID, groupID)
	}
	u, err = e.svc.Get(ctx, plain.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.UserGroupID != nil {
		t.Fatalf("默认组用户的 UserGroupID 应为 nil，得 %s", *u.UserGroupID)
	}

	many, err := e.svc.GetMany(ctx, []uuid.UUID{grouped.ID, plain.ID})
	if err != nil {
		t.Fatal(err)
	}
	if g := many[grouped.ID].UserGroupID; g == nil || *g != groupID {
		t.Fatalf("GetMany 有组用户的 UserGroupID 是 %v，期望 %s", g, groupID)
	}
	if g := many[plain.ID].UserGroupID; g != nil {
		t.Fatalf("GetMany 默认组用户的 UserGroupID 应为 nil，得 %s", *g)
	}
}

// TestPGAcceptTerms：新账号没同意过协议；同意后 Profile 带回时间，再同意一次保留第一次的时间；只记本人，不碰别人。
func TestPGAcceptTerms(t *testing.T) {
	e, ctx := newEnv(t)
	u := e.mkUser(t, ctx, uniqEmail(t, "terms"), "Passw0rdLong1")
	other := e.mkUser(t, ctx, uniqEmail(t, "terms-other"), "Passw0rdLong1")

	prof, err := e.svc.Profile(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if prof.TermsAcceptedAt != nil {
		t.Fatalf("新账号不该已同意，得 %v", prof.TermsAcceptedAt)
	}
	if err := e.svc.AcceptTerms(ctx); err == nil {
		t.Fatal("未登录应被拒")
	}

	if err := e.svc.AcceptTerms(asUser(ctx, u.ID)); err != nil {
		t.Fatal(err)
	}
	first, err := e.svc.Profile(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.TermsAcceptedAt == nil {
		t.Fatal("同意后应有时间")
	}
	// 把第一次的时间挪早，第二次同意若覆盖就会变回 now()
	if err := e.exec(ctx, `UPDATE users SET terms_accepted_at = terms_accepted_at - interval '1 day' WHERE id = ?`, u.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AcceptTerms(asUser(ctx, u.ID)); err != nil {
		t.Fatal(err)
	}
	again, err := e.svc.Profile(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := first.TermsAcceptedAt.Add(-24 * time.Hour); !again.TermsAcceptedAt.Equal(want) {
		t.Fatalf("再次同意改了时间：%v，期望 %v", again.TermsAcceptedAt, want)
	}

	op, err := e.svc.Profile(ctx, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if op.TermsAcceptedAt != nil {
		t.Fatal("别人的同意时间被写了")
	}
}
