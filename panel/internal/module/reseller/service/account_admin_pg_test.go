package service

// 分销到期清理与挂靠账号管理（用户、订阅用替身；关闭订阅、注销账号的真库行为在 subscription、identity 各自的用例里）。

import (
	"context"
	"errors"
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
func (f fakeUsers) PurgeResellerAccount(_ context.Context, id uuid.UUID, _ string) (bool, error) {
	if f.alreadyPurged[id] {
		return false, nil
	}
	return true, nil
}

func (f *fakeSubs) ResellerAccountOf(_ context.Context, _ uuid.UUID, subID uuid.UUID) (uuid.UUID, bool, error) {
	id, ok := f.linked[subID]
	return id, ok, nil
}
func (f *fakeSubs) ResellerFetchDetail(context.Context, uuid.UUID, uuid.UUID) ([]subsvc.ResellerFetch, int, error) {
	return []subsvc.ResellerFetch{}, 0, nil
}
func (f *fakeSubs) ResellerExpiredAccounts(_ context.Context, _ time.Time, after *subsvc.ResellerExpiredRow, limit int) ([]subsvc.ResellerExpiredRow, error) {
	// 同 repo：按 f.expired 的顺序翻页
	if after != nil && f.pageErr != nil {
		return nil, f.pageErr
	}
	start := 0
	if after != nil {
		for i, r := range f.expired {
			if r.ID == after.ID {
				start = i + 1
			}
		}
	}
	end := min(start+limit, len(f.expired))
	if start > end {
		start = end
	}
	return f.expired[start:end], nil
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
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	alreadyPurgedAcc := uuid.New()
	e.subs.expired = []subsvc.ResellerExpiredRow{
		{ID: a, Owner: owner, AccountUserID: uuid.New(), AccountEmail: "x-000001@example.test"},
		{ID: b, Owner: owner, AccountUserID: uuid.New(), AccountEmail: "x-000002@example.test"},
		{ID: c, Owner: owner, AccountUserID: alreadyPurgedAcc, AccountEmail: "x-000003@example.test"},
	}
	e.subs.renewed = map[uuid.UUID]bool{b: true}
	e.users.alreadyPurged = map[uuid.UUID]bool{alreadyPurgedAcc: true}

	rep, err := e.svc.SweepExpiredAccounts(e.ctx, true)
	if err != nil || rep.Due != 3 || rep.Purged != 0 || len(e.subs.closed) != 0 || len(e.audit.actions) != 0 {
		t.Fatalf("dry-run 不该动：%+v %v closed=%v audit=%v", rep, err, e.subs.closed, e.audit.actions)
	}
	rep, err = e.svc.SweepExpiredAccounts(e.ctx, false)
	if err != nil || rep.Purged != 1 || rep.Failed != 0 {
		t.Fatalf("清理结果 %+v %v", rep, err)
	}
	if !slices.Equal(e.subs.closed, []uuid.UUID{a, c}) {
		t.Fatalf("只该关掉没续的那两份：%v", e.subs.closed)
	}
	// 真正注销的那份记一条审计（含邮箱）；刚续上的与并发已注销的都不记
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

// 第一页清完、第二页查询失败：整轮报错，已处理的计数保留，不能当成清理成功
func TestSweepExpiredAccountsPageErrorReported(t *testing.T) {
	e := newEnv(t)
	owner := uuid.New()
	for range sweepBatch {
		e.subs.expired = append(e.subs.expired, subsvc.ResellerExpiredRow{ID: uuid.New(), Owner: owner, AccountUserID: uuid.New()})
	}
	e.subs.pageErr = errors.New("db down")

	rep, err := e.svc.SweepExpiredAccounts(e.ctx, false)
	if !errors.Is(err, e.subs.pageErr) {
		t.Fatalf("第二页失败应返回错误，得到 %v", err)
	}
	if rep.Due != sweepBatch || rep.Purged != sweepBatch || len(e.subs.closed) != sweepBatch {
		t.Fatalf("第一页的计数应保留：%+v closed=%d", rep, len(e.subs.closed))
	}
	rep, err = e.svc.SweepExpiredAccounts(e.ctx, true)
	if err == nil || rep.Due != sweepBatch {
		t.Fatalf("dry-run 第二页失败也应报错并保留预览：%+v %v", rep, err)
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
