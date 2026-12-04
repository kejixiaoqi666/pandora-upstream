package service

// 分销到期清理与挂靠账号管理（用户、订阅用替身；关闭订阅、注销账号的真库行为在 subscription、identity 各自的用例里）。

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

func (fakeUsers) ResellerAccountInfos(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]identitysvc.ResellerAccountInfo, error) {
	out := map[uuid.UUID]identitysvc.ResellerAccountInfo{}
	for _, id := range ids {
		out[id] = identitysvc.ResellerAccountInfo{Status: "active", Password: "pw-" + id.String()[:4]}
	}
	return out, nil
}
func (fakeUsers) SetResellerAccountPassword(_ context.Context, _, _ uuid.UUID, pw string) (string, error) {
	if pw == "" {
		pw = "random-pw"
	}
	return pw, nil
}
func (fakeUsers) ResetDefaultResellerPassword(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
	return true, nil
}
func (fakeUsers) PurgeResellerAccount(context.Context, uuid.UUID, string) error { return nil }

func (f *fakeSubs) ResellerAccountOf(_ context.Context, _ uuid.UUID, subID uuid.UUID) (uuid.UUID, bool, error) {
	id, ok := f.linked[subID]
	return id, ok, nil
}
func (f *fakeSubs) ResellerFetchDetail(context.Context, uuid.UUID, uuid.UUID) ([]subsvc.ResellerFetch, int, error) {
	return []subsvc.ResellerFetch{}, 0, nil
}
func (f *fakeSubs) ResellerExpiredAccounts(context.Context, time.Time, int) ([]subsvc.ResellerExpiredRow, error) {
	return f.expired, nil
}
func (f *fakeSubs) ResellerCloseExpired(_ context.Context, id, _ uuid.UUID) (bool, error) {
	if f.renewed[id] {
		return false, nil
	}
	f.closed = append(f.closed, id)
	return true, nil
}

func TestSweepExpiredAccounts(t *testing.T) {
	e := newEnv(t)
	owner := uuid.New()
	a, b := uuid.New(), uuid.New()
	e.subs.expired = []subsvc.ResellerExpiredRow{
		{ID: a, Owner: owner, AccountUserID: uuid.New(), AccountEmail: "x-000001@example.test"},
		{ID: b, Owner: owner, AccountUserID: uuid.New(), AccountEmail: "x-000002@example.test"},
	}
	e.subs.renewed = map[uuid.UUID]bool{b: true}

	rep, err := e.svc.SweepExpiredAccounts(e.ctx, true)
	if err != nil || rep.Due != 2 || rep.Purged != 0 || len(e.subs.closed) != 0 || len(e.audit.actions) != 0 {
		t.Fatalf("dry-run 不该动：%+v %v closed=%v audit=%v", rep, err, e.subs.closed, e.audit.actions)
	}
	rep, err = e.svc.SweepExpiredAccounts(e.ctx, false)
	if err != nil || rep.Purged != 2 || rep.Failed != 0 {
		t.Fatalf("清理结果 %+v %v", rep, err)
	}
	if !slices.Equal(e.subs.closed, []uuid.UUID{a}) {
		t.Fatalf("只该关掉没续的那份：%v", e.subs.closed)
	}
	// 关掉的那份在注销前先记一条审计（含邮箱）；刚续上的那份不记
	n := 0
	for _, ev := range e.audit.events {
		if ev.Action == ActionAccountExpired {
			n++
			if ev.Data["email"] == "" {
				t.Fatalf("审计没留邮箱：%v", ev.Data)
			}
		}
	}
	if n != 1 {
		t.Fatalf("到期审计条数 %d", n)
	}
}

func TestAccountPasswordNeedsLinkedAccount(t *testing.T) {
	e := newEnv(t)
	ctx := approvedReseller(t, e)
	sub, acc := uuid.New(), uuid.New()
	e.subs.linked = map[uuid.UUID]uuid.UUID{sub: acc}
	pw, err := e.svc.SetAccountPassword(ctx, sub, "")
	if err != nil || pw != "random-pw" {
		t.Fatalf("随机改密 %q %v", pw, err)
	}
	if _, err := e.svc.SetAccountPassword(ctx, uuid.New(), "abc"); codeOf(err) != errNoAccount.Code {
		t.Fatalf("没挂账号的该拒：%v", err)
	}
}
