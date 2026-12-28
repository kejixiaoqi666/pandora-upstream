package service

// 分销礼品卡的那份订阅（00231，功能来源 PR #228，xiaobai 12-13 定）。
//
//   - 本店管理码兑换时开的是普通分销订阅（不标 gift_card），兑换页经 GiftCardView 给回原链接。
//   - 旧密码卡（12-19 xiaobai 定下线）兑换时标过 gift_card：分销商原有的订阅入口（续、销毁、换链接、暂停、恢复、到期关闭、
//     列表、用量、挂靠账号）照旧把它们当作不存在（lockReseller 与 repo 的 reseller 查询都排除 gift_card），只能在后台终止。

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// GiftCardView 是客户看自己那份：套餐、状态、到期、本期流量与当前链接（分销专用域名上的）。
type GiftCardView struct {
	PlanID   uuid.UUID
	PlanName string
	// State 同分销列表：pending（还没开始计时）、live、expired、ended
	State        string
	PeriodEnd    time.Time
	Permanent    bool
	TrafficLimit *int64
	TrafficUsed  int64
	Link         string
}

// GiftCardView 读本店管理码兑换出的那份分销订阅（不是礼品卡标记的），始终返回平台分销专用组的链接。
func (s *Service) GiftCardView(ctx context.Context, id, owner uuid.UUID) (GiftCardView, error) {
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
	r, ok, err := s.repo.GiftCardRow(ctx, id, owner, now)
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
		PlanID: r.PlanID, PlanName: plans[r.PlanID].Name, State: resellerState(r, now), PeriodEnd: r.PeriodEnd, Permanent: r.Permanent,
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
