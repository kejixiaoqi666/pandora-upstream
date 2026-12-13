package service

// 分销中心要的读与换链接：列表（带链接、流量、到期）、按链接认出是哪一份（批量续费的 CSV 用）、各状态份数、换链接。
// 链接一律出在分销专用组里基础权重最高的域名（发卡网里卖出去的链接要稳定，不随机）；没有分销专用组时链接为空串，不回落主域名。

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

const (
	// ResellerPageMax 是分销中心列表一页最多几份（导出也按这个一页页取）。
	ResellerPageMax = 500
	// ResellerResolveMax 是一次最多认几条链接。
	ResellerResolveMax = 500

	// ActionResellerLinkRotated 是分销商在分销中心换一份分销订阅的链接。
	ActionResellerLinkRotated = "subscription.reseller_link_rotated"
)

// ErrResellerDomainMissing 是后台还没配分销专用的订阅域名组：分销订阅的链接不能出在主域名上，所以不许开。
var ErrResellerDomainMissing = errs.Newf(errs.Conflict, "分销还没准备好，请联系客服")

// ResellerItem 是分销中心列表的一份。
type ResellerItem struct {
	ID       uuid.UUID
	Label    string
	PlanID   uuid.UUID
	PlanName string
	// State 是 pending（还没被客户用过）、live、expired（过期、还能续）、ended（已停用或已销毁）
	State     string
	PeriodEnd time.Time
	Permanent bool
	// Link 是当前有效链接；已停用的、没有分销域名组时为空串
	Link          string
	LastFetchedAt *time.Time
	// TrafficLimit 为 nil 是不限；TrafficUsed 是本期已用
	TrafficLimit *int64
	TrafficUsed  int64
	CreatedAt    time.Time
	// AccountEmail 是挂靠账号的邮箱；还没建为空串
	AccountEmail string
	// AccountID 是挂靠账号；还没建为 nil
	AccountID *uuid.UUID
	// PausedBy 非空 = 订阅链接暂停中（system 长期未用、reseller 分销商自己停的、admin 后台停的）
	PausedBy string
}

// ResellerPage 是分销中心列表的一页。
type ResellerPage struct {
	Items []ResellerItem
	Total int
}

// ResellerCounts 是分销中心概览的各状态份数。
type ResellerCounts = repo.ResellerCounts

// ResellerFilter 是分销中心列表的筛选：Q 按备注包含匹配，或是一条当前有效的链接（裸令牌也行）；State 见 ResellerItem.State，空 = 全部。
// TokenHash 由 ResellerSubscriptions 按 Q 自己算，调用方不填。
type ResellerFilter = repo.ResellerFilter

// resellerBase 取分销专用组的稳定域名；没有组回 false。
func (s *Service) resellerBase(ctx context.Context, d *Delivery) (string, bool, error) {
	ex, err := s.extras.get(ctx, d.Extras, extrasSource{s}, s.clock())
	if err != nil {
		return "", false, err
	}
	g := ex.domains.resellerGroup()
	if g == nil {
		return "", false, nil
	}
	return stableBaseURL(g), true, nil
}

// ResellerRedeemURL 是分销礼品卡的公共兑换页地址（分销专用组的稳定域名 + /redeem）；没配分销专用组回 ErrResellerDomainMissing。
func (s *Service) ResellerRedeemURL(ctx context.Context) (string, error) {
	d, err := s.needDelivery()
	if err != nil {
		return "", err
	}
	base, ok, err := s.resellerBase(ctx, d)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrResellerDomainMissing
	}
	return strings.TrimRight(base, "/") + "/redeem", nil
}

// ResellerReady 报告分销专用的订阅域名组配好了没有（开分销订阅前查；没配回 ErrResellerDomainMissing）。
func (s *Service) ResellerReady(ctx context.Context) error {
	d, err := s.needDelivery()
	if err != nil {
		return err
	}
	_, ok, err := s.resellerBase(ctx, d)
	if err != nil {
		return err
	}
	if !ok {
		return ErrResellerDomainMissing
	}
	return nil
}

// ResellerSubscriptions 列 owner 名下的分销订阅（新开的在前），一页最多 ResellerPageMax 份。
func (s *Service) ResellerSubscriptions(ctx context.Context, owner uuid.UUID, f ResellerFilter) (ResellerPage, error) {
	switch f.State {
	case "", repo.ResellerStatePending, repo.ResellerStateLive, repo.ResellerStateExpired, repo.ResellerStateEnded, repo.ResellerStatePaused:
	default:
		return ResellerPage{}, errs.Invalid(map[string]string{"state": "状态只能是 pending、live、expired、ended、paused"})
	}
	if f.Plan != "" {
		if _, err := uuid.Parse(f.Plan); err != nil {
			return ResellerPage{}, errs.Invalid(map[string]string{"plan_id": "套餐编号无效"})
		}
	}
	if f.Kind != "" && f.Kind != "one_time" && f.Kind != "subscription" || f.Expiry != "" && f.Expiry != "permanent" && f.Expiry != "3" && f.Expiry != "7" && f.Expiry != "30" ||
		f.Sort != "" && f.Sort != "new" && f.Sort != "expire" && f.Sort != "traffic" {
		return ResellerPage{}, errs.Invalid(map[string]string{"filter": "筛选条件无效"})
	}
	if f.Limit <= 0 || f.Limit > ResellerPageMax {
		f.Limit = ResellerPageMax
	}
	f.Offset = max(f.Offset, 0)
	f.Q = strings.TrimSpace(f.Q)
	// 搜索词也可以是整条链接或裸令牌（客户拿链接来问是哪一份），同「按链接续费」只认当前有效的链接
	f.TokenHash = nil
	if token := tokenFromLink(f.Q); len(token) >= minTokenLen {
		sum := sha256.Sum256([]byte(token))
		f.TokenHash = sum[:]
	}
	d, err := s.needDelivery()
	if err != nil {
		return ResellerPage{}, err
	}
	prefix, err := s.pathPrefix(ctx, d)
	if err != nil {
		return ResellerPage{}, err
	}
	base, hasBase, err := s.resellerBase(ctx, d)
	if err != nil {
		return ResellerPage{}, err
	}
	now := s.clock()
	rows, err := s.repo.ResellerSubscriptions(ctx, owner, f, now)
	if err != nil {
		return ResellerPage{}, subErr(err)
	}
	planIDs := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		planIDs = append(planIDs, r.PlanID)
	}
	plans, err := s.catalog.PlansByIDs(ctx, planIDs)
	if err != nil {
		return ResellerPage{}, err
	}
	out := ResellerPage{Items: make([]ResellerItem, 0, len(rows))}
	for _, r := range rows {
		out.Total = r.Total
		it := ResellerItem{
			ID: r.ID, PlanID: r.PlanID, PlanName: plans[r.PlanID].Name,
			State:     resellerState(r, now),
			PeriodEnd: r.PeriodEnd, Permanent: r.Permanent,
			LastFetchedAt: r.LastFetchedAt, CreatedAt: r.CreatedAt,
		}
		if r.Label != nil {
			it.Label = *r.Label
		}
		it.AccountID = r.AccountUserID
		if r.PausedBy != nil {
			it.PausedBy = *r.PausedBy
		}
		if r.AccountEmail != nil {
			it.AccountEmail = *r.AccountEmail
		}
		if r.TrafficLimit != nil {
			total := *r.TrafficLimit
			if r.TrafficBonus != nil {
				total += *r.TrafficBonus
			}
			it.TrafficLimit = &total
		}
		if r.TrafficUsed != nil {
			it.TrafficUsed = *r.TrafficUsed
		}
		if hasBase && len(r.TokenEncrypted) > 0 && it.State != repo.ResellerStateEnded {
			plain, err := s.sealer.Open(r.TokenEncrypted, CredentialAAD(r.ID))
			if err != nil {
				plog.From(ctx).Warn("分销订阅链接解封失败，跳过链接", zap.String("subscription_id", r.ID.String()))
			} else {
				it.Link = linkURL(base, prefix, string(plain))
			}
		}
		out.Items = append(out.Items, it)
	}
	return out, nil
}

// resellerState 把一行折成分销中心的状态。
func resellerState(r repo.ResellerRow, now time.Time) string {
	if r.ActivationPending && r.RenewalClosedAt == nil {
		return repo.ResellerStatePending
	}
	switch StateAt(r.Status, r.PeriodEnd, r.RenewalClosedAt, r.ActivationPending, now) {
	case StateLive:
		return repo.ResellerStateLive
	case StateRevivable:
		return repo.ResellerStateExpired
	}
	return repo.ResellerStateEnded
}

// ResellerCountsOf 是 owner 名下分销订阅各状态的份数。
func (s *Service) ResellerCountsOf(ctx context.Context, owner uuid.UUID) (ResellerCounts, error) {
	c, err := s.repo.ResellerCountsByOwner(ctx, owner, s.clock())
	return c, subErr(err)
}

// ResellerResolveLinks 认出一批链接（或裸令牌）各是 owner 名下哪一份分销订阅（当前有效的链接才认）：原文 → 订阅 id，认不出的不在结果里。
// 只按令牌哈希查，链接里的域名与前缀不看（分销商可能改过域名，旧导出的 CSV 也能用）。
func (s *Service) ResellerResolveLinks(ctx context.Context, owner uuid.UUID, links []string) (map[string]uuid.UUID, error) {
	if len(links) > ResellerResolveMax {
		return nil, errs.Invalid(map[string]string{"links": "一次最多 500 条"})
	}
	byHash := map[string][]string{}
	hashes := make([][]byte, 0, len(links))
	for _, raw := range links {
		token := tokenFromLink(raw)
		if len(token) < minTokenLen {
			continue
		}
		sum := sha256.Sum256([]byte(token))
		key := string(sum[:])
		if _, seen := byHash[key]; !seen {
			hashes = append(hashes, sum[:])
		}
		byHash[key] = append(byHash[key], raw)
	}
	found, err := s.repo.ResellerTokenOwners(ctx, owner, hashes)
	if err != nil {
		return nil, subErr(err)
	}
	out := make(map[string]uuid.UUID, len(found))
	for h, id := range found {
		for _, raw := range byHash[h] {
			out[raw] = id
		}
	}
	return out, nil
}

// tokenFromLink 从订阅链接（https://域名/前缀/令牌[.yaml][?…]）或裸令牌里取出令牌。
func tokenFromLink(raw string) string {
	s := strings.TrimSpace(raw)
	if u, err := url.Parse(s); err == nil && u.Scheme != "" {
		s = u.Path
	}
	// 不带协议头的链接 url.Parse 不剥查询串与片段，这里手动切掉
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimRight(s, "/")
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		s = s[i+1:]
	}
	return TrimTokenExt(s)
}

// ResellerRotate 换 owner 名下一份分销订阅的链接（旧链接立即失效，发卡网里已卖出的旧链接一起失效），返回新链接。
// 生效中与待激活的才能换；过期的先续费。
func (s *Service) ResellerRotate(ctx context.Context, id, owner uuid.UUID, actor Actor) (string, error) {
	if err := validateActor(actor); err != nil {
		return "", err
	}
	return s.rotateResellerLink(ctx, actor, "reseller", ActionResellerLinkRotated, func(ctx context.Context) (model.Subscription, error) {
		return s.lockReseller(ctx, id, owner)
	})
}

// rotateResellerLink 在一个事务里经 lock 锁住一份分销订阅（含礼品卡的那份），换掉链接、写审计，返回分销专用域名上的新链接。
// 生效中与待激活的才能换（过期的回 ErrRotateWhileExpired）。
func (s *Service) rotateResellerLink(ctx context.Context, actor Actor, source, action string, lock func(context.Context) (model.Subscription, error)) (string, error) {
	d, err := s.needDelivery()
	if err != nil {
		return "", err
	}
	prefix, err := s.pathPrefix(ctx, d)
	if err != nil {
		return "", err
	}
	base, ok, err := s.resellerBase(ctx, d)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrResellerDomainMissing
	}
	var token string
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		sub, err := lock(ctx)
		if err != nil {
			return err
		}
		if StateAt(sub.Status, sub.CurrentPeriodEnd, sub.RenewalClosedAt, sub.ActivationPending, s.clock()) != StateLive {
			return ErrRotateWhileExpired
		}
		if err := s.rotateLocked(ctx, sub, actor, source); err != nil {
			return err
		}
		if err := s.writeAudit(ctx, action, sub.ID, map[string]any{"old_revoked": true}); err != nil {
			return err
		}
		cred, ok, err := s.repo.ActiveCredential(ctx, sub.ID)
		if err != nil {
			return subErr(err)
		}
		if !ok {
			return errs.Wrap(errs.Internal, errors.New("subscription: 换链接后没有有效凭据"))
		}
		plain, err := s.sealer.Open(cred.TokenEncrypted, CredentialAAD(sub.ID))
		if err != nil {
			return errs.Wrap(errs.Internal, err)
		}
		token = string(plain)
		return nil
	})
	if err != nil {
		return "", err
	}
	return linkURL(base, prefix, token), nil
}

// ResellerUnlinked 取 owner 名下还没挂靠账号的分销订阅（不含已停用的），最多 limit 份；only 非空只在其中找。
func (s *Service) ResellerUnlinked(ctx context.Context, owner uuid.UUID, only []uuid.UUID, limit int) ([]uuid.UUID, error) {
	ids, err := s.repo.ResellerUnlinked(ctx, owner, only, limit)
	return ids, subErr(err)
}

// ResellerLinkAccount 给 owner 名下一份还没挂靠的分销订阅挂上账号；已挂过或不是他的回 false（调用方据此不再用这个账号）。
func (s *Service) ResellerLinkAccount(ctx context.Context, owner, subID, accountID uuid.UUID) (bool, error) {
	ok, err := s.repo.LinkResellerAccount(ctx, owner, subID, accountID)
	return ok, subErr(err)
}
