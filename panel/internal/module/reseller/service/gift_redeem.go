package service

// 分销礼品卡：客户这一侧（公共兑换页，免注册、不露站点品牌；xiaobai 12-13 定）。
//
//   - 店铺管理的新卡免密码，兑换成普通分销订阅，只在短时间内允许原客户端重取原链接。
//   - 以下是旧卡规则：卡密 + 客户自设的管理密码。成功后卡记成已兑换、封存的卡密清掉（原卡密失效），
//     当场给订阅链接与管理编号。之后客户凭管理编号 + 密码查询、换链接（GiftHolder、GiftHolderRotate），分销商碰不到。
//   - 网络重试、误关页：同一张已兑换的卡再拿同一个密码来兑，原样给回同一份结果（管理编号封存着），不算第二次兑换；
//     密码不对回「管理密码不对」。卡密不存在、已退款、没取出过回同一句话，不让人借报错探卡密。
//   - 预览 PreviewGiftCard：兑换前先看是什么套餐；已兑换的卡也给套餐并标 redeemed，页面改让客户输当时设的密码取回
//     （兑换成功却没看到结果就关了页面的客户手里只有卡密）。知道兑换状态的前提是手里有卡密，卖家本来就看得到。
//   - 试错：每张卡、每个管理编号 15 分钟内错 5 次锁 15 分钟（Redis 计数，故障时拒绝）；路由另按来源 IP 限频。
//   - 卡归谁不看分销商状态：暂停的分销商已取出的卡照常能兑，兑换过的客户照常查、换链接。

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"errors"
	"regexp"
	"time"

	"github.com/google/uuid"

	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/module/reseller/model"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	giftAttemptsMax    = 5
	giftAttemptsWindow = 15 * time.Minute
)

var (
	// ErrGiftCodeUnusable 是卡密用不了：输错、已兑换（密码对不上）、已退款、还没交到客户手里，一律这一句。
	ErrGiftCodeUnusable = errs.Newf(errs.Conflict, "这个卡密用不了：可能输错了、已经兑换过或已退款。请核对后再试，或联系卖给你的店家。")
	// ErrGiftHolderInvalid 是管理编号或密码不对。
	ErrGiftHolderInvalid = errs.Newf(errs.Unauthorized, "管理编号或密码不对")
	// ErrGiftSecretWrong 是已兑换的卡拿卡密取回时管理密码不对。
	ErrGiftSecretWrong = errs.Newf(errs.Unauthorized, "管理密码不对")
	errGiftTooMany     = errs.Newf(errs.RateLimited, "试得太多了，请 15 分钟后再试")
)

// GiftHolding 是客户手里的那一份：管理编号与订阅的当前样子（含链接）。
type GiftHolding struct {
	ShopManaged bool
	HolderID    string
	View        subsvc.GiftCardView
}

// attempt 占一次试错名额；超过上限回 429。Redis 故障时拒绝（宁可让客户稍后再试，也不放开猜密码）。
func (s *Service) attempt(ctx context.Context, key string) error {
	// 第 giftAttemptsMax 次就把期限改成整段锁定：错满 5 次从那一刻起锁 15 分钟，不随第一次尝试的窗口提前解开
	n, _, err := s.attempts.Incr(ctx, key, giftAttemptsWindow, giftAttemptsMax, giftAttemptsWindow)
	if err != nil {
		return errs.Wrap(errs.Unavailable, err)
	}
	if n > giftAttemptsMax {
		return errGiftTooMany
	}
	return nil
}

func giftAttemptKey(kind string, hash []byte) string {
	return "reseller_gift_" + kind + ":" + hex.EncodeToString(hash[:12])
}

// GiftPreview 是兑换前看到的那张卡：套餐与流量；Redeemed 为真是已经兑换过（页面改让输当时的密码取回）。
type GiftPreview struct {
	ShopManaged  bool
	PlanName     string
	Permanent    bool
	TrafficLimit *int64
	Redeemed     bool
}

// PreviewGiftCard 兑换前看卡：输错、已退款、还没取出过的一律 ErrGiftCodeUnusable。不给链接。
func (s *Service) PreviewGiftCard(ctx context.Context, code string) (GiftPreview, error) {
	body, ok := normalizeGift(code, giftCodeLen)
	if !ok {
		return GiftPreview{}, ErrGiftCodeUnusable
	}
	card, found, err := s.repo.GiftCardByCode(ctx, s.giftHash(giftHashCode, body))
	if err != nil {
		return GiftPreview{}, err
	}
	if !found || !giftAccessible(ctx, card) {
		return GiftPreview{}, ErrGiftCodeUnusable
	}
	if card.PayOnRedeem && card.RedeemedAt == nil {
		q, err := s.currentGiftQuote(ctx, card, 0)
		if err != nil {
			return GiftPreview{}, err
		}
		return GiftPreview{ShopManaged: card.ShopManaged, PlanName: q.PlanName, Permanent: q.Permanent, TrafficLimit: q.TrafficLimit}, nil
	}
	v, err := s.subs.GiftCardView(ctx, card.SubscriptionID, card.ResellerID, card.ShopManaged)
	if err != nil {
		return GiftPreview{}, err
	}
	return GiftPreview{ShopManaged: card.ShopManaged, PlanName: v.PlanName, Permanent: v.Permanent, TrafficLimit: v.TrafficLimit, Redeemed: card.RedeemedAt != nil}, nil
}

type shopOwnerKey struct{}

// WithShopOwner 只由已核实店铺绑定的中间件设置。平台入口不设置。
func WithShopOwner(ctx context.Context, owner ShopBinding) context.Context {
	return context.WithValue(ctx, shopOwnerKey{}, owner)
}

func giftAccessible(ctx context.Context, card model.GiftCard) bool {
	shop, bound := ctx.Value(shopOwnerKey{}).(ShopBinding)
	return card.VoidedAt == nil && card.RevealedAt != nil && (!bound || (card.ShopManaged && card.ResellerID == shop.Owner))
}

func (s *Service) lockGiftShop(ctx context.Context) error {
	shop, bound := ctx.Value(shopOwnerKey{}).(ShopBinding)
	if !bound {
		return nil
	}
	ok, err := s.repo.LockShopBinding(ctx, shop.Owner, shop.Challenge, shop.Host)
	if err != nil {
		return err
	}
	if !ok {
		return ErrGiftCodeUnusable
	}
	return nil
}

// GiftSubscriptionID 仅允许本店用完整卡密定位自己管理的订阅。
func (s *Service) GiftSubscriptionID(ctx context.Context, code string) (uuid.UUID, error) {
	p, err := s.requireReseller(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	body, ok := normalizeGift(code, giftCodeLen)
	if !ok {
		return uuid.Nil, errGiftCardMissing
	}
	c, found, err := s.repo.GiftCardByCode(ctx, s.giftHash(giftHashCode, body))
	if err != nil {
		return uuid.Nil, err
	}
	if !found || !c.ShopManaged || c.ResellerID != p.UserID || c.RedeemedAt == nil {
		return uuid.Nil, errGiftCardMissing
	}
	return c.SubscriptionID, nil
}

var retryTokenPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// RedeemGiftCard 兑换时锁卡，扣款、开订阅、清卡密与记录重试凭证一起提交。
func (s *Service) RedeemGiftCard(ctx context.Context, code, secret, retryToken string) (GiftHolding, error) {
	body, ok := normalizeGift(code, giftCodeLen)
	if !ok {
		return GiftHolding{}, ErrGiftCodeUnusable
	}
	hash := s.giftHash(giftHashCode, body)
	card, found, err := s.repo.GiftCardByCode(ctx, hash)
	if err != nil {
		return GiftHolding{}, err
	}
	if !found || !giftAccessible(ctx, card) {
		return GiftHolding{}, ErrGiftCodeUnusable
	}
	if card.ShopManaged && !retryTokenPattern.MatchString(retryToken) {
		return GiftHolding{}, errs.Newf(errs.ValidationFailed, "请刷新页面后重新兑换")
	}
	if card.RedeemedAt != nil {
		return s.redeemAgain(ctx, card, hash, secret, retryToken)
	}
	var holder, phc string
	if !card.ShopManaged {
		// 旧卡在事务外算好 Argon2id。
		phc, err = s.users.HashHolderSecret(ctx, secret)
		if err != nil {
			return GiftHolding{}, err
		}
		holder, err = randomGiftBody(giftHolderLen)
		if err != nil {
			return GiftHolding{}, errs.Wrap(errs.Internal, err)
		}
	}
	var again *model.GiftCard
	var view subsvc.GiftCardView
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		var owner model.Reseller
		if card.PayOnRedeem {
			owner, err = s.lockActive(ctx, card.ResellerID)
			if err != nil {
				if errors.Is(err, errSuspended) || errors.Is(err, errNotReseller) {
					return errGiftUnavailable
				}
				return err
			}
		}
		if err := s.lockGiftShop(ctx); err != nil {
			return err
		}
		c, ok, err := s.repo.LockGiftCardByCode(ctx, hash)
		if err != nil {
			return err
		}
		if !ok || !giftAccessible(ctx, c) || c.ShopManaged != card.ShopManaged || c.ResellerID != card.ResellerID {
			return ErrGiftCodeUnusable
		}
		if c.RedeemedAt != nil {
			// 同一个客户的两次请求并发（网络重试）：后到的按重试处理
			again = &c
			return nil
		}
		if c.PayOnRedeem {
			if err := s.settleGift(ctx, &c, owner); err != nil {
				return err
			}
		}
		view, err = s.subs.GiftCardView(ctx, c.SubscriptionID, c.ResellerID, c.ShopManaged)
		if err != nil {
			return err
		}
		if c.ShopManaged {
			if view.Link == "" {
				return errGiftUnavailable
			}
			c.RetryHash = s.retryHash(c, retryToken, view.Link)
		} else {
			c.HolderIDSealed, err = s.sealer.Seal([]byte(holder), giftHolderAAD(c.ID))
			if err != nil {
				return errs.Wrap(errs.Internal, err)
			}
			c.HolderIDHash, c.HolderSecret = s.giftHash(giftHashHolder, holder), &phc
		}
		if ok, err := s.repo.RedeemGiftCard(ctx, c, s.clock()); err != nil {
			return err
		} else if !ok {
			return ErrGiftCodeUnusable
		}
		return s.writeAudit(ctx, ActionGiftCardRedeemed, resourceGiftCard, c.ID, map[string]any{
			"pay_on_redeem": c.PayOnRedeem, "unit_price": c.UnitPrice.StringFixed(2),
			"reseller_id": c.ResellerID.String(), "subscription_id": c.SubscriptionID.String(),
		})
	})
	if err != nil {
		return GiftHolding{}, err
	}
	if again != nil {
		return s.redeemAgain(ctx, *again, hash, secret, retryToken)
	}
	return GiftHolding{ShopManaged: card.ShopManaged, HolderID: groupGift(holder), View: view}, nil
}

var errGiftUnavailable = errs.Newf(errs.Conflict, "店家暂时无法开通这份套餐，卡密未使用。请联系店家后重试。")

func (s *Service) currentGiftQuote(ctx context.Context, c model.GiftCard, discount int) (ordersvc.GiftQuote, error) {
	b, err := s.repo.GiftBatch(ctx, c)
	if err != nil {
		return ordersvc.GiftQuote{}, err
	}
	return s.orders.GiftQuote(ctx, c.ResellerID, b.PlanID, b.PriceID, discount, true)
}

// settleGift 只在锁住分销商和未兑新卡后调用。订阅、账本和卡密随外层事务一起提交。
func (s *Service) settleGift(ctx context.Context, c *model.GiftCard, owner model.Reseller) error {
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return err
	}
	if !cfg.Enabled {
		return errGiftUnavailable
	}
	if err := s.subs.ResellerReady(ctx); err != nil {
		return err
	}
	start, err := s.dayStart(ctx, s.clock())
	if err != nil {
		return err
	}
	b, err := s.repo.GiftBatch(ctx, *c)
	if err != nil {
		return err
	}
	discount := discountOf(owner, cfg)
	q, err := s.orders.GiftQuote(ctx, c.ResellerID, b.PlanID, b.PriceID, discount, true)
	if err != nil {
		return err
	}
	got, err := s.orders.OpenResellerBatch(ctx, ordersvc.ResellerBatch{
		UserID: c.ResellerID, PlanID: b.PlanID, PriceID: q.PriceID, Labels: []string{""},
		DiscountBP: discount, DailyLimit: dailyLimitOf(owner, cfg), DayStart: start, Actor: ordersvc.Actor{Kind: ordersvc.ActorSystem},
	})
	if err != nil {
		if errors.Is(err, ordersvc.ErrResellerBalance) {
			return errGiftUnavailable
		}
		return err
	}
	c.SubscriptionID, c.UnitPrice = got.SubscriptionIDs[0], got.UnitPrice
	if c.ShopManaged {
		return nil
	}
	return s.subs.MarkGiftCard(ctx, c.SubscriptionID, c.ResellerID)
}

// 重试绑定卡、令牌和当时实际返回的链接，店铺重置后即使在窗口内也拿不到新链接。
func (s *Service) retryHash(card model.GiftCard, token, link string) []byte {
	return s.giftHash("retry:", card.ID.String()+":"+token+":"+link)
}

func (s *Service) redeemAgain(ctx context.Context, card model.GiftCard, codeHash []byte, secret, retryToken string) (GiftHolding, error) {
	if card.ShopManaged {
		if !s.clock().Before(card.RedeemedAt.Add(5 * time.Minute)) {
			return GiftHolding{}, ErrGiftCodeUnusable
		}
		var v subsvc.GiftCardView
		err := s.tx.Do(ctx, func(ctx context.Context) error {
			if err := s.lockGiftShop(ctx); err != nil {
				return err
			}
			var err error
			v, err = s.subs.GiftCardView(ctx, card.SubscriptionID, card.ResellerID, true)
			return err
		})
		if err != nil {
			return GiftHolding{}, err
		}
		if !hmac.Equal(card.RetryHash, s.retryHash(card, retryToken, v.Link)) {
			return GiftHolding{}, ErrGiftCodeUnusable
		}
		return GiftHolding{ShopManaged: true, View: v}, nil
	}
	key := giftAttemptKey("code", codeHash)
	if err := s.attempt(ctx, key); err != nil {
		return GiftHolding{}, err
	}
	phc := ""
	if card.HolderSecret != nil {
		phc = *card.HolderSecret
	}
	ok, err := s.users.VerifyHolderSecret(ctx, phc, secret)
	if err != nil {
		return GiftHolding{}, err
	}
	if !ok {
		return GiftHolding{}, ErrGiftSecretWrong
	}
	_ = s.attempts.Reset(ctx, key)
	return s.holding(ctx, card)
}

// holding 给回客户那一份：解开封存的管理编号，读订阅的当前样子。
func (s *Service) holding(ctx context.Context, card model.GiftCard) (GiftHolding, error) {
	holder, err := s.sealer.Open(card.HolderIDSealed, giftHolderAAD(card.ID))
	if err != nil {
		return GiftHolding{}, errs.Wrap(errs.Internal, err)
	}
	view, err := s.subs.GiftCardView(ctx, card.SubscriptionID, card.ResellerID, false)
	if err != nil {
		return GiftHolding{}, err
	}
	return GiftHolding{HolderID: groupGift(string(holder)), View: view}, nil
}

// holderCard 凭管理编号与密码认出客户的那张卡。编号格式不对、不存在、密码不对都回同一个错误，耗时相同（都付一次 Argon2id）。
func (s *Service) holderCard(ctx context.Context, holderID, secret string) (model.GiftCard, error) {
	body, ok := normalizeGift(holderID, giftHolderLen)
	if !ok {
		body = ""
	}
	hash := s.giftHash(giftHashHolder, body)
	key := giftAttemptKey("holder", hash)
	if err := s.attempt(ctx, key); err != nil {
		return model.GiftCard{}, err
	}
	var card model.GiftCard
	found := false
	if body != "" {
		c, ok, err := s.repo.GiftCardByHolder(ctx, hash)
		if err != nil {
			return model.GiftCard{}, err
		}
		card, found = c, ok
	}
	phc := ""
	if found && card.HolderSecret != nil {
		phc = *card.HolderSecret
	}
	ok, err := s.users.VerifyHolderSecret(ctx, phc, secret)
	if err != nil {
		return model.GiftCard{}, err
	}
	if !ok {
		return model.GiftCard{}, ErrGiftHolderInvalid
	}
	_ = s.attempts.Reset(ctx, key)
	return card, nil
}

// GiftHolder 是客户凭管理编号与密码查自己那一份（套餐、状态、用量、链接）。
func (s *Service) GiftHolder(ctx context.Context, holderID, secret string) (GiftHolding, error) {
	card, err := s.holderCard(ctx, holderID, secret)
	if err != nil {
		return GiftHolding{}, err
	}
	return s.holding(ctx, card)
}

// GiftHolderRotate 是客户给自己那一份换链接（旧链接立即失效：丢了的手机、别人的设备都不能再用），返回换后的样子。
func (s *Service) GiftHolderRotate(ctx context.Context, holderID, secret string) (GiftHolding, error) {
	card, err := s.holderCard(ctx, holderID, secret)
	if err != nil {
		return GiftHolding{}, err
	}
	if _, err := s.subs.GiftCardRotate(ctx, card.SubscriptionID, card.ResellerID); err != nil {
		return GiftHolding{}, err
	}
	return s.holding(ctx, card)
}
