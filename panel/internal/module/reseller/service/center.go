package service

// 分销中心的写入口：批量开、批量续（按勾选或按链接）、销毁退款、换链接。都只给 active 的分销商，总开关关着时不开不续。

import (
	"context"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/module/reseller/model"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// requireActive 取登录的、状态为 active 的分销商（写入口用），连同分销商这一行（开、续要它的专属折扣）。
func (s *Service) requireActive(ctx context.Context) (authn.Principal, model.Reseller, error) {
	p, err := principal(ctx)
	if err != nil {
		return p, model.Reseller{}, err
	}
	m, ok, err := s.repo.Reseller(ctx, p.UserID, false)
	if err != nil {
		return p, model.Reseller{}, err
	}
	if !ok {
		return p, model.Reseller{}, errNotReseller
	}
	if m.Status != StatusActive {
		return p, model.Reseller{}, errSuspended
	}
	return p, m, nil
}

// lockActive 在事务内加行锁重读分销商状态，与 AdminUpdateReseller（FOR UPDATE）串行化，防 TOCTOU。
// 锁序：先经 identity 的 IsDeleted 共享锁用户行，再锁分销商行，与彻底删除（锁用户行 → 删分销商行）同序，防 40P01。
func (s *Service) lockActive(ctx context.Context, userID uuid.UUID) (model.Reseller, error) {
	if deleted, err := s.users.IsDeleted(ctx, userID); err != nil {
		return model.Reseller{}, err
	} else if deleted {
		return model.Reseller{}, errs.Newf(errs.Conflict, "账号已注销")
	}
	m, ok, err := s.repo.Reseller(ctx, userID, true)
	if err != nil {
		return model.Reseller{}, err
	}
	if !ok {
		return model.Reseller{}, errNotReseller
	}
	if m.Status != StatusActive {
		return model.Reseller{}, errSuspended
	}
	return m, nil
}

// discountOf 是这位分销商生效的折扣（万分比）：设了专属折扣就用它（比统一折扣更优惠也照样生效，用户 12-01 改第 71 项），
// 没设用后台统一折扣。
func discountOf(m model.Reseller, cfg settingssvc.ResellerSettings) int {
	if m.DiscountBP != nil {
		return *m.DiscountBP
	}
	return cfg.DiscountBP
}

// dailyLimitOf 是这位分销商生效的每天上限（份）：设了专属上限用它，否则用后台统一上限。
func dailyLimitOf(m model.Reseller, cfg settingssvc.ResellerSettings) int {
	if m.DailyLimit != nil {
		return *m.DailyLimit
	}
	return cfg.DailyLimit
}

// requireReseller 取登录的分销商（active 或 suspended，只读入口用）。
func (s *Service) requireReseller(ctx context.Context) (authn.Principal, error) {
	p, err := principal(ctx)
	if err != nil {
		return p, err
	}
	if _, ok, err := s.repo.Reseller(ctx, p.UserID, false); err != nil {
		return p, err
	} else if !ok {
		return p, errNotReseller
	}
	return p, nil
}

func orderActor(p authn.Principal) ordersvc.Actor {
	id := p.UserID
	return ordersvc.Actor{Kind: ordersvc.ActorUser, ID: &id}
}

// OpenInput 是一次批量开：同一个套餐、同一档价格、Count 份；Labels 可选，给了就按顺序做每一份的备注（多出的忽略，少的不起名）。
type OpenInput struct {
	PlanID  uuid.UUID
	PriceID uuid.UUID
	Count   int
	Labels  []string
}

// Opened 是批量开的结果。
type Opened struct {
	SubscriptionIDs []uuid.UUID
	UnitPrice       decimal.Decimal
	Total           decimal.Decimal
}

// withReply 在一个事务里做 fn，成功后把 ctx 里的幂等认领按 build 的响应完成（与扣钱同一事务：提交了就一定录下了响应，
// 同一个键重试只会拿到录下的响应，不会再开一批、再扣一次钱）。ctx 里没有认领（测试、内部调用）时只做 fn。
func (s *Service) withReply(ctx context.Context, fn func(ctx context.Context) error, build func() (idemsvc.Response, error)) error {
	return s.tx.Do(ctx, func(ctx context.Context) error {
		if err := fn(ctx); err != nil {
			return err
		}
		claim, ok := idemsvc.ClaimFrom(ctx)
		if !ok || build == nil {
			return nil
		}
		resp, err := build()
		if err != nil {
			return errs.Wrap(errs.Internal, err)
		}
		return s.idem.Complete(ctx, claim, resp)
	})
}

// Open 批量开分销订阅：总开关开着、分销专用域名配好了、余额够、没超每日上限才开，整批一个事务。
// reply 是幂等重放用的响应（handler 给，与首发同一个转换）。
func (s *Service) Open(ctx context.Context, in OpenInput, reply func(Opened) (idemsvc.Response, error)) (Opened, error) {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return Opened{}, err
	}
	if in.Count < 1 || in.Count > ordersvc.ResellerBatchMax {
		return Opened{}, errs.Invalid(map[string]string{"count": "一次开 1–" + strconv.Itoa(ordersvc.ResellerBatchMax) + " 份"})
	}
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return Opened{}, err
	}
	if !cfg.Enabled {
		return Opened{}, errDisabled
	}
	if err := s.subs.ResellerReady(ctx); err != nil {
		return Opened{}, err
	}
	now := s.clock()
	start, err := s.dayStart(ctx, now)
	if err != nil {
		return Opened{}, err
	}
	labels := make([]string, in.Count)
	for i := range labels {
		if i < len(in.Labels) {
			labels[i] = strings.TrimSpace(in.Labels[i])
		}
	}
	var out Opened
	err = s.withReply(ctx, func(ctx context.Context) error {
		locked, err := s.lockActive(ctx, p.UserID)
		if err != nil {
			return err
		}
		cfg, err := s.settings.ResellerSettings(ctx)
		if err != nil {
			return err
		}
		if !cfg.Enabled {
			return errDisabled
		}
		got, err := s.orders.OpenResellerBatch(ctx, ordersvc.ResellerBatch{
			UserID: p.UserID, PlanID: in.PlanID, PriceID: in.PriceID, Labels: labels,
			DiscountBP: discountOf(locked, cfg), DailyLimit: dailyLimitOf(locked, cfg), DayStart: start, Actor: orderActor(p),
		})
		out = Opened{SubscriptionIDs: got.SubscriptionIDs, UnitPrice: got.UnitPrice, Total: got.Total}
		return err
	}, replyOf(reply, &out))
	if err != nil {
		return Opened{}, err
	}
	return out, nil
}

// replyOf 把「按结果构造响应」绑到结果变量上（结果在 fn 里才有）。
func replyOf[T any](reply func(T) (idemsvc.Response, error), v *T) func() (idemsvc.Response, error) {
	if reply == nil {
		return nil
	}
	return func() (idemsvc.Response, error) { return reply(*v) }
}

// RenewInput 是一次批量续费：SubscriptionIDs（分销中心里勾选的）与 Links（从文件或粘贴来的链接）合起来续；
// PriceID 为 nil 时每份续它原来的价格档。
type RenewInput struct {
	SubscriptionIDs []uuid.UUID
	Links           []string
	PriceID         *uuid.UUID
}

// Renewed 是批量续费的结果。
type Renewed struct {
	Count int
	Total decimal.Decimal
}

// Renew 批量续分销订阅。链接里有认不出的（不是自己的分销订阅、已换过链接、已销毁）整批拒绝并列出前几条，不扣钱。
func (s *Service) Renew(ctx context.Context, in RenewInput, reply func(Renewed) (idemsvc.Response, error)) (Renewed, error) {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return Renewed{}, err
	}
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return Renewed{}, err
	}
	if !cfg.Enabled {
		return Renewed{}, errDisabled
	}
	ids, err := s.renewalIDs(ctx, p.UserID, in)
	if err != nil {
		return Renewed{}, err
	}
	var out Renewed
	err = s.withReply(ctx, func(ctx context.Context) error {
		locked, err := s.lockActive(ctx, p.UserID)
		if err != nil {
			return err
		}
		cfg, err := s.settings.ResellerSettings(ctx)
		if err != nil {
			return err
		}
		if !cfg.Enabled {
			return errDisabled
		}
		got, err := s.orders.RenewResellerBatch(ctx, ordersvc.ResellerRenewals{
			UserID: p.UserID, SubscriptionIDs: ids, PriceID: in.PriceID, DiscountBP: discountOf(locked, cfg), Actor: orderActor(p),
		})
		out = Renewed{Count: got.Count, Total: got.Total}
		return err
	}, replyOf(reply, &out))
	if err != nil {
		return Renewed{}, err
	}
	return out, nil
}

// renewalIDs 把勾选的与按链接认出来的合成一批；有认不出的链接整批拒绝并列出前几条。
func (s *Service) renewalIDs(ctx context.Context, userID uuid.UUID, in RenewInput) ([]uuid.UUID, error) {
	ids := append([]uuid.UUID{}, in.SubscriptionIDs...)
	links := make([]string, 0, len(in.Links))
	for _, l := range in.Links {
		if l = strings.TrimSpace(l); l != "" {
			links = append(links, l)
		}
	}
	if len(links) > 0 {
		found, err := s.subs.ResellerResolveLinks(ctx, userID, links)
		if err != nil {
			return nil, err
		}
		var unknown []string
		for _, l := range links {
			id, ok := found[l]
			if !ok {
				unknown = append(unknown, l)
				continue
			}
			ids = append(ids, id)
		}
		if len(unknown) > 0 {
			return nil, errs.Invalid(map[string]string{"links": unknownLinksMsg(unknown)})
		}
	}
	return ids, nil
}

// QuoteRenew 是提交续费前的只读报价；鉴权、总开关、归属、折扣与 Renew 相同。
func (s *Service) QuoteRenew(ctx context.Context, in RenewInput) (ordersvc.ResellerRenewalQuote, error) {
	p, m, err := s.requireActive(ctx)
	if err != nil {
		return ordersvc.ResellerRenewalQuote{}, err
	}
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return ordersvc.ResellerRenewalQuote{}, err
	}
	if !cfg.Enabled {
		return ordersvc.ResellerRenewalQuote{}, errDisabled
	}
	ids, err := s.renewalIDs(ctx, p.UserID, in)
	if err != nil {
		return ordersvc.ResellerRenewalQuote{}, err
	}
	return s.orders.QuoteResellerRenewal(ctx, ordersvc.ResellerRenewals{
		UserID: p.UserID, SubscriptionIDs: ids, PriceID: in.PriceID, DiscountBP: discountOf(m, cfg),
	})
}

// unknownLinksMsg 列出前 3 条认不出的链接（只露末尾 8 个字符，免得把整条链接写进错误日志）。
func unknownLinksMsg(unknown []string) string {
	parts := make([]string, 0, 3)
	for _, l := range unknown[:min(len(unknown), 3)] {
		tail := l
		if len(tail) > 8 {
			tail = "…" + tail[len(tail)-8:]
		}
		parts = append(parts, tail)
	}
	msg := "有 " + strconv.Itoa(len(unknown)) + " 条链接认不出来（不是你的分销订阅，或已换过链接、已销毁）：" + strings.Join(parts, "、")
	if len(unknown) > 3 {
		msg += " 等"
	}
	return msg
}

// Destroy 销毁一份分销订阅并按剩余价值退回余额（还没被客户用过的原数退回），返回退了多少。
func (s *Service) Destroy(ctx context.Context, subID uuid.UUID, reply func(decimal.Decimal) (idemsvc.Response, error)) (decimal.Decimal, error) {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return decimal.Zero, err
	}
	var refund decimal.Decimal
	err = s.withReply(ctx, func(ctx context.Context) error {
		if _, err := s.lockActive(ctx, p.UserID); err != nil {
			return err
		}
		var err error
		refund, err = s.orders.DestroyReseller(ctx, p.UserID, subID, orderActor(p))
		return err
	}, replyOf(reply, &refund))
	if err != nil {
		return decimal.Zero, err
	}
	return refund, nil
}

// DestroyPreview 只读预估销毁一份分销订阅会按哪种规则退、退多少；鉴权与归属校验同 Destroy（只给 active 的分销商、只看自己名下的）。
func (s *Service) DestroyPreview(ctx context.Context, subID uuid.UUID) (ordersvc.ResellerDestroyPreview, error) {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return ordersvc.ResellerDestroyPreview{}, err
	}
	return s.orders.PreviewResellerDestroy(ctx, p.UserID, subID)
}

// Rotate 换一份分销订阅的链接，返回新链接。
func (s *Service) Rotate(ctx context.Context, subID uuid.UUID) (string, error) {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return "", err
	}
	id := p.UserID
	return s.subs.ResellerRotate(ctx, subID, p.UserID, subsvc.Actor{Kind: subsvc.ActorUser, ID: &id})
}

// PauseSubscription 分销商暂停自己的一份分销订阅：链接暂停拉取（客户 App 更新订阅拿到提示节点），到期照走。
func (s *Service) PauseSubscription(ctx context.Context, subID uuid.UUID) error {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return err
	}
	return s.subs.ResellerPause(ctx, subID, p.UserID)
}

// ResumeSubscription 分销商恢复自己的一份分销订阅（长期未用被系统停的、自己停的都能恢复；后台停的不能）。
func (s *Service) ResumeSubscription(ctx context.Context, subID uuid.UUID) error {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return err
	}
	return s.subs.ResellerResume(ctx, subID, p.UserID)
}

// Subscriptions 列自己的分销订阅（暂停中也能看）。
func (s *Service) Subscriptions(ctx context.Context, f subsvc.ResellerFilter) (subsvc.ResellerPage, error) {
	p, err := s.requireReseller(ctx)
	if err != nil {
		return subsvc.ResellerPage{}, err
	}
	return s.subs.ResellerSubscriptions(ctx, p.UserID, f)
}

func (s *Service) UsageDigest(ctx context.Context, id uuid.UUID) (subsvc.UsageDigest, error) {
	p, e := s.requireReseller(ctx)
	if e != nil {
		return subsvc.UsageDigest{}, e
	}
	return s.subs.ResellerUsage(ctx, p.UserID, id)
}
func (s *Service) PlanChoices(ctx context.Context) ([]subsvc.ResellerChoice, error) {
	p, e := s.requireReseller(ctx)
	if e != nil {
		return nil, e
	}
	return s.subs.ResellerPlanChoices(ctx, p.UserID)
}
