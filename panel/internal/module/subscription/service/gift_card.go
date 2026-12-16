package service

// 分销礼品卡的那份订阅（00231，功能来源 PR #228，xiaobai 12-13 定）：分销商开卡时一卡一份待激活的分销订阅，标 gift_card。
//
//   - 分销商原有的订阅入口（续、销毁、换链接、暂停、恢复、到期关闭、列表、用量、挂靠账号）一律当作不存在（lockReseller 与 repo 的
//     reseller 查询都排除 gift_card），卡与订阅只经本文件的入口改。
//   - 兑换后归客户：客户凭管理编号经 reseller 模块调 GiftCardView、GiftCardRotate 查询与换链接；分销商只看兑换状态与时间。
//   - 没取出过的卡退款：order 经 LockGiftCard 锁住、按原价退，再调 GiftCardVoid 停掉（只许待激活，兑换过的不会到这里）。
//   - 拉取、首次激活、导入页与普通分销订阅同一条路：第一次 App 拉取才开始计时。

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	// ActionGiftCardLinkRotated 是礼品卡客户自己换链接的审计动作。
	ActionGiftCardLinkRotated = "subscription.gift_card_link_rotated"
	// ActionGiftCardVoided 是没取出过的礼品卡退款时停掉那份订阅的审计动作。
	ActionGiftCardVoided = "subscription.gift_card_voided"
	// RevokedGiftCardVoided 是礼品卡退款时吊销凭据的原因。
	RevokedGiftCardVoided = "gift_card_voided"
)

// errGiftCardNotPending 是要作废的那份已经被用过（不该发生：没兑换的卡没有链接给出去）。
var errGiftCardNotPending = errs.Newf(errs.Conflict, "这张卡已经在用了，不能退款")

// MarkGiftCard 在开卡的事务里把 owner 名下一份刚开出、待激活的分销订阅标成礼品卡。必须在事务里调用。
func (s *Service) MarkGiftCard(ctx context.Context, id, owner uuid.UUID) error {
	ok, err := s.repo.MarkGiftCard(ctx, id, owner)
	if err != nil {
		return subErr(err)
	}
	if !ok {
		return errs.Wrap(errs.Internal, errors.New("subscription: 标礼品卡时订阅不是待激活的分销订阅"))
	}
	return nil
}

// lockGiftCard 锁住 owner（卖卡的分销商）名下的一份礼品卡订阅；不是回 ErrNotFound。
func (s *Service) lockGiftCard(ctx context.Context, id, owner uuid.UUID) (model.Subscription, error) {
	m, err := s.loadSub(ctx, id, nil, repo.ForNoKeyUpdate)
	if err != nil {
		return model.Subscription{}, err
	}
	if m.UserID != owner || !m.Reseller || !m.GiftCard {
		return model.Subscription{}, ErrNotFound
	}
	return m, nil
}

// LockGiftCard 在 ctx 的事务里锁住一份礼品卡订阅（order 退卡时先锁它再记账，锁序：订阅 → 账务科目）。
func (s *Service) LockGiftCard(ctx context.Context, id, owner uuid.UUID) (Subscription, error) {
	m, err := s.lockGiftCard(ctx, id, owner)
	if err != nil {
		return Subscription{}, err
	}
	return toSubscription(m), nil
}

// GiftCardVoid 停掉一份没用过的礼品卡订阅（截到现在、关窗、吊销链接），写审计。只许待激活的。
func (s *Service) GiftCardVoid(ctx context.Context, id, owner uuid.UUID, actor Actor) error {
	if err := validateActor(actor); err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.lockGiftCard(ctx, id, owner)
		if err != nil {
			return err
		}
		if !m.ActivationPending {
			return errGiftCardNotPending
		}
		_, revoked, unbound, err := s.terminateLocked(ctx, m, actor, RevokedGiftCardVoided)
		if err != nil {
			return err
		}
		return s.writeAudit(ctx, ActionGiftCardVoided, m.ID, map[string]any{
			"user_id": m.UserID.String(), "revoked_credentials": revoked, "unbound_node_grants": unbound,
		})
	})
}

// GiftCardView 是客户看自己那份：套餐、状态、到期、本期流量与当前链接（分销专用域名上的）。
type GiftCardView struct {
	PlanName string
	// State 同分销列表：pending（还没开始计时）、live、expired、ended
	State        string
	PeriodEnd    time.Time
	Permanent    bool
	TrafficLimit *int64
	TrafficUsed  int64
	Link         string
}

// GiftCardView 按卡的管理方式核对订阅归属，始终返回平台分销专用组的链接。
func (s *Service) GiftCardView(ctx context.Context, id, owner uuid.UUID, shopManaged bool) (GiftCardView, error) {
	d, err := s.needDelivery()
	if err != nil {
		return GiftCardView{}, err
	}
	prefix, err := s.pathPrefix(ctx, d)
	if err != nil {
		return GiftCardView{}, err
	}
	base, hasBase, err := s.resellerBase(ctx, d)
	if err != nil {
		return GiftCardView{}, err
	}
	now := s.clock()
	r, ok, err := s.repo.GiftCardRow(ctx, id, owner, now, shopManaged)
	if err != nil {
		return GiftCardView{}, subErr(err)
	}
	if !ok {
		return GiftCardView{}, ErrNotFound
	}
	plans, err := s.catalog.PlansByIDs(ctx, []uuid.UUID{r.PlanID})
	if err != nil {
		return GiftCardView{}, err
	}
	out := GiftCardView{
		PlanName: plans[r.PlanID].Name, State: resellerState(r, now), PeriodEnd: r.PeriodEnd, Permanent: r.Permanent,
	}
	if r.TrafficLimit != nil {
		total := *r.TrafficLimit
		if r.TrafficBonus != nil {
			total += *r.TrafficBonus
		}
		out.TrafficLimit = &total
	}
	if r.TrafficUsed != nil {
		out.TrafficUsed = *r.TrafficUsed
	}
	if !hasBase {
		return GiftCardView{}, ErrResellerDomainMissing
	}
	if len(r.TokenEncrypted) > 0 && out.State != repo.ResellerStateEnded {
		plain, err := s.sealer.Open(r.TokenEncrypted, CredentialAAD(r.ID))
		if err != nil {
			return GiftCardView{}, errs.Wrap(errs.Internal, err)
		}
		out.Link = linkURL(base, prefix, string(plain))
	}
	return out, nil
}

// GiftCardRotate 客户给自己那份换链接（旧链接立即失效），返回新链接。生效中与待激活的才能换。
func (s *Service) GiftCardRotate(ctx context.Context, id, owner uuid.UUID) (string, error) {
	actor := Actor{Kind: ActorSystem}
	return s.rotateResellerLink(ctx, actor, "gift_card", ActionGiftCardLinkRotated, func(ctx context.Context) (model.Subscription, error) {
		return s.lockGiftCard(ctx, id, owner)
	})
}
