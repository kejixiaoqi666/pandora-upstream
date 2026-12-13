package service

// 分销礼品卡（用户 12-13 定）：分销商批量开卡，每张卡一对一绑一份待激活的分销订阅（开卡与批量开同一条路：按分销价扣余额、
// 每日上限、自动建挂靠账号）。客户在公共兑换站（所有分销商共用）凭卡密兑换、查询这张卡、重置订阅链接，不用登录；
// 卡密只认这一张卡，查不到别家的东西。分销中心看开卡记录与卡列表，销毁、换链接沿用分销订阅的接口（不能续费）。

import (
	"context"
	"crypto/rand"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/module/reseller/model"
	"github.com/aegispanel/aegis/internal/module/reseller/repo"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	// ActionCardsOpened、ActionCardRedeemed、ActionCardReset 是分销礼品卡的审计动作。
	ActionCardsOpened  = "reseller.cards_opened"
	ActionCardRedeemed = "reseller.card_redeemed"
	ActionCardReset    = "reseller.card_reset"

	// cardRandomLen 是卡密随机段的长度（前缀之后），显示时每 4 位一组
	cardRandomLen = 12
	// cardAlphabet 去掉了容易看错的 0/O、1/I/L（与后台礼品卡同一套字符）
	cardAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	// cardGroup 是显示时每组的位数
	cardGroup = 4
	// CardPageMax 是卡列表、开卡记录一页最多多少条
	CardPageMax = 100
)

var (
	// errCardUnusable 是卡密不存在、已销毁、订阅已结束的统一说法（不区分，免得拿来试探）。
	errCardUnusable = errs.Newf(errs.NotFound, "这张卡不能用，请核对卡密")
	// errCardNotRedeemed 是还没兑换就来查、来重置。
	errCardNotRedeemed = errs.Newf(errs.Conflict, "这张卡还没兑换，请先兑换")
	// errCardRedeemed 是重复兑换。
	errCardRedeemed = errs.Newf(errs.Conflict, "这张卡已经兑换过了，请用查询")
)

// Hasher 是带密钥的摘要（*crypto.Keys 直接满足）。
type Hasher interface {
	HMAC(info string, data []byte) []byte
}

// Sealer 是封存（*crypto.Sealer 直接满足）：卡密密文让分销商之后还能再复制。
type Sealer interface {
	Seal(plain, aad []byte) ([]byte, error)
	Open(sealed, aad []byte) ([]byte, error)
}

// cardAAD 是卡密密文的附加数据：绑卡 id，密文换到别的卡上打不开。
func cardAAD(id uuid.UUID) []byte { return []byte("reseller_card:" + id.String()) }

// newCardCode 生成一张卡密（前缀 + 随机段，不带横线）；每个字符等概率。
func newCardCode(prefix string) (string, error) {
	const n = len(cardAlphabet)
	limit := byte(256 / n * n)
	out := make([]byte, 0, cardRandomLen)
	buf := make([]byte, cardRandomLen*2)
	for len(out) < cardRandomLen {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if b >= limit {
				continue
			}
			out = append(out, cardAlphabet[int(b)%n])
			if len(out) == cardRandomLen {
				break
			}
		}
	}
	return prefix + string(out), nil
}

// FormatCardCode 把卡密排成「前缀-XXXX-XXXX-XXXX」显示（随机段在末尾 cardRandomLen 位）。
func FormatCardCode(code string) string {
	if len(code) < cardRandomLen {
		return code
	}
	head, body := code[:len(code)-cardRandomLen], code[len(code)-cardRandomLen:]
	parts := make([]string, 0, 4)
	if head != "" {
		parts = append(parts, head)
	}
	for i := 0; i < len(body); i += cardGroup {
		parts = append(parts, body[i:i+cardGroup])
	}
	return strings.Join(parts, "-")
}

// MaskCardCode 是列表里给人认卡的掩码：中间一组换成点，例如 QIQI-5AVC-····-56D2。
func MaskCardCode(code string) string {
	parts := strings.Split(FormatCardCode(code), "-")
	if len(parts) >= 3 {
		parts[len(parts)-2] = strings.Repeat("·", cardGroup)
	}
	return strings.Join(parts, "-")
}

// normalizeCardCode 规整客户输入的卡密：去掉空白与横线、转大写；长度或字符不对 ok=false。
func normalizeCardCode(raw string) (string, bool) {
	var b strings.Builder
	for _, c := range strings.ToUpper(raw) {
		switch {
		case c == '-' || c == ' ' || c == '\t' || c == '\n' || c == '\r':
			continue
		case c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b.WriteRune(c)
		default:
			return "", false
		}
	}
	code := b.String()
	if len(code) < cardRandomLen || len(code) > cardRandomLen+8 {
		return "", false
	}
	return code, true
}

func (s *Service) hashCard(code string) []byte {
	return s.hasher.HMAC(crypto.InfoHMACResellerCard, []byte(code))
}

// OpenCardsInput 是一次批量开卡：同一个套餐、同一档价格、Count 张。
type OpenCardsInput struct {
	PlanID  uuid.UUID
	PriceID uuid.UUID
	Count   int
}

// OpenedCards 是批量开卡的结果（不带卡密：幂等重放会把响应落库，卡密另经 CardCodes 取）。
type OpenedCards struct {
	BatchID   uuid.UUID
	Count     int
	UnitPrice decimal.Decimal
	Total     decimal.Decimal
}

// OpenCards 批量开卡：与 Open 同一套检查与扣款，同一事务里给每份订阅发一张卡（卡密 HMAC 落库、密文封存）。
func (s *Service) OpenCards(ctx context.Context, in OpenCardsInput, reply func(OpenedCards) (idemsvc.Response, error)) (OpenedCards, error) {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return OpenedCards{}, err
	}
	if in.Count < 1 || in.Count > ordersvc.ResellerBatchMax {
		return OpenedCards{}, errs.Invalid(map[string]string{"count": "一次开 1–" + strconv.Itoa(ordersvc.ResellerBatchMax) + " 张"})
	}
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return OpenedCards{}, err
	}
	if !cfg.Enabled {
		return OpenedCards{}, errDisabled
	}
	if err := s.subs.ResellerReady(ctx); err != nil {
		return OpenedCards{}, err
	}
	start, err := s.dayStart(ctx, s.clock())
	if err != nil {
		return OpenedCards{}, err
	}
	var out OpenedCards
	var subIDs []uuid.UUID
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
		batch := uuid.Must(uuid.NewV7())
		cards := make([]model.Card, 0, len(got.SubscriptionIDs))
		for _, subID := range got.SubscriptionIDs {
			code, err := newCardCode(cfg.CardPrefix)
			if err != nil {
				return errs.Wrap(errs.Internal, err)
			}
			id := uuid.Must(uuid.NewV7())
			sealed, err := s.sealer.Seal([]byte(code), cardAAD(id))
			if err != nil {
				return errs.Wrap(errs.Internal, err)
			}
			cards = append(cards, model.Card{
				ID: id, ResellerID: p.UserID, SubscriptionID: subID, BatchID: batch,
				CodeHash: s.hashCard(code), CodeSealed: sealed, CodeTail: code[len(code)-cardGroup:],
				UnitPrice: got.UnitPrice,
			})
		}
		if err := s.repo.InsertCards(ctx, cards); err != nil {
			return err
		}
		subIDs = got.SubscriptionIDs
		out = OpenedCards{BatchID: batch, Count: len(cards), UnitPrice: got.UnitPrice, Total: got.Total}
		return s.writeAudit(ctx, ActionCardsOpened, resourceUser, p.UserID, map[string]any{
			"batch_id": batch.String(), "count": len(cards), "unit_price": got.UnitPrice.StringFixed(2), "total": got.Total.StringFixed(2),
		})
	}, replyOf(reply, &out))
	if err != nil {
		return OpenedCards{}, err
	}
	s.ensureOpenedAccounts(ctx, p.UserID, subIDs)
	return out, nil
}

// CardItem 是分销中心卡列表的一项：卡（掩码）与它那份订阅的当前情况。
type CardItem struct {
	ID         uuid.UUID
	BatchID    uuid.UUID
	Masked     string
	UnitPrice  decimal.Decimal
	RedeemedAt *time.Time
	CreatedAt  time.Time
	Sub        subsvc.ResellerItem
	HasSub     bool
}

// CardPage 是卡列表的一页。
type CardPage struct {
	Items []CardItem
	Total int
}

// CardListFilter 是卡列表的筛选：Redeemed 为 nil 不筛；BatchID 非 nil 只看这一批。
type CardListFilter struct {
	Redeemed *bool
	BatchID  *uuid.UUID
	Limit    int
	Offset   int
}

// Cards 列自己名下的卡（暂停中的分销商也能看）。
func (s *Service) Cards(ctx context.Context, f CardListFilter) (CardPage, error) {
	p, err := s.requireReseller(ctx)
	if err != nil {
		return CardPage{}, err
	}
	if f.Limit <= 0 || f.Limit > CardPageMax {
		f.Limit = CardPageMax
	}
	rows, err := s.repo.Cards(ctx, p.UserID, repo.CardFilter{Redeemed: f.Redeemed, BatchID: f.BatchID, Limit: f.Limit, Offset: max(f.Offset, 0)})
	if err != nil {
		return CardPage{}, err
	}
	out := CardPage{Items: make([]CardItem, 0, len(rows))}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		out.Total = r.Total
		ids = append(ids, r.SubscriptionID)
	}
	subs := map[uuid.UUID]subsvc.ResellerItem{}
	if len(ids) > 0 {
		page, err := s.subs.ResellerSubscriptions(ctx, p.UserID, subsvc.ResellerFilter{IDs: ids, Limit: len(ids)})
		if err != nil {
			return CardPage{}, err
		}
		for _, it := range page.Items {
			subs[it.ID] = it
		}
	}
	for _, r := range rows {
		it := CardItem{
			ID: r.ID, BatchID: r.BatchID, UnitPrice: r.UnitPrice, RedeemedAt: r.RedeemedAt, CreatedAt: r.CreatedAt,
			Masked: s.maskedOf(r.Card),
		}
		it.Sub, it.HasSub = subs[r.SubscriptionID]
		out.Items = append(out.Items, it)
	}
	return out, nil
}

// maskedOf 解开一张卡的卡密做掩码；解不开（换过主密钥等）只显示末 4 位。
func (s *Service) maskedOf(c model.Card) string {
	plain, err := s.sealer.Open(c.CodeSealed, cardAAD(c.ID))
	if err != nil {
		return "····-" + c.CodeTail
	}
	return MaskCardCode(string(plain))
}

// CardCodes 取自己名下一批卡里还没兑换的卡密（完整、已排好横线），给分销商再复制、下载。
func (s *Service) CardCodes(ctx context.Context, batchID uuid.UUID) ([]string, error) {
	p, err := s.requireReseller(ctx)
	if err != nil {
		return nil, err
	}
	no := false
	rows, err := s.repo.Cards(ctx, p.UserID, repo.CardFilter{Redeemed: &no, BatchID: &batchID, Limit: 1000})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- { // 按生成顺序
		plain, err := s.sealer.Open(rows[i].CodeSealed, cardAAD(rows[i].ID))
		if err != nil {
			return nil, errs.Wrap(errs.Internal, err)
		}
		out = append(out, FormatCardCode(string(plain)))
	}
	return out, nil
}

// CardBatch 是开卡记录的一行。
type CardBatch = repo.CardBatch

// CardBatches 列自己的开卡记录（新的在前）。
func (s *Service) CardBatches(ctx context.Context, limit, offset int) ([]CardBatch, error) {
	p, err := s.requireReseller(ctx)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > CardPageMax {
		limit = CardPageMax
	}
	return s.repo.CardBatches(ctx, p.UserID, limit, max(offset, 0))
}

// CardView 是兑换站上一张卡的情况。Link 只在查询、重置时给（兑换成功页不给订阅入口，引去查询）。
type CardView struct {
	Masked       string
	PlanName     string
	State        string
	PeriodEnd    time.Time
	Permanent    bool
	TrafficLimit *int64
	TrafficUsed  int64
	RedeemedAt   *time.Time
	Link         string
}

// cardSub 取卡绑的订阅；订阅不在（不该发生）或已结束（销毁、停用）按卡不能用处理。
func (s *Service) cardSub(ctx context.Context, c model.Card) (subsvc.ResellerItem, error) {
	page, err := s.subs.ResellerSubscriptions(ctx, c.ResellerID, subsvc.ResellerFilter{IDs: []uuid.UUID{c.SubscriptionID}, Limit: 1})
	if err != nil {
		return subsvc.ResellerItem{}, err
	}
	if len(page.Items) == 0 || page.Items[0].State == subsvc.ResellerStateEnded {
		return subsvc.ResellerItem{}, errCardUnusable
	}
	return page.Items[0], nil
}

func viewOf(code string, c model.Card, it subsvc.ResellerItem, withLink bool) CardView {
	v := CardView{
		Masked: MaskCardCode(code), PlanName: it.PlanName, State: it.State, PeriodEnd: it.PeriodEnd, Permanent: it.Permanent,
		TrafficLimit: it.TrafficLimit, TrafficUsed: it.TrafficUsed, RedeemedAt: c.RedeemedAt,
	}
	if withLink {
		v.Link = it.Link
	}
	return v
}

// findCard 按客户输入的卡密找卡（lock 时加行锁）；格式不对、不存在一律 errCardUnusable。
func (s *Service) findCard(ctx context.Context, raw string, lock bool) (string, model.Card, error) {
	code, ok := normalizeCardCode(raw)
	if !ok {
		return "", model.Card{}, errCardUnusable
	}
	c, found, err := s.repo.CardByHash(ctx, s.hashCard(code), lock)
	if err != nil {
		return "", model.Card{}, err
	}
	if !found {
		return "", model.Card{}, errCardUnusable
	}
	return code, c, nil
}

// RedeemCard 兑换一张卡（公共兑换站，不用登录）：标成已兑换，回套餐与到期（不给订阅链接，订阅入口只在查询结果里）。
func (s *Service) RedeemCard(ctx context.Context, raw string) (CardView, error) {
	var out CardView
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		code, c, err := s.findCard(ctx, raw, true)
		if err != nil {
			return err
		}
		if c.RedeemedAt != nil {
			return errCardRedeemed
		}
		it, err := s.cardSub(ctx, c)
		if err != nil {
			return err
		}
		now := s.clock()
		if ok, err := s.repo.MarkCardRedeemed(ctx, c.ID, now); err != nil {
			return err
		} else if !ok {
			return errCardRedeemed
		}
		c.RedeemedAt = &now
		out = viewOf(code, c, it, false)
		return s.writeAudit(ctx, ActionCardRedeemed, resourceUser, c.ResellerID, map[string]any{
			"card_id": c.ID.String(), "subscription_id": c.SubscriptionID.String(),
		})
	})
	return out, err
}

// QueryCard 查一张卡（公共兑换站）：只回这张卡自己的情况与订阅链接；没兑换的先去兑换。
func (s *Service) QueryCard(ctx context.Context, raw string) (CardView, error) {
	code, c, err := s.findCard(ctx, raw, false)
	if err != nil {
		return CardView{}, err
	}
	if c.RedeemedAt == nil {
		return CardView{}, errCardNotRedeemed
	}
	it, err := s.cardSub(ctx, c)
	if err != nil {
		return CardView{}, err
	}
	return viewOf(code, c, it, true), nil
}

// ResetCard 重置一张已兑换的卡的订阅链接（公共兑换站）：旧链接立即失效，回新的情况与链接。
// 与分销商自己换链接同一条路（ResellerRotate，按卡记着的分销商校验归属）。
func (s *Service) ResetCard(ctx context.Context, raw string) (CardView, error) {
	code, c, err := s.findCard(ctx, raw, false)
	if err != nil {
		return CardView{}, err
	}
	if c.RedeemedAt == nil {
		return CardView{}, errCardNotRedeemed
	}
	if _, err := s.cardSub(ctx, c); err != nil {
		return CardView{}, err
	}
	if _, err := s.subs.ResellerRotate(ctx, c.SubscriptionID, c.ResellerID, subsvc.Actor{Kind: subsvc.ActorSystem}); err != nil {
		return CardView{}, err
	}
	if err := s.writeAudit(ctx, ActionCardReset, resourceUser, c.ResellerID, map[string]any{
		"card_id": c.ID.String(), "subscription_id": c.SubscriptionID.String(),
	}); err != nil {
		return CardView{}, err
	}
	it, err := s.cardSub(ctx, c)
	if err != nil {
		return CardView{}, err
	}
	return viewOf(code, c, it, true), nil
}
