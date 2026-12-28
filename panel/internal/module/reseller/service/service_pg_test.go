package service

// 分销申请、审核、暂停与分销中心的权限口径（真库；订单与订阅用替身，钱与订阅本身的行为在 order、subscription 各自的用例里）。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/module/reseller/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

type fakeAudit struct {
	actions []string
	events  []auditsvc.Event
}

func (f *fakeAudit) Write(_ context.Context, e auditsvc.Event) error {
	f.actions = append(f.actions, e.Action)
	f.events = append(f.events, e)
	return nil
}

// fakeSettings 的开关一律开着，只有 giftOff 时礼品卡的发布开关全站关着、只对 giftAllow 开。
type fakeSettings struct {
	cfg       settingssvc.ResellerSettings
	giftOff   bool
	giftAllow uuid.UUID
}

func (f *fakeSettings) SwitchEnabledFor(_ context.Context, code string, userID uuid.UUID) (bool, error) {
	if code == settingssvc.SwitchReleaseResellerGiftCards && f.giftOff {
		return userID != uuid.Nil && userID == f.giftAllow, nil
	}
	return true, nil
}

func (f *fakeSettings) ResellerSettings(context.Context) (settingssvc.ResellerSettings, error) {
	return f.cfg, nil
}

func (f *fakeSettings) Site(context.Context) (settingssvc.Site, error) {
	return settingssvc.Site{Timezone: "Asia/Shanghai"}, nil
}

type fakeUsers struct {
	alreadyPurged map[uuid.UUID]bool
}

func (fakeUsers) Emails(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	for _, id := range ids {
		out[id] = id.String()[:8] + "@example.test"
	}
	return out, nil
}

func (fakeUsers) IsDeleted(context.Context, uuid.UUID) (bool, error) { return false, nil }

// 礼品卡的用例在 app 层真栈里（卡连着真订阅与套餐），这里的替身只为满足端口。

type fakeOrders struct {
	// Orders 兜住分站那几个方法：这里的用例不调，调到就是 nil 接口 panic
	Orders
	opened  []ordersvc.ResellerBatch
	renewed []ordersvc.ResellerRenewals
	quoted  []ordersvc.ResellerRenewals
	openIDs []uuid.UUID // 设了就当开通结果返回
	days    []ordersvc.ResellerDay
	totals  []ordersvc.ResellerTotal
}

func (f *fakeOrders) OpenResellerBatch(_ context.Context, in ordersvc.ResellerBatch) (ordersvc.ResellerOpened, error) {
	f.opened = append(f.opened, in)
	ids := f.openIDs
	if ids == nil {
		ids = []uuid.UUID{uuid.New()}
	}
	return ordersvc.ResellerOpened{SubscriptionIDs: ids, UnitPrice: decimal.NewFromInt(8), Total: decimal.NewFromInt(8)}, nil
}

func (f *fakeOrders) RenewResellerBatch(_ context.Context, in ordersvc.ResellerRenewals) (ordersvc.ResellerRenewed, error) {
	f.renewed = append(f.renewed, in)
	return ordersvc.ResellerRenewed{Count: len(in.SubscriptionIDs)}, nil
}

func (f *fakeOrders) QuoteResellerRenewal(_ context.Context, in ordersvc.ResellerRenewals) (ordersvc.ResellerRenewalQuote, error) {
	f.quoted = append(f.quoted, in)
	return ordersvc.ResellerRenewalQuote{Count: len(in.SubscriptionIDs)}, nil
}

func (f *fakeOrders) DestroyReseller(context.Context, uuid.UUID, uuid.UUID, ordersvc.Actor) (decimal.Decimal, error) {
	return decimal.Zero, nil
}

func (f *fakeOrders) PreviewResellerDestroy(context.Context, uuid.UUID, uuid.UUID) (ordersvc.ResellerDestroyPreview, error) {
	return ordersvc.ResellerDestroyPreview{}, nil
}

func (f *fakeOrders) GiftQuote(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, int, bool) (ordersvc.GiftQuote, error) {
	return ordersvc.GiftQuote{}, nil
}

type fakeSubs struct {
	ready    error
	links    map[string]uuid.UUID
	unlinked []uuid.UUID
	linked   map[uuid.UUID]uuid.UUID
	expired  []subsvc.ResellerExpiredRow
	renewed  map[uuid.UUID]bool // 到期清理时已被续上的
	closed   []uuid.UUID
	pageErr  error // 非空时，翻到第二页起（after 非空）查询返回它
}

func (f *fakeSubs) ResellerReady(context.Context) error { return f.ready }
func (f *fakeSubs) ResellerSubscriptions(context.Context, uuid.UUID, subsvc.ResellerFilter) (subsvc.ResellerPage, error) {
	return subsvc.ResellerPage{Items: []subsvc.ResellerItem{}}, nil
}
func (f *fakeSubs) ResellerCountsOf(context.Context, uuid.UUID) (subsvc.ResellerCounts, error) {
	return subsvc.ResellerCounts{Pending: 2, Unlinked: f.unlinkedCount()}, nil
}
func (f *fakeSubs) ResellerResolveLinks(_ context.Context, _ uuid.UUID, links []string) (map[string]uuid.UUID, error) {
	out := map[string]uuid.UUID{}
	for _, l := range links {
		if id, ok := f.links[l]; ok {
			out[l] = id
		}
	}
	return out, nil
}
func (f *fakeSubs) ResellerPause(context.Context, uuid.UUID, uuid.UUID) error  { return nil }
func (f *fakeSubs) ResellerResume(context.Context, uuid.UUID, uuid.UUID) error { return nil }
func (f *fakeSubs) ResellerRotate(context.Context, uuid.UUID, uuid.UUID, subsvc.Actor) (string, error) {
	return "https://sub.example.test/x/y", nil
}
func (f *fakeSubs) ResellerRedeemURL(context.Context) (string, error) { return "", nil }
func (f *fakeSubs) GiftCardView(context.Context, uuid.UUID, uuid.UUID) (subsvc.GiftCardView, error) {
	return subsvc.GiftCardView{}, nil
}

type fakeBalances struct{}

func (fakeBalances) Balance(context.Context, uuid.UUID) (decimal.Decimal, error) {
	return decimal.NewFromInt(100), nil
}

type fakeIdem struct{}

func (fakeIdem) Complete(context.Context, *idemsvc.Claim, idemsvc.Response) error { return nil }

type env struct {
	svc      *Service
	settings *fakeSettings
	users    *fakeUsers
	orders   *fakeOrders
	subs     *fakeSubs
	audit    *fakeAudit
	ctx      context.Context
	newUser  func() uuid.UUID
}

func newEnv(t *testing.T) *env {
	t.Helper()
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	e := &env{
		settings: &fakeSettings{cfg: settingssvc.ResellerSettings{Enabled: true, DiscountBP: 2000, DailyLimit: 200}},
		users:    &fakeUsers{},
		orders:   &fakeOrders{},
		subs:     &fakeSubs{links: map[string]uuid.UUID{}},
		audit:    &fakeAudit{},
		ctx:      ctx,
	}
	e.svc = New(repo.New(d), tx.NewManager(d), e.audit, Deps{
		Settings: e.settings, Users: e.users, Orders: e.orders, Subs: e.subs, Balances: fakeBalances{}, Idem: fakeIdem{},
	})
	e.newUser = func() uuid.UUID {
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		var id uuid.UUID
		if err := d.Conn(ctx).Raw(`INSERT INTO users (email) VALUES (?) RETURNING id`, "rs-"+hex.EncodeToString(b)+"@example.test").Row().Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	return e
}

func asUser(ctx context.Context, id uuid.UUID) context.Context {
	return authn.With(ctx, authn.Principal{UserID: id, SessionID: "s-user", Audience: authn.AudiencePublic})
}

func asAdmin(ctx context.Context, id uuid.UUID) context.Context {
	return authn.With(ctx, authn.Principal{UserID: id, SessionID: "s-admin", Audience: authn.AudienceAdmin})
}

func codeOf(err error) errs.Code {
	if err == nil {
		return ""
	}
	return errs.As(err).Code
}

func TestApplyApproveFlow(t *testing.T) {
	e := newEnv(t)
	user, admin := e.newUser(), e.newUser()
	uctx := asUser(e.ctx, user)

	// 还不是分销商：分销中心的写入口与列表都拒绝
	if _, err := e.svc.Open(uctx, OpenInput{Count: 1}, nil); !errors.Is(err, errNotReseller) {
		t.Fatalf("申请前开通应拒绝，got %v", err)
	}
	if _, err := e.svc.Subscriptions(uctx, subsvc.ResellerFilter{}); !errors.Is(err, errNotReseller) {
		t.Fatalf("申请前看列表应拒绝，got %v", err)
	}

	// 总开关关着不收申请
	e.settings.cfg.Enabled = false
	if _, err := e.svc.Apply(uctx, ApplyInput{Contact: "tg @test"}); !errors.Is(err, errDisabled) {
		t.Fatalf("关着时申请应拒绝，got %v", err)
	}
	e.settings.cfg.Enabled = true
	if _, err := e.svc.Apply(uctx, ApplyInput{Contact: " "}); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("联系方式空应 422，got %v", err)
	}
	app, err := e.svc.Apply(uctx, ApplyInput{Contact: "tg @test", Channel: "自己的发卡网", ExpectedVolume: "每月 100 份"})
	if err != nil {
		t.Fatalf("申请: %v", err)
	}
	if _, err := e.svc.Apply(uctx, ApplyInput{Contact: "tg @test"}); !errors.Is(err, errPendingExists) {
		t.Fatalf("重复申请应拒绝，got %v", err)
	}

	// 用户端不能审核
	if err := e.svc.Approve(uctx, app.ID, ApproveInput{}); codeOf(err) != errs.Forbidden {
		t.Fatalf("用户端会话审核应 403，got %v", err)
	}
	actx := asAdmin(e.ctx, admin)
	page, err := e.svc.AdminApplications(actx, AppPending, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page.Pending < 1 || len(page.Items) < 1 || page.Items[0].Email == "" {
		t.Fatalf("后台应看到待审申请: %+v", page)
	}
	if err := e.svc.Approve(actx, app.ID, ApproveInput{}); err != nil {
		t.Fatalf("通过: %v", err)
	}
	if err := e.svc.Approve(actx, app.ID, ApproveInput{}); !errors.Is(err, errNotPending) {
		t.Fatalf("重复审核应拒绝，got %v", err)
	}

	me, err := e.svc.MyReseller(uctx)
	if err != nil {
		t.Fatal(err)
	}
	if me.Status != StatusActive || me.Application == nil || me.Application.Status != AppApproved || me.Counts.Pending != 2 {
		t.Fatalf("通过后总览: %+v", me)
	}
	if _, err := e.svc.Apply(uctx, ApplyInput{Contact: "x"}); !errors.Is(err, errAlreadyIn) {
		t.Fatalf("已是分销商再申请应拒绝，got %v", err)
	}

	// 品牌名进 Brand（分销订阅在 App 里的配置名）
	if err := e.svc.SetBrand(uctx, "  星河加速 "); err != nil {
		t.Fatal(err)
	}
	if b, _ := e.svc.Brand(e.ctx, user); b.Name != "星河加速" || len(b.CustomLines) != 0 {
		t.Fatalf("品牌 %+v", b)
	}
	testCustomLines(t, e, uctx, actx, user)
	// TG 群链接：规整后进 TelegramURL（分销导入页的「一键加入 TG 群」）；不是 t.me 的拒；空串清掉。
	// 按钮文字去首尾空白后进 TelegramLabel，20 个字正好收、21 个字拒（字段 telegram_label），拒的时候链接也不改
	if err := e.svc.SetTelegram(uctx, " https://T.me/+AbCd_12 ", " 进群领教程 "); err != nil {
		t.Fatal(err)
	}
	if u, _ := e.svc.ImportBrand(e.ctx, user); u.TelegramURL != "https://t.me/+AbCd_12" || u.TelegramLabel != "进群领教程" {
		t.Fatalf("群链接 %+v", u)
	}
	if me, _ := e.svc.MyReseller(uctx); me.TelegramURL != "https://t.me/+AbCd_12" || me.TelegramLabel != "进群领教程" {
		t.Fatalf("总览里的群链接 %q %q", me.TelegramURL, me.TelegramLabel)
	}
	if err := e.svc.SetTelegram(uctx, "https://evil.example/group", ""); err == nil {
		t.Fatal("非 t.me 链接应拒绝")
	}
	twenty := strings.Repeat("群", 20)
	if err := e.svc.SetTelegram(uctx, "https://t.me/+AbCd_12", twenty); err != nil {
		t.Fatalf("20 个字应收：%v", err)
	}
	var fe *errs.Error
	if err := e.svc.SetTelegram(uctx, "https://t.me/other_group", twenty+"群"); !errors.As(err, &fe) || fe.Fields["telegram_label"] == "" {
		t.Fatalf("21 个字应 422 带 telegram_label，got %v", err)
	}
	if err := e.svc.SetTelegram(uctx, "https://t.me/other_group", "进群\n领教程"); !errors.As(err, &fe) || fe.Fields["telegram_label"] == "" {
		t.Fatalf("带换行应拒，got %v", err)
	}
	if u, _ := e.svc.ImportBrand(e.ctx, user); u.TelegramURL != "https://t.me/+AbCd_12" || u.TelegramLabel != twenty {
		t.Fatalf("拒掉的那次不该改库 %+v", u)
	}
	if err := e.svc.SetTelegram(uctx, "", ""); err != nil {
		t.Fatal(err)
	}
	if u, _ := e.svc.ImportBrand(e.ctx, user); u.TelegramURL != "" || u.TelegramLabel != "" {
		t.Fatalf("清空后 %+v", u)
	}
	testRenewURL(t, e, uctx, actx, user)

	// 开通：用后台设置里的折扣与每日上限、站点时区的今天零点
	if _, err := e.svc.Open(uctx, OpenInput{PlanID: uuid.New(), PriceID: uuid.New(), Count: 3, Labels: []string{"A", " B "}}, nil); err != nil {
		t.Fatalf("开通: %v", err)
	}
	got := e.orders.opened[0]
	if got.DiscountBP != 2000 || got.DailyLimit != 200 || len(got.Labels) != 3 || got.Labels[1] != "B" || got.Labels[2] != "" {
		t.Fatalf("交给 order 的批次: %+v", got)
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	if h := got.DayStart.In(loc); h.Hour() != 0 || h.Minute() != 0 || time.Since(got.DayStart) > 24*time.Hour {
		t.Fatalf("今天零点应按站点时区: %s", h)
	}
	// 分销域名没配：不许开
	e.subs.ready = subsvc.ErrResellerDomainMissing
	if _, err := e.svc.Open(uctx, OpenInput{Count: 1}, nil); !errors.Is(err, subsvc.ErrResellerDomainMissing) {
		t.Fatalf("没配分销域名应拒绝，got %v", err)
	}
	e.subs.ready = nil

	// 暂停：只能看，不能开、续、换、销毁
	if err := e.svc.SetTelegram(uctx, "https://t.me/+AbCd_12", "进群领教程"); err != nil {
		t.Fatal(err)
	}
	suspended := StatusSuspended
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Status: &suspended}); err != nil {
		t.Fatal(err)
	}
	// 暂停后：公开导入页不再露群链接，分销商也改不了（后台可能刚清掉一条不合适的）
	if u, _ := e.svc.ImportBrand(e.ctx, user); u.TelegramURL != "" || u.TelegramLabel != "" {
		t.Fatalf("暂停后导入页不该再有群链接，got %+v", u)
	}
	if err := e.svc.SetTelegram(uctx, "https://t.me/other_group", ""); !errors.Is(err, errSuspended) {
		t.Fatalf("暂停后改群链接应 403，got %v", err)
	}
	// 后台看得到暂停中的分销商填的群链接
	if page, err := e.svc.AdminResellers(actx, "", 20, 0); err != nil || len(page.Items) != 1 || page.Items[0].TelegramURL != "https://t.me/+AbCd_12" || page.Items[0].TelegramLabel != "进群领教程" {
		t.Fatalf("后台列表应带群链接: %+v %v", page, err)
	}
	// 后台清掉：记一条审计，前后值都在；已经空了再清不写
	tgAudits := countAction(e.audit.actions, ActionTelegramChanged)
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{ClearTelegram: true}); err != nil {
		t.Fatal(err)
	}
	if me, _ := e.svc.MyReseller(uctx); me.TelegramURL != "" || me.TelegramLabel != "" {
		t.Fatalf("后台清掉后链接与按钮文字都应为空，got %q %q", me.TelegramURL, me.TelegramLabel)
	}
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{ClearTelegram: true}); err != nil {
		t.Fatal(err)
	}
	if n := countAction(e.audit.actions, ActionTelegramChanged); n != tgAudits+1 {
		t.Fatalf("清群链接应只记一条审计，got %d", n-tgAudits)
	}
	if _, err := e.svc.Open(uctx, OpenInput{Count: 1}, nil); !errors.Is(err, errSuspended) {
		t.Fatalf("暂停后开通应拒绝，got %v", err)
	}
	if _, err := e.svc.Destroy(uctx, uuid.New(), nil); !errors.Is(err, errSuspended) {
		t.Fatalf("暂停后销毁应拒绝，got %v", err)
	}
	if _, err := e.svc.Rotate(uctx, uuid.New()); !errors.Is(err, errSuspended) {
		t.Fatalf("暂停后换链接应拒绝，got %v", err)
	}
	if _, err := e.svc.Subscriptions(uctx, subsvc.ResellerFilter{}); err != nil {
		t.Fatalf("暂停后仍能看列表: %v", err)
	}
	// 同值不写审计
	before := len(e.audit.actions)
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Status: &suspended}); err != nil {
		t.Fatal(err)
	}
	if len(e.audit.actions) != before {
		t.Fatalf("同值不该写审计")
	}
}

func TestRejectAndReapply(t *testing.T) {
	e := newEnv(t)
	user, admin := e.newUser(), e.newUser()
	uctx, actx := asUser(e.ctx, user), asAdmin(e.ctx, admin)
	app, err := e.svc.Apply(uctx, ApplyInput{Contact: "邮箱 a@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Reject(actx, app.ID, "请补充销售渠道"); err != nil {
		t.Fatal(err)
	}
	me, err := e.svc.MyReseller(uctx)
	if err != nil {
		t.Fatal(err)
	}
	if me.Status != "" || me.Application == nil || me.Application.Status != AppRejected || me.Application.RejectReason != "请补充销售渠道" {
		t.Fatalf("驳回后总览: %+v", me)
	}
	// 驳回后可以再申请
	if _, err := e.svc.Apply(uctx, ApplyInput{Contact: "邮箱 a@example.test", Channel: "独角数卡"}); err != nil {
		t.Fatalf("驳回后再申请: %v", err)
	}
}

func TestRenewRejectsUnknownLinks(t *testing.T) {
	e := newEnv(t)
	user, admin := e.newUser(), e.newUser()
	uctx, actx := asUser(e.ctx, user), asAdmin(e.ctx, admin)
	app, err := e.svc.Apply(uctx, ApplyInput{Contact: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Approve(actx, app.ID, ApproveInput{}); err != nil {
		t.Fatal(err)
	}
	known := "https://sub.example.test/abc/KNOWNTOKEN0123456789"
	e.subs.links[known] = uuid.New()
	_, err = e.svc.Renew(uctx, RenewInput{Links: []string{known, "https://sub.example.test/abc/UNKNOWNTOKEN01234567"}}, nil)
	if codeOf(err) != errs.ValidationFailed {
		t.Fatalf("有认不出的链接应整批 422，got %v", err)
	}
	got, err := e.svc.Renew(uctx, RenewInput{Links: []string{known}}, nil)
	if err != nil || got.Count != 1 {
		t.Fatalf("认得出的链接续费: %+v %v", got, err)
	}

	// 报价与实续同一套：认不出的整批 422，认得出的交给 order 的份与折扣相同；暂停后不给报
	if _, err := e.svc.QuoteRenew(uctx, RenewInput{Links: []string{known, "https://sub.example.test/abc/UNKNOWNTOKEN01234567"}}); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("报价有认不出的链接应整批 422，got %v", err)
	}
	if _, err := e.svc.QuoteRenew(uctx, RenewInput{Links: []string{known}}); err != nil {
		t.Fatal(err)
	}
	q, r := e.orders.quoted[0], e.orders.renewed[0]
	if q.UserID != user || q.DiscountBP != r.DiscountBP || len(q.SubscriptionIDs) != 1 || q.SubscriptionIDs[0] != r.SubscriptionIDs[0] {
		t.Fatalf("报价与实续不一致: %+v / %+v", q, r)
	}
	suspended := StatusSuspended
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Status: &suspended}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.QuoteRenew(uctx, RenewInput{Links: []string{known}}); codeOf(err) != errs.Forbidden {
		t.Fatalf("暂停的分销商不该拿到报价，got %v", err)
	}
}

func (f *fakeSubs) ResellerUsage(context.Context, uuid.UUID, uuid.UUID) (subsvc.UsageDigest, error) {
	return subsvc.UsageDigest{}, nil
}
func (f *fakeSubs) ResellerPlanChoices(context.Context, uuid.UUID) ([]subsvc.ResellerChoice, error) {
	return nil, nil
}

// 礼品卡的发布开关全站关着时，不在名单里的分销商看到「不能开卡」、开卡被拒；名单里的看到能开。
func TestGiftCardsFollowSwitchAccounts(t *testing.T) {
	e := newEnv(t)
	user, admin := e.newUser(), e.newUser()
	uctx := asUser(e.ctx, user)
	app, err := e.svc.Apply(uctx, ApplyInput{Contact: "tg @test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Approve(asAdmin(e.ctx, admin), app.ID, ApproveInput{}); err != nil {
		t.Fatal(err)
	}

	e.settings.giftOff, e.settings.giftAllow = true, admin
	if me, err := e.svc.MyReseller(uctx); err != nil || me.GiftReleased {
		t.Fatalf("不在名单里：GiftReleased %v err %v", me.GiftReleased, err)
	}
	if _, err := e.svc.OpenGiftCards(uctx, GiftOpenInput{Count: 1}, nil); !errors.Is(err, errGiftNotReleased) {
		t.Fatalf("不在名单里开卡应拒绝，got %v", err)
	}
	e.settings.giftAllow = user
	if me, err := e.svc.MyReseller(uctx); err != nil || !me.GiftReleased {
		t.Fatalf("在名单里：GiftReleased %v err %v", me.GiftReleased, err)
	}
}
