package service

import (
	"context"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// PurgeInfo 是「彻底删除」前给后台看的预览：账号现状、各类数据会清掉或保留多少、挡着的原因。
// 持有挡着彻底删除（Q4，用户 11-30 定；协调线程 12-01 补后两项），Blockers 里写明先去哪处理：
//   - ActiveSubscriptions：他自己生效中的订阅份数（先终止）；
//   - Balance：余额，可用加上待付订单冻结的 HeldBalance（彻底删除会取消待付单，冻结的钱随之回到余额；先取消、调成 0）；
//   - ResellerSubscriptions：他作为分销商卖出、还在生效的分销订阅（不替他终止客户的订阅）；
//   - PaidNodeGrants：还有效的付费节点授权（删掉不退钱，先在节点授权里处理）。
type PurgeInfo struct {
	Email                 string
	Status                string
	Counts                map[string]int64
	ActiveSubscriptions   int
	Balance               decimal.Decimal
	HeldBalance           decimal.Decimal
	ResellerSubscriptions int
	PaidNodeGrants        int
	Blockers              []string
}

// PurgeResult 是彻底删除的结果：清掉的各类条数。
type PurgeResult struct {
	ShortID string
	Counts  map[string]int64
}

// PurgedBefore 是再次注册的账号上标出的一条「该邮箱曾被彻底删除」。
type PurgedBefore struct {
	PurgedUserID uuid.UUID
	PurgedAt     string
	Reason       string
}

// purgedEmailHMAC 是邮箱的不可逆指纹（规整后的 HMAC）：彻底删除时记下，同邮箱再注册时对照。
// 前缀与 targetHash、auditEmailHMAC 都不同，三者互相不能碰撞出同一个值。
func (s *Service) purgedEmailHMAC(email string) []byte {
	return s.keys.HMAC(crypto.InfoHMACIdentity, []byte("purged-email:"+normalizeEmail(email)))
}

// PurgePreview 彻底删除前的预览，不改任何数据。
func (s *Service) PurgePreview(ctx context.Context, userID uuid.UUID) (PurgeInfo, error) {
	p, err := principal(ctx)
	if err != nil {
		return PurgeInfo{}, err
	}
	u, ok, err := s.repo.UserByID(ctx, userID)
	if err != nil {
		return PurgeInfo{}, err
	}
	if !ok {
		return PurgeInfo{}, errs.New(errs.NotFound)
	}
	counts, err := s.repo.PurgeCounts(ctx, userID)
	if err != nil {
		return PurgeInfo{}, err
	}
	info := PurgeInfo{Email: u.Email, Status: u.Status, Counts: counts, Blockers: []string{}}
	h, err := s.purgeHoldings(ctx, userID)
	if err != nil {
		return PurgeInfo{}, err
	}
	info.ActiveSubscriptions, info.Balance, info.HeldBalance = h.live, h.balance, h.held
	info.ResellerSubscriptions, info.PaidNodeGrants = h.ResellerSubscriptions, h.PaidNodeGrants
	info.Blockers = append(info.Blockers, h.blockers()...)
	if userID == p.UserID {
		info.Blockers = append(info.Blockers, "不能删除自己的账号")
	}
	staff, err := s.isStaff(ctx, userID)
	if err != nil {
		return PurgeInfo{}, err
	}
	if staff {
		info.Blockers = append(info.Blockers, "管理员账号不能删除，先在命令行取消管理员")
	}
	return info, nil
}

// PurgeUser 彻底删除用户：先按「注销」处理（取消待付单、停订阅、作废佣金、吊销会话、匿名化），
// 再物理清掉他名下的非账务数据（工单、流量、日志、凭据、通知、防御记录等），订单、账本、佣金、提现、礼品卡兑换、推荐关系、审计保留（去标识）。
// 记一条不可逆的邮箱指纹（同邮箱日后再注册时标出来）。不可撤销，整笔一个事务；确认只在界面上做（预览将删条数 + 红按钮），
// 原因选填（用户 2026-11-10 定，之前要抄邮箱、写 5 字原因）。
// 已经注销的账号也能再来一遍清除（那时邮箱已是占位值，不记指纹）。
func (s *Service) PurgeUser(ctx context.Context, userID uuid.UUID, reason string) (PurgeResult, error) {
	self, err := s.actingUser(ctx)
	if err != nil {
		return PurgeResult{}, err
	}
	r, ok := optionalReason(reason)
	if !ok {
		return PurgeResult{}, errReasonTooLong()
	}
	if userID == self {
		return PurgeResult{}, errs.Newf(errs.Conflict, "不能删除自己的账号")
	}

	var result PurgeResult
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		u, ok, err := s.repo.LockUser(ctx, userID)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		wasDeleted := u.Status == StatusDeleted
		origEmail := u.Email
		// 锁住用户行之后再数：生效订阅与余额有任一项就拒（与预览同一句话），不替管理员作废订阅或吞掉余额
		if err := s.refuseHoldings(ctx, userID); err != nil {
			return err
		}

		if !wasDeleted {
			// 注销（同一个事务里加入）：管理员、已批准未打款的提现等拒绝都在这里报。取消完待付单、停订阅之前再核一遍持有：
			// 取消会等在途的付款结算提交（先锁订单），结算抢先开出的订阅、放回的冻结此刻才看得到；放到注销之后订阅已被停掉，
			// 核对恒过（PR #79 审查阻塞 2）
			if _, err := s.deleteUser(ctx, userID, strings.TrimSuffix("彻底删除："+r, "："), s.refuseHoldings); err != nil {
				return err
			}
		}

		counts, err := s.repo.PurgeUserData(ctx, userID)
		if err != nil {
			return err
		}
		// 设备特征是 identity 自己的表（团伙识别用，00128），不经库函数，同一事务里删
		probes, err := s.repo.DeleteUserDeviceProbes(ctx, userID)
		if err != nil {
			return err
		}
		counts["device_probes"] = probes
		if !wasDeleted {
			if err := s.repo.InsertPurgedIdentity(ctx, s.purgedEmailHMAC(origEmail), userID, r); err != nil {
				return err
			}
		}

		data := map[string]any{"reason": r, "short_id": DeletedShortID(userID), "fingerprint_recorded": !wasDeleted}
		for k, v := range counts {
			data["purged_"+k] = v
		}
		if err := s.writeAudit(ctx, auditsvc.Event{
			Action:       ActionPurged,
			ResourceType: ResourceUser,
			ResourceID:   &userID,
			Data:         data,
		}); err != nil {
			return err
		}
		result = PurgeResult{ShortID: DeletedShortID(userID), Counts: counts}
		return nil
	})
	if err != nil {
		return PurgeResult{}, err
	}
	return result, nil
}

// markReregistered 新账号建好后调用（同一事务）：邮箱指纹与某条彻底删除记录对得上，就标成「再次注册」并写一条审计。
func (s *Service) markReregistered(ctx context.Context, userID uuid.UUID, email string) error {
	n, err := s.repo.MarkReregistered(ctx, s.purgedEmailHMAC(email), userID, s.now())
	if err != nil || n == 0 {
		return err
	}
	return s.writeAudit(ctx, auditsvc.Event{
		Action:       ActionReregistered,
		ResourceType: ResourceUser,
		ResourceID:   &userID,
		Data:         map[string]any{"matched_purges": n},
	})
}

// PurgedHistory 列出这个账号标出的「该邮箱曾被彻底删除」记录（后台用户详情显示）。
func (s *Service) PurgedHistory(ctx context.Context, userID uuid.UUID) ([]PurgedBefore, error) {
	rows, err := s.repo.PurgedBefore(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]PurgedBefore, 0, len(rows))
	for _, r := range rows {
		out = append(out, PurgedBefore{PurgedUserID: r.PurgedUserID, PurgedAt: r.PurgedAt.UTC().Format("2006-01-02T15:04:05Z"), Reason: r.Reason})
	}
	return out, nil
}

// holdings 是挡着彻底删除的各项持有。
type holdings struct {
	PurgeHoldings
	live          int
	balance, held decimal.Decimal
}

// purgeHoldings 读这个用户此刻的持有：自己生效中的订阅、余额（可用加冻结）与其中冻结的部分（经后台用户详情用的同两个端口），
// 以及分销订阅与付费节点授权（OpsSubscriptions.PurgeHoldings）。
func (s *Service) purgeHoldings(ctx context.Context, userID uuid.UUID) (holdings, error) {
	subs, err := s.needSubs()
	if err != nil {
		return holdings{}, err
	}
	wallets, err := s.needWallets()
	if err != nil {
		return holdings{}, err
	}
	var h holdings
	m, err := subs.AdminSubs(ctx, []uuid.UUID{userID})
	if err != nil {
		return holdings{}, err
	}
	for _, sub := range m[userID].Subscriptions {
		if sub.Live {
			h.live++
		}
	}
	if h.PurgeHoldings, err = subs.PurgeHoldings(ctx, userID); err != nil {
		return holdings{}, err
	}
	bal, err := wallets.UserBalances(ctx, []uuid.UUID{userID})
	if err != nil {
		return holdings{}, err
	}
	hold, err := wallets.HeldBalances(ctx, []uuid.UUID{userID})
	if err != nil {
		return holdings{}, err
	}
	h.held = hold[userID]
	h.balance = bal[userID].Add(h.held)
	return h, nil
}

// refuseHoldings 在有任何持有时回 409，文案与预览的 Blockers 相同。
func (s *Service) refuseHoldings(ctx context.Context, userID uuid.UUID) error {
	h, err := s.purgeHoldings(ctx, userID)
	if err != nil {
		return err
	}
	if b := h.blockers(); len(b) > 0 {
		return errs.Newf(errs.Conflict, strings.Join(b, "；"))
	}
	return nil
}

// blockers 是持有挡着彻底删除的原因，写明该去哪处理。
func (h holdings) blockers() []string {
	var out []string
	if h.live > 0 {
		out = append(out, "还有 "+strconv.Itoa(h.live)+" 份生效中的订阅，先在用户详情的订阅里终止")
	}
	if h.ResellerSubscriptions > 0 {
		out = append(out, "他作为分销商卖出的 "+strconv.Itoa(h.ResellerSubscriptions)+" 份订阅还在生效，等它们到期或终止后再删")
	}
	if h.PaidNodeGrants > 0 {
		out = append(out, "还有 "+strconv.Itoa(h.PaidNodeGrants)+" 条付费买的节点授权有效，先在用户详情的节点授权里处理")
	}
	switch {
	case h.held.IsPositive():
		out = append(out, "余额还有 "+h.balance.StringFixed(2)+" 元（其中 "+h.held.StringFixed(2)+" 元冻结在待付订单里），先取消这些订单，再在用户详情里把余额调整为 0")
	case !h.balance.IsZero():
		out = append(out, "余额还有 "+h.balance.StringFixed(2)+" 元，先在用户详情里把余额调整为 0")
	}
	return out
}
