package service

// 分销礼品卡退款（功能来源 PR #228，xiaobai 12-13 定）：只有从没显示、复制、导出过完整卡密的卡能自助退，
// 按开卡时付的分销价原数退回余额（待激活，resellerDestroyRefund 的第一种）。卡的状态（取没取、兑没兑）归 reseller，
// 它在同一事务里先锁卡行、核对没取出，再调这里；这里锁订阅 → 平台收入与用户余额，与分销销毁同序。

import (
	"context"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// GiftQuote 是分销礼品卡的单份报价，不建单、不扣款。
type GiftQuote struct {
	PriceID      uuid.UUID
	UnitPrice    decimal.Decimal
	PlanName     string
	TrafficLimit *int64
	Permanent    bool
}

// GiftQuote 开卡时只认所选在售价；兑换时 current 为真，按原档报价，交 OpenResellerBatch 锁定复核。
func (s *Service) GiftQuote(ctx context.Context, owner, planID, priceID uuid.UUID, discountBP int, current bool) (GiftQuote, error) {
	offer, err := s.catalog.Offer(ctx, priceID, catalogsvc.OfferRequest{
		Use: catalogsvc.UseNew, UserID: &owner, PlanID: &planID, CurrentTier: current, Now: s.clock(),
	})
	if err != nil {
		return GiftQuote{}, err
	}
	p := offer.Price
	return GiftQuote{
		PriceID:      p.ID,
		UnitPrice:    resellerPrice(p.UnitAmount, discountBP),
		PlanName:     offer.Plan.Name,
		TrafficLimit: offer.Version.TrafficLimit(),
		Permanent:    p.BillingInterval == catalogsvc.IntervalOneTime && p.ValidityDays == nil,
	}, nil
}

// ActionResellerGiftCardRefunded 是礼品卡退款的审计动作（订阅那边另记 subscription.gift_card_voided）。
const ActionResellerGiftCardRefunded = "order.reseller_gift_card_refunded"

// errGiftCardInUse 是要退的卡那份订阅已经开始计时。
var errGiftCardInUse = errs.Newf(errs.Conflict, "这张卡已经在用了，不能退款")

// RefundResellerGiftCard 在 ctx 的事务里退一张没用过的礼品卡：锁订阅、按本周期付过的钱原数退回余额、停掉订阅。返回退了多少。
// 记 reseller_refund（借 平台收入 / 贷 用户余额，来源是订阅，同一份只退一次）。
func (s *Service) RefundResellerGiftCard(ctx context.Context, userID, subID uuid.UUID, actor Actor) (decimal.Decimal, error) {
	var refund decimal.Decimal
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		sub, err := s.subs.LockGiftCard(ctx, subID, userID)
		if err != nil {
			return err
		}
		if !sub.ActivationPending {
			// 卡没兑换就不会有人拿到链接；兑换过的由 reseller 先拦下，这里只兜底
			return errGiftCardInUse
		}
		b, err := s.loadBasis(ctx, sub)
		if err != nil {
			return err
		}
		refund = resellerDestroyRefund(b, sub, s.clock())
		if err := s.subs.GiftCardVoid(ctx, sub.ID, userID, subActor(actor)); err != nil {
			return err
		}
		if refund.IsPositive() {
			if _, err := s.ledger.Post(ctx, ledgersvc.Posting{
				Kind:       ledgersvc.KindResellerRefund,
				SourceType: ledgersvc.SourceSubscription,
				SourceID:   sub.ID,
				Memo:       "分销礼品卡退款，开卡价退回余额",
				Legs: []ledgersvc.Leg{
					{Account: ledgersvc.PlatformAccount(ledgersvc.PlatformRevenue, ledgersvc.RefMain), Direction: ledgersvc.Debit, Amount: refund},
					{Account: ledgersvc.UserAccount(ledgersvc.UserBalance, userID), Direction: ledgersvc.Credit, Amount: refund},
				},
			}); err != nil {
				return err
			}
		}
		id := sub.ID
		return s.audit.Write(ctx, auditsvc.Event{
			Action: ActionResellerGiftCardRefunded, ResourceType: "subscription", ResourceID: &id,
			Data: map[string]any{"user_id": userID.String(), "refund": refund.StringFixed(2)},
		})
	})
	if err != nil {
		return decimal.Zero, err
	}
	return refund, nil
}
