package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/settings/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// fakeDirectory 是账号查找的假实现：按邮箱（小写）与 id 两个方向查同一批账号。
type fakeDirectory struct {
	byID map[uuid.UUID]SwitchAccount
}

func newFakeDirectory(accts ...SwitchAccount) *fakeDirectory {
	d := &fakeDirectory{byID: map[uuid.UUID]SwitchAccount{}}
	for _, a := range accts {
		d.byID[a.UserID] = a
	}
	return d
}

func (d *fakeDirectory) AccountByEmail(_ context.Context, email string) (SwitchAccount, bool, error) {
	for _, a := range d.byID {
		if strings.EqualFold(a.Email, email) {
			return a, true, nil
		}
	}
	return SwitchAccount{}, false, nil
}

func (d *fakeDirectory) Accounts(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]SwitchAccount, error) {
	out := map[uuid.UUID]SwitchAccount{}
	for _, id := range ids {
		if a, ok := d.byID[id]; ok {
			out[id] = a
		}
	}
	return out, nil
}

func acct(email string, active bool) SwitchAccount {
	return SwitchAccount{UserID: uuid.New(), Email: email, Active: active}
}

func newAccountsService(t *testing.T, rows map[string]model.FeatureSwitch, accts ...SwitchAccount) (*Service, *fakeStore, *fakeDirectory, *auditLog) {
	t.Helper()
	st := &fakeStore{rows: rows}
	al := &auditLog{}
	s := newService(st, fakeTx{}, nil, nil, al)
	dir := newFakeDirectory(accts...)
	s.UseAccountDirectory(dir)
	return s, st, dir, al
}

func off(code string) model.FeatureSwitch {
	r := "灰度中"
	return model.FeatureSwitch{Code: code, Enabled: false, Reason: &r}
}

// 全站关着只对名单里 active 的账号开；全站开着对所有人开；没有当前用户、不收名单的开关只看全站值。
func TestSwitchEnabledForFollowsList(t *testing.T) {
	ctx := context.Background()
	listed, other, suspended := acct("a@example.test", true), acct("b@example.test", true), acct("c@example.test", false)
	s, st, _, _ := newAccountsService(t, map[string]model.FeatureSwitch{
		SwitchReleaseNodeShop:   off(SwitchReleaseNodeShop),
		SwitchReleaseLegacyLink: off(SwitchReleaseLegacyLink),
		SwitchReleaseOnchain:    {Code: SwitchReleaseOnchain, Enabled: true},
	}, listed, other, suspended)
	// 直接塞名单：不收名单的开关（legacy_link）即使库里有行也不认
	for _, code := range []string{SwitchReleaseNodeShop, SwitchReleaseLegacyLink} {
		for _, a := range []SwitchAccount{listed, suspended} {
			st.accts = append(st.accts, model.FeatureSwitchAccount{SwitchCode: code, UserID: a.UserID})
		}
	}

	cases := []struct {
		name string
		code string
		user uuid.UUID
		want bool
	}{
		{"名单里的账号", SwitchReleaseNodeShop, listed.UserID, true},
		{"不在名单里", SwitchReleaseNodeShop, other.UserID, false},
		{"名单里但已停用", SwitchReleaseNodeShop, suspended.UserID, false},
		{"没有当前用户", SwitchReleaseNodeShop, uuid.Nil, false},
		{"不收名单的发布开关", SwitchReleaseLegacyLink, listed.UserID, false},
		{"全站开着", SwitchReleaseOnchain, other.UserID, true},
		{"全站开着、没有当前用户", SwitchReleaseOnchain, uuid.Nil, true},
	}
	for _, c := range cases {
		got, err := s.SwitchEnabledFor(ctx, c.code, c.user)
		if err != nil || got != c.want {
			t.Errorf("%s: got %v err %v, want %v", c.name, got, err, c.want)
		}
	}
}

// 读开关出错按关：返回错误，调用方据此拒绝。
func TestSwitchEnabledForReadError(t *testing.T) {
	listed := acct("a@example.test", true)
	s, st, _, _ := newAccountsService(t, map[string]model.FeatureSwitch{SwitchReleaseNodeShop: off(SwitchReleaseNodeShop)}, listed)
	st.accts = []model.FeatureSwitchAccount{{SwitchCode: SwitchReleaseNodeShop, UserID: listed.UserID}}
	st.getErr = errors.New("db down")
	if on, err := s.SwitchEnabledFor(context.Background(), SwitchReleaseNodeShop, listed.UserID); err == nil || on {
		t.Fatalf("got %v err %v", on, err)
	}
}

// 名单缓存 switchTTL：期间不重读；改名单提交后立即失效，刚加进去的人马上能用、刚移出的人马上不能用。
func TestSwitchAccountsCacheInvalidatedByEdit(t *testing.T) {
	ctx := context.Background()
	a := acct("a@example.test", true)
	s, st, _, _ := newAccountsService(t, map[string]model.FeatureSwitch{SwitchReleaseTrafficBoost: off(SwitchReleaseTrafficBoost)}, a)
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }

	for range 3 {
		if on, err := s.SwitchEnabledFor(ctx, SwitchReleaseTrafficBoost, a.UserID); err != nil || on {
			t.Fatalf("加入前 got %v err %v", on, err)
		}
	}
	if st.acctLoads != 1 {
		t.Fatalf("缓存期内名单读了 %d 次", st.acctLoads)
	}
	if err := s.AddSwitchAccount(ctx, SwitchReleaseTrafficBoost, " A@example.test "); err != nil {
		t.Fatal(err)
	}
	if on, err := s.SwitchEnabledFor(ctx, SwitchReleaseTrafficBoost, a.UserID); err != nil || !on {
		t.Fatalf("加入后 got %v err %v", on, err)
	}
	if err := s.RemoveSwitchAccount(ctx, SwitchReleaseTrafficBoost, a.UserID); err != nil {
		t.Fatal(err)
	}
	if on, err := s.SwitchEnabledFor(ctx, SwitchReleaseTrafficBoost, a.UserID); err != nil || on {
		t.Fatalf("移出后 got %v err %v", on, err)
	}
}

func TestAddSwitchAccountRules(t *testing.T) {
	ctx := context.Background()
	a, gone := acct("a@example.test", true), acct("gone@example.test", false)
	s, st, dir, al := newAccountsService(t, map[string]model.FeatureSwitch{
		SwitchReleaseResellerGiftCards: off(SwitchReleaseResellerGiftCards),
		SwitchReleaseWatchGroups:       off(SwitchReleaseWatchGroups),
		SwitchBillingCheckout:          {Code: SwitchBillingCheckout, Enabled: true},
	}, a, gone)

	fieldErr := func(err error) string { return errs.As(err).Fields["email"] }
	if got := fieldErr(s.AddSwitchAccount(ctx, SwitchReleaseResellerGiftCards, "  ")); got != "必填" {
		t.Fatalf("空邮箱 %q", got)
	}
	if got := fieldErr(s.AddSwitchAccount(ctx, SwitchReleaseResellerGiftCards, "nobody@example.test")); got != "没有这个邮箱的账号" {
		t.Fatalf("不存在 %q", got)
	}
	if got := fieldErr(s.AddSwitchAccount(ctx, SwitchReleaseResellerGiftCards, gone.Email)); got != "这个账号已停用或注销，不能加入" {
		t.Fatalf("已停用 %q", got)
	}
	for _, code := range []string{SwitchReleaseWatchGroups, SwitchBillingCheckout} {
		if err := s.AddSwitchAccount(ctx, code, a.Email); errs.As(err).Code != errs.Conflict {
			t.Fatalf("%s 不收名单却加成了：%v", code, err)
		}
	}
	if len(st.accts) != 0 || len(al.entries) != 0 {
		t.Fatalf("被拒的加入写了东西：%v %v", st.accts, al.entries)
	}

	if err := s.AddSwitchAccount(ctx, SwitchReleaseResellerGiftCards, a.Email); err != nil {
		t.Fatal(err)
	}
	if len(al.entries) != 1 || al.entries[0].action != auditSwitchAccountAdd ||
		al.entries[0].data["code"] != SwitchReleaseResellerGiftCards || al.entries[0].data["user_id"] != a.UserID.String() ||
		al.entries[0].data["email"] != a.Email {
		t.Fatalf("审计 %+v", al.entries)
	}
	// 已在名单里：不写、不审计
	if err := s.AddSwitchAccount(ctx, SwitchReleaseResellerGiftCards, a.Email); err != nil || len(st.accts) != 1 || len(al.entries) != 1 {
		t.Fatalf("重复加入 err %v accts %d audit %d", err, len(st.accts), len(al.entries))
	}

	// 上限：第 50 个能加，第 51 个被拒
	for i := 2; i <= SwitchAccountsMax; i++ {
		x := acct(fmt.Sprintf("u%d@example.test", i), true)
		dir.byID[x.UserID] = x
		if err := s.AddSwitchAccount(ctx, SwitchReleaseResellerGiftCards, x.Email); err != nil {
			t.Fatalf("第 %d 个：%v", i, err)
		}
	}
	extra := acct("extra@example.test", true)
	dir.byID[extra.UserID] = extra
	if got := fieldErr(s.AddSwitchAccount(ctx, SwitchReleaseResellerGiftCards, extra.Email)); got != "每个开关最多 50 个账号" {
		t.Fatalf("第 51 个 %q", got)
	}
	if len(al.entries) != SwitchAccountsMax {
		t.Fatalf("超限也写了审计：%d", len(al.entries))
	}
}

func TestRemoveSwitchAccountAudits(t *testing.T) {
	ctx := context.Background()
	a := acct("a@example.test", true)
	s, st, _, al := newAccountsService(t, map[string]model.FeatureSwitch{SwitchReleaseNodeShop: off(SwitchReleaseNodeShop)}, a)
	st.accts = []model.FeatureSwitchAccount{{SwitchCode: SwitchReleaseNodeShop, UserID: a.UserID}}

	if err := s.RemoveSwitchAccount(ctx, SwitchReleaseNodeShop, a.UserID); err != nil {
		t.Fatal(err)
	}
	if len(st.accts) != 0 || len(al.entries) != 1 || al.entries[0].action != auditSwitchAccountRemove || al.entries[0].data["email"] != a.Email {
		t.Fatalf("accts %v audit %+v", st.accts, al.entries)
	}
	// 不在名单里：不审计
	if err := s.RemoveSwitchAccount(ctx, SwitchReleaseNodeShop, a.UserID); err != nil || len(al.entries) != 1 {
		t.Fatalf("err %v audit %d", err, len(al.entries))
	}
}

// 后台列表：收名单的开关带名单（含已停用的，标成不 active），别的开关名单为空。
func TestSwitchesListCarriesAccounts(t *testing.T) {
	a, gone := acct("a@example.test", true), acct("gone@example.test", false)
	s, st, _, _ := newAccountsService(t, map[string]model.FeatureSwitch{
		SwitchReleaseOnchain:    off(SwitchReleaseOnchain),
		SwitchReleaseLegacyLink: off(SwitchReleaseLegacyLink),
	}, a, gone)
	st.accts = []model.FeatureSwitchAccount{
		{SwitchCode: SwitchReleaseOnchain, UserID: gone.UserID},
		{SwitchCode: SwitchReleaseOnchain, UserID: a.UserID},
		{SwitchCode: SwitchReleaseLegacyLink, UserID: a.UserID},
	}
	rows, err := s.Switches(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		switch r.Code {
		case SwitchReleaseOnchain:
			if !r.AccountScoped || len(r.Accounts) != 2 || r.Accounts[0] != gone || r.Accounts[1] != a {
				t.Fatalf("onchain %+v", r)
			}
		case SwitchReleaseLegacyLink:
			if r.AccountScoped || len(r.Accounts) != 0 {
				t.Fatalf("legacy_link %+v", r)
			}
		}
	}
}

func TestMissingPortsListsAccountDirectory(t *testing.T) {
	s := newService(&fakeStore{}, fakeTx{}, nil, nil, &auditLog{})
	if !strings.Contains(strings.Join(s.MissingPorts(), ","), "AccountDirectory") {
		t.Fatalf("%v", s.MissingPorts())
	}
}
