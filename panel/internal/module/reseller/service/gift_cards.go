package service

// 分销礼品卡：分销商这一侧（功能来源 PR #228，xiaobai 12-13 定，规则见 .agents/rules/module-reseller-gift.md）。
//
//   - 开卡 OpenGiftCards：按分销价批量开，一卡一份待激活的分销订阅（经 order 的 OpenResellerBatch，复用折扣、每日上限、
//     余额扣款与审计），同一事务里标礼品卡、生成卡密（库里只存 HMAC 与封存的明文）、记开卡批次。
//   - 取卡密 RevealGiftCards：按张取，第一次显示完整卡密就记 revealed_at，之后这张不能自助退款。
//   - 退款 RefundGiftCards：只退从没取出过的卡，按开卡价原数退回余额，卡作废、卡密清掉。
//   - 取卡密、退款、兑换都先锁卡行（FOR UPDATE），同一张卡上三者互斥；锁序：用户行 → 分销商行 → 卡（按 id）→ 订阅 → 账务科目。
//   - 暂停的分销商不能开卡、取卡密、退款（requireActive / lockActive）；已取出的卡照常能兑，已兑换的客户照常用。

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/module/reseller/model"
	"github.com/aegispanel/aegis/internal/module/reseller/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 礼品卡的审计动作。
const (
	ActionGiftCardsOpened   = "reseller.gift_cards_opened"
	ActionGiftCardsRevealed = "reseller.gift_cards_revealed"
	ActionGiftCardsRefunded = "reseller.gift_cards_refunded"
	ActionGiftCardRedeemed  = "reseller.gift_card_redeemed"
	ActionIntroChanged      = "reseller.intro_changed"
	resourceGiftCard        = "reseller_gift_card"

	// GiftCardPickMax 是一次取卡密、退款最多几张（与一次开卡的上限同值）。
	GiftCardPickMax = ordersvc.ResellerBatchMax
	// GiftCardPageMax 是卡列表、开卡记录一页最多几行。
	GiftCardPageMax = 200

	taglineMax = 60
	introMax   = 500
)

var (
	errGiftCardMissing  = errs.Newf(errs.NotFound, "有的卡找不到，刷新后再试")
	errGiftCardClosed   = errs.Newf(errs.Conflict, "已兑换或已退款的卡不能再取卡密")
	errGiftCardRevealed = errs.Newf(errs.Conflict, "取出过卡密的卡不能自助退款，有问题请提交工单")
	errGiftCardVoided   = errs.Newf(errs.Conflict, "这张卡已经退过款了")
	errGiftNotReleased  = errs.Newf(errs.Unavailable, "礼品卡暂未开放")
)

// giftReleased 读礼品卡的发布开关（settings 的 release.reseller.gift_cards，00231 种成关）。只管开新卡：
// 关着时新版也不写礼品卡订阅，只换程序回滚到不认识礼品卡的旧版时不会把客户的订阅交回分销商。读出错按关。
func (s *Service) giftReleased(ctx context.Context) bool {
	on, err := s.settings.SwitchEnabled(ctx, settingssvc.SwitchReleaseResellerGiftCards)
	return err == nil && on
}

// giftHash 是卡密正文、管理编号正文的查找哈希（按用途加前缀做域分隔）。
func (s *Service) giftHash(kind, body string) []byte {
	return s.keys.HMAC(crypto.InfoHMACResellerGiftCard, []byte(kind+body))
}

// GiftOpenInput 是一次开卡：同一个套餐、同一档价格开 Count 张。
type GiftOpenInput struct {
	PlanID  uuid.UUID
	PriceID uuid.UUID
	Count   int
}

// GiftOpened 是一次开卡的结果。
type GiftOpened struct {
	BatchID   uuid.UUID
	Count     int
	UnitPrice decimal.Decimal
	Total     decimal.Decimal
}

// OpenGiftCards 批量开礼品卡：总开关开着、分销专用域名配好了、余额够、没超每日上限（与开订阅合计）才开，整批一个事务。
func (s *Service) OpenGiftCards(ctx context.Context, in GiftOpenInput, reply func(GiftOpened) (idemsvc.Response, error)) (GiftOpened, error) {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return GiftOpened{}, err
	}
	if in.Count < 1 || in.Count > ordersvc.ResellerBatchMax {
		return GiftOpened{}, errs.Invalid(map[string]string{"count": "一次开 1–" + strconv.Itoa(ordersvc.ResellerBatchMax) + " 张"})
	}
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return GiftOpened{}, err
	}
	if !cfg.Enabled {
		return GiftOpened{}, errDisabled
	}
	if !s.giftReleased(ctx) {
		return GiftOpened{}, errGiftNotReleased
	}
	if err := s.subs.ResellerReady(ctx); err != nil {
		return GiftOpened{}, err
	}
	start, err := s.dayStart(ctx, s.clock())
	if err != nil {
		return GiftOpened{}, err
	}
	bodies := make([]string, in.Count)
	for i := range bodies {
		if bodies[i], err = randomGiftBody(giftCodeLen); err != nil {
			return GiftOpened{}, errs.Wrap(errs.Internal, err)
		}
	}
	var out GiftOpened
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
			UserID: p.UserID, PlanID: in.PlanID, PriceID: in.PriceID, Labels: make([]string, in.Count),
			DiscountBP: discountOf(locked, cfg), DailyLimit: dailyLimitOf(locked, cfg), DayStart: start, Actor: orderActor(p),
		})
		if err != nil {
			return err
		}
		batch := model.GiftCardBatch{
			ID: uuid.Must(uuid.NewV7()), ResellerID: p.UserID, PlanID: in.PlanID, PriceID: in.PriceID,
			Count: in.Count, UnitPrice: got.UnitPrice, Total: got.Total,
		}
		cards := make([]model.GiftCard, 0, in.Count)
		for i, subID := range got.SubscriptionIDs {
			if err := s.subs.MarkGiftCard(ctx, subID, p.UserID); err != nil {
				return err
			}
			id := uuid.Must(uuid.NewV7())
			sealed, err := s.sealer.Seal([]byte(bodies[i]), giftCodeAAD(id))
			if err != nil {
				return errs.Wrap(errs.Internal, err)
			}
			cards = append(cards, model.GiftCard{
				ID: id, ResellerID: p.UserID, SubscriptionID: subID, CodeHash: s.giftHash(giftHashCode, bodies[i]),
				CodeSealed: sealed, CodeTail: bodies[i][giftCodeLen-giftTailLen:], UnitPrice: got.UnitPrice,
			})
		}
		if err := s.repo.InsertGiftCardBatch(ctx, &batch, cards); err != nil {
			return err
		}
		out = GiftOpened{BatchID: batch.ID, Count: in.Count, UnitPrice: got.UnitPrice, Total: got.Total}
		return s.writeAudit(ctx, ActionGiftCardsOpened, resourceUser, p.UserID, map[string]any{
			"batch_id": batch.ID.String(), "plan_id": in.PlanID.String(), "price_id": in.PriceID.String(),
			"count": in.Count, "unit_price": got.UnitPrice.StringFixed(2), "total": got.Total.StringFixed(2),
		})
	}, replyOf(reply, &out))
	if err != nil {
		return GiftOpened{}, err
	}
	return out, nil
}

// pickGiftCards 去重、按 id 升序，检查张数。
func pickGiftCards(ids []uuid.UUID) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if id != uuid.Nil && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if len(out) < 1 || len(out) > GiftCardPickMax {
		return nil, errs.Invalid(map[string]string{"ids": "一次选 1–" + strconv.Itoa(GiftCardPickMax) + " 张"})
	}
	slices.SortFunc(out, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	return out, nil
}

// lockOwnGiftCards 锁住 owner 名下的这些卡；有一张不是他的就整批拒绝。
func (s *Service) lockOwnGiftCards(ctx context.Context, owner uuid.UUID, ids []uuid.UUID) ([]model.GiftCard, error) {
	cards, err := s.repo.LockGiftCards(ctx, owner, ids)
	if err != nil {
		return nil, err
	}
	if len(cards) != len(ids) {
		return nil, errGiftCardMissing
	}
	return cards, nil
}

// RevealedCard 是取出的一张卡密。
type RevealedCard struct {
	ID   uuid.UUID
	Code string
}

// RevealGiftCards 取出这些卡的完整卡密（已兑换、已退款的拒绝）。第一次取出的记 revealed_at：从此这张不能自助退款。
func (s *Service) RevealGiftCards(ctx context.Context, ids []uuid.UUID) ([]RevealedCard, error) {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return nil, err
	}
	ids, err = pickGiftCards(ids)
	if err != nil {
		return nil, err
	}
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return nil, err
	}
	var out []RevealedCard
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if _, err := s.lockActive(ctx, p.UserID); err != nil {
			return err
		}
		cards, err := s.lockOwnGiftCards(ctx, p.UserID, ids)
		if err != nil {
			return err
		}
		out = make([]RevealedCard, 0, len(cards))
		first := 0
		for _, c := range cards {
			if c.RedeemedAt != nil || c.VoidedAt != nil || c.CodeSealed == nil {
				return errGiftCardClosed
			}
			if c.RevealedAt == nil {
				first++
			}
			body, err := s.sealer.Open(c.CodeSealed, giftCodeAAD(c.ID))
			if err != nil {
				return errs.Wrap(errs.Internal, err)
			}
			out = append(out, RevealedCard{ID: c.ID, Code: formatGiftCode(cfg.GiftCardPrefix, string(body))})
		}
		// 锁住之后不该再变；万一变了（已兑换或已退款），整批不给卡密
		if n, err := s.repo.MarkGiftCardsRevealed(ctx, ids, s.clock()); err != nil {
			return err
		} else if n != int64(len(ids)) {
			return errGiftCardClosed
		}
		return s.writeAudit(ctx, ActionGiftCardsRevealed, resourceUser, p.UserID, map[string]any{
			"count": len(cards), "first_reveals": first,
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GiftRefunded 是一次退款的结果。
type GiftRefunded struct {
	Count int
	Total decimal.Decimal
}

// RefundGiftCards 退这些卡：只许从没取出过、没兑换的，按开卡价原数退回余额，卡作废。有一张不能退整批拒绝。
func (s *Service) RefundGiftCards(ctx context.Context, ids []uuid.UUID, reply func(GiftRefunded) (idemsvc.Response, error)) (GiftRefunded, error) {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return GiftRefunded{}, err
	}
	ids, err = pickGiftCards(ids)
	if err != nil {
		return GiftRefunded{}, err
	}
	var out GiftRefunded
	err = s.withReply(ctx, func(ctx context.Context) error {
		if _, err := s.lockActive(ctx, p.UserID); err != nil {
			return err
		}
		cards, err := s.lockOwnGiftCards(ctx, p.UserID, ids)
		if err != nil {
			return err
		}
		out = GiftRefunded{Total: decimal.Zero}
		now := s.clock()
		for _, c := range cards {
			switch repo.GiftCardStatus(c) {
			case repo.GiftVoided:
				return errGiftCardVoided
			case repo.GiftRevealed, repo.GiftRedeemed:
				return errGiftCardRevealed
			}
			refund, err := s.orders.RefundResellerGiftCard(ctx, p.UserID, c.SubscriptionID, orderActor(p))
			if err != nil {
				return err
			}
			if ok, err := s.repo.VoidGiftCard(ctx, c.ID, now); err != nil {
				return err
			} else if !ok {
				return errGiftCardRevealed
			}
			out.Count++
			out.Total = out.Total.Add(refund)
		}
		return s.writeAudit(ctx, ActionGiftCardsRefunded, resourceUser, p.UserID, map[string]any{
			"count": out.Count, "total": out.Total.StringFixed(2),
		})
	}, replyOf(reply, &out))
	if err != nil {
		return GiftRefunded{}, err
	}
	return out, nil
}

// GiftCardQuery 是分销商卡列表的筛选：Status 为空不筛，Tail 是卡号末尾（1–4 位，空白、大小写不论）。
type GiftCardQuery struct {
	Status string
	Tail   string
	Limit  int
	Offset int
}

// GiftCardItem 是卡列表的一行：只有末尾 4 位，没有完整卡密，也没有兑换人的任何信息。
type GiftCardItem struct {
	ID         uuid.UUID
	PlanID     uuid.UUID
	PlanName   string
	Tail       string
	Status     string
	CreatedAt  time.Time
	RevealedAt *time.Time
	RedeemedAt *time.Time
	VoidedAt   *time.Time
	UnitPrice  decimal.Decimal
}

// GiftCardPage 是卡列表的一页，带各状态的张数与当前的卡密前缀。
type GiftCardPage struct {
	Items  []GiftCardItem
	Total  int
	Counts map[string]int
	Prefix string
	// RedeemURL 是公共兑换页地址（分销专用订阅域名上的 /redeem）；分销专用域名没配时为空
	RedeemURL string
}

// GiftCards 列自己的卡（新开的在前；暂停中也能看）。
func (s *Service) GiftCards(ctx context.Context, q GiftCardQuery) (GiftCardPage, error) {
	p, err := s.requireReseller(ctx)
	if err != nil {
		return GiftCardPage{}, err
	}
	switch q.Status {
	case "", repo.GiftStock, repo.GiftRevealed, repo.GiftRedeemed, repo.GiftVoided:
	default:
		return GiftCardPage{}, errs.Invalid(map[string]string{"status": "状态只能是 stock、revealed、redeemed、voided"})
	}
	// 与卡密规整同口径：只留字母数字、转大写，取最后 4 位（前端 gift-logic.ts 的 giftTailQuery 同样做）
	tail := strings.Map(func(r rune) rune {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, strings.ToUpper(q.Tail))
	if len(tail) > giftTailLen {
		tail = tail[len(tail)-giftTailLen:]
	}
	if q.Limit <= 0 || q.Limit > GiftCardPageMax {
		q.Limit = GiftCardPageMax
	}
	rows, err := s.repo.GiftCards(ctx, p.UserID, repo.GiftCardFilter{Status: q.Status, Tail: tail, Limit: q.Limit, Offset: max(q.Offset, 0)})
	if err != nil {
		return GiftCardPage{}, err
	}
	counts, err := s.repo.GiftCardCounts(ctx, p.UserID)
	if err != nil {
		return GiftCardPage{}, err
	}
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return GiftCardPage{}, err
	}
	planIDs := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		planIDs = append(planIDs, r.PlanID)
	}
	names, err := s.planNames(ctx, planIDs)
	if err != nil {
		return GiftCardPage{}, err
	}
	redeemURL, err := s.subs.ResellerRedeemURL(ctx)
	if err != nil && !errors.Is(err, subsvc.ErrResellerDomainMissing) {
		return GiftCardPage{}, err
	}
	out := GiftCardPage{Items: make([]GiftCardItem, 0, len(rows)), Counts: counts, Prefix: cfg.GiftCardPrefix, RedeemURL: redeemURL}
	for _, r := range rows {
		out.Total = r.Total
		out.Items = append(out.Items, GiftCardItem{
			ID: r.ID, PlanID: r.PlanID, PlanName: names[r.PlanID], Tail: r.CodeTail, Status: r.Status,
			CreatedAt: r.CreatedAt, RevealedAt: r.RevealedAt, RedeemedAt: r.RedeemedAt, VoidedAt: r.VoidedAt, UnitPrice: r.UnitPrice,
		})
	}
	return out, nil
}

// GiftBatch 是开卡记录的一行。
type GiftBatch struct {
	ID        uuid.UUID
	PlanID    uuid.UUID
	PlanName  string
	Count     int
	UnitPrice decimal.Decimal
	Total     decimal.Decimal
	CreatedAt time.Time
	// Stock、Revealed、Redeemed、Voided 是这批卡现在各状态的张数
	Stock, Revealed, Redeemed, Voided int
}

// GiftBatches 列自己的开卡记录（新的在前），返回一页与总条数。
func (s *Service) GiftBatches(ctx context.Context, limit, offset int) ([]GiftBatch, int, error) {
	p, err := s.requireReseller(ctx)
	if err != nil {
		return nil, 0, err
	}
	if limit <= 0 || limit > GiftCardPageMax {
		limit = GiftCardPageMax
	}
	rows, err := s.repo.GiftCardBatches(ctx, p.UserID, limit, max(offset, 0))
	if err != nil {
		return nil, 0, err
	}
	planIDs := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		planIDs = append(planIDs, r.PlanID)
	}
	names, err := s.planNames(ctx, planIDs)
	if err != nil {
		return nil, 0, err
	}
	out, total := make([]GiftBatch, 0, len(rows)), 0
	for _, r := range rows {
		total = r.All
		out = append(out, GiftBatch{
			ID: r.ID, PlanID: r.PlanID, PlanName: names[r.PlanID], Count: r.Count, UnitPrice: r.UnitPrice, Total: r.Total,
			CreatedAt: r.CreatedAt, Stock: r.Stock, Revealed: r.Revealed, Redeemed: r.Redeemed, Voided: r.Voided,
		})
	}
	return out, total, nil
}

// planNames 取套餐名（已删除的套餐照常给原名）。
func (s *Service) planNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	plans, err := s.plans.PlansByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]string, len(plans))
	for id, p := range plans {
		out[id] = p.Name
	}
	return out, nil
}

// SetIntro 是分销商改品牌简介与介绍（他卖出的订阅的导入页显示；空串 = 不显示）。简介一行 ≤60 字，介绍 ≤500 字、可换行。
// 暂停中不能改（403）：暂停期间导入页不显示，后台也可能刚清掉不合适的内容。
func (s *Service) SetIntro(ctx context.Context, tagline, intro string) error {
	p, err := principal(ctx)
	if err != nil {
		return err
	}
	tagline = strings.TrimSpace(tagline)
	intro = strings.TrimSpace(strings.ReplaceAll(intro, "\r\n", "\n"))
	fields := map[string]string{}
	if utf8.RuneCountInString(tagline) > taglineMax || hasControl(tagline) {
		fields["tagline"] = "简介最多 60 个字，不能换行"
	}
	if utf8.RuneCountInString(intro) > introMax || hasControl(intro, '\n') {
		fields["intro"] = "介绍最多 500 个字"
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		m, ok, err := s.repo.Reseller(ctx, p.UserID, true)
		if err != nil {
			return err
		}
		if !ok {
			return errNotReseller
		}
		if m.Status != StatusActive {
			return errSuspended
		}
		if m.Tagline == tagline && m.Intro == intro {
			return nil
		}
		if err := s.repo.UpdateReseller(ctx, p.UserID, map[string]any{"tagline": tagline, "intro": intro}, s.clock()); err != nil {
			return err
		}
		return s.writeAudit(ctx, ActionIntroChanged, resourceUser, p.UserID, map[string]any{
			"tagline_before": m.Tagline, "tagline_after": tagline, "intro_before": m.Intro, "intro_after": intro,
		})
	})
}
