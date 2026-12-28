package service

// 分销商分站（00262）的分销中心一侧：开通、分站名、开关、每档售价，与最近的分站订单。
// 售价是分销商自己定的绝对价：不低于此刻的拿货价（零售价 × 他的生效折扣，与开、续同一个口径），不超过 ¥10000。
// 客户一侧（公开页、下单、付款、查单）在 storefront_public.go；订单、结算与利润入账在 order 与 commission。

import (
	"context"
	"crypto/rand"
	"errors"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/module/reseller/model"
	"github.com/aegispanel/aegis/internal/module/reseller/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	// ActionStorefrontChanged 是分销商改了分站（开关、分站名或售价）的审计动作。
	ActionStorefrontChanged = "reseller.storefront_changed"
	// StorefrontTitleMax 是分站名最多几个字（与库约束同值）。
	StorefrontTitleMax = 40
	// StorefrontOrdersMax 是分销中心「最近的分站订单」最多列几张。
	StorefrontOrdersMax = 50
	storefrontCodeLen   = 8
	storefrontCodeChars = "abcdefghijkmnpqrstuvwxyz23456789"
)

// storefrontPriceMax 是分站售价上限（元，与库约束同值）。
var storefrontPriceMax = decimal.NewFromInt(10000)

var errStorefrontNotReleased = errs.Newf(errs.Unavailable, "分站暂未开放")

// StorefrontItem 是分站价格表的一行：主站此刻卖给这位分销商的一档价。
type StorefrontItem struct {
	PlanID       uuid.UUID
	PlanName     string
	Kind         string
	PriceID      uuid.UUID
	Interval     string
	Count        int
	ValidityDays *int
	List, Cost   decimal.Decimal
	// Amount 是他定的分站售价；nil = 没上架
	Amount *decimal.Decimal
}

// StorefrontView 是分销中心「分站」标签的内容。
type StorefrontView struct {
	Enabled     bool
	Code, Title string
	// URL 是分站地址：绑了自有域名用它，否则分销专用订阅域名加 /shop?s=<编号>；没开通、没配分销域名为空串
	URL   string
	Items []StorefrontItem
}

// StorefrontPriceInput 是一档价的分站售价。
type StorefrontPriceInput struct {
	PriceID uuid.UUID
	Amount  decimal.Decimal
}

// StorefrontSave 是保存分站：Prices 是全量，没列的档下架。
type StorefrontSave struct {
	Enabled bool
	Title   string
	Prices  []StorefrontPriceInput
}

// storefrontReleased 读分站的发布开关对这位分销商开没开（全站关着时后台名单里的照样开）。读出错按关。
func (s *Service) storefrontReleased(ctx context.Context, owner uuid.UUID) bool {
	on, err := s.settings.SwitchEnabledFor(ctx, settingssvc.SwitchReleaseResellerStorefront, owner)
	return err == nil && on
}

// MyStorefront 是分销中心读分站（暂停中也能看）。
func (s *Service) MyStorefront(ctx context.Context) (StorefrontView, error) {
	p, err := s.requireReseller(ctx)
	if err != nil {
		return StorefrontView{}, err
	}
	if !s.storefrontReleased(ctx, p.UserID) {
		return StorefrontView{}, errStorefrontNotReleased
	}
	return s.storefrontView(ctx, p.UserID)
}

func (s *Service) storefrontView(ctx context.Context, owner uuid.UUID) (StorefrontView, error) {
	m, _, err := s.repo.Reseller(ctx, owner, false)
	if err != nil {
		return StorefrontView{}, err
	}
	items, err := s.storefrontItems(ctx, m)
	if err != nil {
		return StorefrontView{}, err
	}
	row, ok, err := s.repo.Storefront(ctx, owner)
	if err != nil {
		return StorefrontView{}, err
	}
	out := StorefrontView{Items: items}
	if !ok {
		return out, nil
	}
	out.Enabled, out.Code, out.Title = row.Enabled, row.Code, row.Title
	if out.URL, err = s.storefrontURL(ctx, row); err != nil {
		return StorefrontView{}, err
	}
	prices, err := s.repo.StorefrontPrices(ctx, owner)
	if err != nil {
		return StorefrontView{}, err
	}
	byPrice := make(map[uuid.UUID]decimal.Decimal, len(prices))
	for _, p := range prices {
		byPrice[p.PriceID] = p.Amount
	}
	for i := range out.Items {
		if a, ok := byPrice[out.Items[i].PriceID]; ok {
			out.Items[i].Amount = &a
		}
	}
	return out, nil
}

// storefrontItems 是主站此刻卖给 m 的全部档（能新买的，加上只能续的），按套餐、档排好；拿货价按他的生效折扣算。
func (s *Service) storefrontItems(ctx context.Context, m model.Reseller) ([]StorefrontItem, error) {
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return nil, err
	}
	discount := discountOf(m, cfg)
	owner := m.UserID
	seen := map[uuid.UUID]bool{}
	var out []StorefrontItem
	for _, use := range []catalogsvc.Use{catalogsvc.UseNew, catalogsvc.UseRenewal} {
		offers, err := s.plans.ListOffers(ctx, catalogsvc.OfferRequest{Use: use, UserID: &owner})
		if err != nil {
			return nil, err
		}
		for _, op := range offers {
			for _, p := range op.Prices {
				if seen[p.ID] {
					continue
				}
				seen[p.ID] = true
				out = append(out, StorefrontItem{
					PlanID: op.Plan.ID, PlanName: op.Plan.Name, Kind: op.Plan.Kind, PriceID: p.ID,
					Interval: p.BillingInterval, Count: p.IntervalCount, ValidityDays: p.ValidityDays,
					List: p.UnitAmount, Cost: ordersvc.ShopCost(p.UnitAmount, discount),
				})
			}
		}
	}
	// 套餐按第一次出现的先后（目录顺序：推荐在前），同一套餐里档的先后照目录
	rank := map[uuid.UUID]int{}
	for i, it := range out {
		if _, ok := rank[it.PlanID]; !ok {
			rank[it.PlanID] = i
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return rank[out[i].PlanID] < rank[out[j].PlanID] })
	return out, nil
}

// storefrontURL 是分站地址：绑了自有域名（证书在用）用 https://<域名>/shop，否则分销专用订阅域名加 /shop?s=<编号>。
func (s *Service) storefrontURL(ctx context.Context, row repo.Storefront) (string, error) {
	shop, err := s.liveShop(ctx, row.Owner, "")
	if err != nil && !errors.Is(err, subsvc.ErrResellerDomainMissing) {
		return "", err
	}
	if shop.Host != "" {
		return "https://" + shop.Host + "/shop", nil
	}
	base, err := s.subs.ResellerRedeemURL(ctx)
	if errors.Is(err, subsvc.ErrResellerDomainMissing) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(base, "/redeem") + "/shop?s=" + row.Code, nil
}

// SaveStorefront 保存分站：第一次保存时发编号。售价只收主站此刻卖给他的档，不低于拿货价、不超过上限；同值不写不审计。
func (s *Service) SaveStorefront(ctx context.Context, in StorefrontSave) (StorefrontView, error) {
	p, m, err := s.requireActive(ctx)
	if err != nil {
		return StorefrontView{}, err
	}
	if !s.storefrontReleased(ctx, p.UserID) {
		return StorefrontView{}, errStorefrontNotReleased
	}
	title := strings.TrimSpace(in.Title)
	if utf8.RuneCountInString(title) > StorefrontTitleMax || hasControl(title) {
		return StorefrontView{}, errs.Invalid(map[string]string{"title": "分站名最多 40 个字，不能有控制字符"})
	}
	items, err := s.storefrontItems(ctx, m)
	if err != nil {
		return StorefrontView{}, err
	}
	prices, err := storefrontPrices(in.Prices, items)
	if err != nil {
		return StorefrontView{}, err
	}
	for range 3 {
		err = s.tx.Do(ctx, func(ctx context.Context) error {
			if _, err := s.lockActive(ctx, p.UserID); err != nil {
				return err
			}
			code, err := newStorefrontCode()
			if err != nil {
				return err
			}
			changed, err := s.repo.SaveStorefront(ctx, p.UserID, code, title, in.Enabled)
			if err != nil {
				return err
			}
			old, err := s.repo.StorefrontPrices(ctx, p.UserID)
			if err != nil {
				return err
			}
			if !samePrices(old, prices) {
				if err := s.repo.ReplaceStorefrontPrices(ctx, p.UserID, prices); err != nil {
					return err
				}
				changed = true
			}
			if !changed {
				return nil
			}
			return s.writeAudit(ctx, ActionStorefrontChanged, resourceUser, p.UserID, map[string]any{
				"enabled": in.Enabled, "title": title, "prices": len(prices),
			})
		})
		if !errors.Is(err, repo.ErrStorefrontCode) {
			break
		}
	}
	if err != nil {
		return StorefrontView{}, err
	}
	return s.storefrontView(ctx, p.UserID)
}

// storefrontPrices 校验一份全量售价：每档只能出现一次、属于 items，金额 > 0、整分、不低于拿货价、不超过上限。
// 字段键是 prices.<price_id>，页面按它把原话写在那一行。
func storefrontPrices(in []StorefrontPriceInput, items []StorefrontItem) ([]repo.StorefrontPrice, error) {
	byPrice := make(map[uuid.UUID]StorefrontItem, len(items))
	for _, it := range items {
		byPrice[it.PriceID] = it
	}
	fields := map[string]string{}
	seen := map[uuid.UUID]bool{}
	out := make([]repo.StorefrontPrice, 0, len(in))
	for _, p := range in {
		key := "prices." + p.PriceID.String()
		it, ok := byPrice[p.PriceID]
		switch {
		case seen[p.PriceID]:
			fields[key] = "同一档只能定一个价"
		case !ok:
			fields[key] = "这一档主站已经不卖了，请刷新页面"
		case !p.Amount.IsPositive() || !p.Amount.Equal(p.Amount.Truncate(2)):
			fields[key] = "请填大于 0 的金额"
		case p.Amount.LessThan(it.Cost):
			fields[key] = "不能低于拿货价 ¥" + it.Cost.StringFixed(2)
		case p.Amount.GreaterThan(storefrontPriceMax):
			fields[key] = "最多 ¥10000.00"
		}
		seen[p.PriceID] = true
		out = append(out, repo.StorefrontPrice{PriceID: p.PriceID, Amount: p.Amount})
	}
	if len(fields) > 0 {
		return nil, errs.Invalid(fields)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PriceID.String() < out[j].PriceID.String() })
	return out, nil
}

func samePrices(a, b []repo.StorefrontPrice) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].PriceID != b[i].PriceID || !a[i].Amount.Equal(b[i].Amount) {
			return false
		}
	}
	return true
}

// newStorefrontCode 随机发 8 位分站编号（小写字母与数字，去掉容易看错的 l、o、0、1）。
func newStorefrontCode() (string, error) {
	b := make([]byte, storefrontCodeLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = storefrontCodeChars[int(b[i])%len(storefrontCodeChars)]
	}
	return string(b), nil
}

// MyStorefrontOrders 是分销中心「最近的分站订单」（暂停中也能看）。
func (s *Service) MyStorefrontOrders(ctx context.Context, limit int) ([]ordersvc.ShopOrder, error) {
	p, err := s.requireReseller(ctx)
	if err != nil {
		return nil, err
	}
	if !s.storefrontReleased(ctx, p.UserID) {
		return nil, errStorefrontNotReleased
	}
	return s.orders.ShopOrders(ctx, p.UserID, min(max(limit, 1), StorefrontOrdersMax))
}
