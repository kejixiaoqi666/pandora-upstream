package service

// 分销挂靠账号要的几条：客户自己看挂靠的那一份（只读）、分销中心详情里的拉取记录、分销订阅到期满 30 天自动关闭。

import (
	"context"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/repo"
)

const (
	// ActionResellerExpiredClosed 是分销订阅到期满 30 天没续、系统自动关闭（随后注销挂靠账号）。
	ActionResellerExpiredClosed = "subscription.reseller_expired_closed"
	// RevokedResellerExpired 是到期自动关闭时吊销凭据的原因。
	RevokedResellerExpired = "reseller_account_expired"
	// resellerFetchShow 是详情里列最近几次拉取。
	resellerFetchShow = 30
)

// LinkedSubscription 找挂靠账号 accountID 挂着的那一份分销订阅（客户在「我的订阅」里只读看）；没有回 ok=false。
// 分销商的备注不给客户看。
func (s *Service) LinkedSubscription(ctx context.Context, accountID uuid.UUID) (ResellerItem, bool, error) {
	id, owner, ok, err := s.repo.LinkedOf(ctx, accountID)
	if err != nil || !ok {
		return ResellerItem{}, false, subErr(err)
	}
	page, err := s.ResellerSubscriptions(ctx, owner, ResellerFilter{Q: id.String(), Limit: 5})
	if err != nil {
		return ResellerItem{}, false, err
	}
	for _, it := range page.Items {
		if it.ID == id {
			it.Label = ""
			return it, true, nil
		}
	}
	return ResellerItem{}, false, nil
}

// MyLinkedSubscription 是当前登录账号挂靠的分销订阅（分销商替他开的那一份）；不是挂靠账号回 ok=false。
func (s *Service) MyLinkedSubscription(ctx context.Context) (ResellerItem, bool, error) {
	p, err := principal(ctx)
	if err != nil {
		return ResellerItem{}, false, err
	}
	return s.LinkedSubscription(ctx, p.UserID)
}

// ResellerAccountOf 取 owner 名下一份分销订阅挂着的账号；不是他的或还没挂回 ok=false。
func (s *Service) ResellerAccountOf(ctx context.Context, owner, subID uuid.UUID) (uuid.UUID, bool, error) {
	id, ok, err := s.repo.ResellerAccountOf(ctx, owner, subID)
	return id, ok, subErr(err)
}

// ResellerFetch 是详情里的一次拉取：IP 只给到网段（a.b.c.* / 前 4 组），UA 给客户端家族。
type ResellerFetch struct {
	At       time.Time
	IP       string
	UAFamily string
	OK       bool
}

// ResellerFetchDetail 是 owner 名下一份分销订阅最近的拉取，与 7 天内成功拉取的不同来源数（看有没有被多人共用）。
func (s *Service) ResellerFetchDetail(ctx context.Context, owner, subID uuid.UUID) ([]ResellerFetch, int, error) {
	rows, sources, err := s.repo.ResellerFetches(ctx, owner, subID, resellerFetchShow, s.clock().Add(-7*24*time.Hour))
	if err != nil {
		return nil, 0, subErr(err)
	}
	out := make([]ResellerFetch, 0, len(rows))
	for _, r := range rows {
		out = append(out, ResellerFetch{At: r.FetchedAt, IP: maskIP(s.openFetchLogField(r.IPEnc)), UAFamily: r.UAFamily, OK: r.Result == "ok"})
	}
	return out, sources, nil
}

// maskIP 把 IP 截到网段：v4 留前三段，v6 留前四组；解不开回空串。
func maskIP(raw string) string {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		return ""
	}
	if v4 := ip.To4(); v4 != nil {
		parts := strings.Split(v4.String(), ".")
		return strings.Join(parts[:3], ".") + ".*"
	}
	parts := strings.Split(ip.String(), ":")
	if len(parts) > 4 {
		parts = parts[:4]
	}
	return strings.Join(parts, ":") + ":*"
}

// ResellerExpiredRow 见 repo。
type ResellerExpiredRow = repo.ResellerExpiredRow

// ResellerExpiredAccounts 取到期早于 before、挂靠账号还没注销的分销订阅，最多 limit 份；after 非空时接着它往后取。
func (s *Service) ResellerExpiredAccounts(ctx context.Context, before time.Time, after *ResellerExpiredRow, limit int) ([]ResellerExpiredRow, error) {
	rows, err := s.repo.ResellerExpiredAccounts(ctx, before, after, limit)
	return rows, subErr(err)
}

// ResellerCloseExpired 以系统身份关闭 owner 名下一份到期没续的分销订阅：截止、关续费窗口、吊销链接，写审计。
// 已经关过的（销毁过）、刚被续上的不再动，回 nil。调用方随后注销挂靠账号（先确认 ResellerExpiredAccounts 仍列着它）。
func (s *Service) ResellerCloseExpired(ctx context.Context, id, owner uuid.UUID) (closed bool, err error) {
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.lockReseller(ctx, id, owner)
		if err != nil {
			return err
		}
		if m.Permanent || m.ActivationPending {
			return nil
		}
		if m.RenewalClosedAt != nil && m.Status == StatusExpired {
			closed = true
			return nil
		}
		if StateAt(m.Status, m.CurrentPeriodEnd, m.RenewalClosedAt, m.ActivationPending, s.clock()) == StateLive {
			return nil // 刚被续上了
		}
		_, revoked, unbound, err := s.terminateLocked(ctx, m, Actor{Kind: ActorSystem}, RevokedResellerExpired)
		if err != nil {
			return err
		}
		closed = true
		return s.writeAudit(ctx, ActionResellerExpiredClosed, m.ID, map[string]any{
			"user_id":             m.UserID.String(),
			"period_end":          m.CurrentPeriodEnd,
			"revoked_credentials": revoked,
			"unbound_node_grants": unbound,
		})
	})
	return closed, err
}
