package service

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// rotateReason 是换链接时写在旧凭据上的吊销原因。
const rotateReason = "rotated"

// MyRotate 是用户端换链接：给生效中的本人订阅做，旧链接立即失效、节点身份一起换，返回新链接。
// 续费窗口已关、只靠独立节点授权服务的也能换（第 97 项；升级前关窗时链接已被吊销的，靠这个拿回链接）。
// 过期还能续费的回 ErrRotateWhileExpired（续费后原链接自动恢复）；关窗不在服务的回 ErrRotateWhileEnded。
func (s *Service) MyRotate(ctx context.Context, subID uuid.UUID) (string, error) {
	p, err := principal(ctx)
	if err != nil {
		return "", err
	}
	d, err := s.needDelivery()
	if err != nil {
		return "", err
	}
	prefix, err := s.pathPrefix(ctx, d)
	if err != nil {
		return "", err
	}
	if guard, err := s.importGuardOf(ctx, d); err != nil {
		return "", err
	} else if guard.Guarded() {
		// 导入限时开着时不能自助换链接（后台替换不受影响，安全事件用）
		return "", ErrRotateImportGuard
	}
	var token string
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		sub, err := s.lockOwned(ctx, subID, &p.UserID)
		if err != nil {
			return err
		}
		// 窗口已关的在不在服务由 rotateLocked 统一判（不在服务回 ErrRotateWhileEnded）
		if StateAt(sub.Status, sub.CurrentPeriodEnd, sub.RenewalClosedAt, sub.ActivationPending, s.clock()) == StateRevivable {
			return ErrRotateWhileExpired
		}
		if err := s.rotateLocked(ctx, sub, actorFrom(p), "user"); err != nil {
			return err
		}
		if err := s.writeAudit(ctx, ActionLinkRotated, sub.ID, map[string]any{
			"old_revoked":           true,
			"node_password_rotated": true,
		}); err != nil {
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
	base, err := s.linkBase(ctx, d, p.UserID)
	if err != nil {
		return "", err
	}
	return linkURL(base, prefix, token), nil
}

// AdminRotate 是后台替用户换链接；reason 选填，去首尾空白后最多 200 字，不含 NUL。返回里没有令牌与链接。
// 生效中、过期还能续费的照常换；续费窗口已关的，只有此刻还靠独立节点服务（rotateLocked 统一判，与名单同一个判断）才换
// （升级前关窗时链接已被吊销的靠这个恢复，RUNBOOK 第 21 章），不在服务的（后台终止过、授权已解绑等）回 ErrRotateWhileEnded：
// 新签的有效凭据会让这份在节点续费改放时又算「能用」（bindingUsable 看有效凭据）。
func (s *Service) AdminRotate(ctx context.Context, subID uuid.UUID, reason string) (AdminRotateResult, error) {
	p, err := adminPrincipal(ctx)
	if err != nil {
		return AdminRotateResult{}, err
	}
	reason, err = cleanText(reason, 0, 200, "reason", "原因最多 200 个字")
	if err != nil {
		return AdminRotateResult{}, err
	}
	// 邮箱在同一事务里读：提交后再读，读失败时链接已经换了、后台却报失败，管理员重试就会再换一次
	var email string
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		sub, err := s.lockForAdmin(ctx, subID)
		if err != nil {
			return err
		}
		emails, err := s.users.Emails(ctx, []uuid.UUID{sub.UserID})
		if err != nil {
			return err
		}
		email = emails[sub.UserID]
		if err := s.rotateLocked(ctx, sub, actorFrom(p), "admin"); err != nil {
			return err
		}
		if err := s.writeAudit(ctx, ActionLinkRotatedByAdmin, sub.ID, map[string]any{
			"reason":                reason,
			"user_id":               sub.UserID.String(),
			"old_revoked":           true,
			"node_password_rotated": true,
		}); err != nil {
			return err
		}
		// 后台换的要告诉用户：旧链接已失效，App 里要重新添加（用户端自己换的不通知）。
		// 分销订阅不通知：通知带站点名、发到分销商邮箱，链接是他转卖出去的，他在分销中心看得到
		if s.linkNotifier == nil || sub.Reseller {
			return nil
		}
		label := ""
		if sub.Label != nil {
			label = *sub.Label
		}
		return s.linkNotifier.LinkRotatedByAdmin(ctx, LinkRotatedNotice{
			UserID: sub.UserID, SubscriptionID: sub.ID, PlanID: sub.PlanID, Label: label, RotatedAt: s.clock(),
		})
	})
	if err != nil {
		return AdminRotateResult{}, err
	}
	return AdminRotateResult{SubscriptionID: subID, UserEmail: email}, nil
}

// AdminReveal 是后台查看某份订阅当前有效的完整链接（二次开发加的受控例外）：
// 只读不改凭据；原因选填（最多 200 字，没填记「后台复制订阅链接」），一律写审计（链接本身不进审计）；没有有效凭据（已吊销）回 ErrNotFound。
func (s *Service) AdminReveal(ctx context.Context, subID uuid.UUID, reason string) (AdminRevealResult, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return AdminRevealResult{}, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "后台复制订阅链接"
	} else {
		var err error
		if reason, err = cleanText(reason, 1, 200, "reason", "原因最多 200 个字"); err != nil {
			return AdminRevealResult{}, err
		}
	}
	d, err := s.needDelivery()
	if err != nil {
		return AdminRevealResult{}, err
	}
	prefix, err := s.pathPrefix(ctx, d)
	if err != nil {
		return AdminRevealResult{}, err
	}
	guard, err := s.importGuardOf(ctx, d)
	if err != nil {
		return AdminRevealResult{}, err
	}
	var out AdminRevealResult
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		sub, err := s.lockForAdmin(ctx, subID)
		if err != nil {
			return err
		}
		emails, err := s.users.Emails(ctx, []uuid.UUID{sub.UserID})
		if err != nil {
			return err
		}
		cred, ok, err := s.repo.ActiveCredential(ctx, sub.ID)
		if err != nil {
			return subErr(err)
		}
		if !ok {
			return ErrNotFound
		}
		plain, err := s.sealer.Open(cred.TokenEncrypted, CredentialAAD(sub.ID))
		if err != nil {
			return errs.Wrap(errs.Internal, err)
		}
		base, err := s.linkBase(ctx, d, sub.UserID)
		if err != nil {
			return err
		}
		// 导入限时开着时顺带开导入窗口：后台复制给用户的链接要能导入
		openUntil, err := s.openImportLocked(ctx, guard, sub.ID)
		if err != nil {
			return err
		}
		data := map[string]any{
			"reason":  reason,
			"user_id": sub.UserID.String(),
		}
		if openUntil != nil {
			data["import_minutes"] = guard.Minutes
		}
		if err := s.writeAudit(ctx, ActionLinkRevealedByAdmin, sub.ID, data); err != nil {
			return err
		}
		out = AdminRevealResult{SubscriptionID: sub.ID, UserEmail: emails[sub.UserID], URL: linkURL(base, prefix, string(plain)), ImportOpenUntil: openUntil}
		return nil
	})
	if err != nil {
		return AdminRevealResult{}, err
	}
	return out, nil
}

// rotateProxyChunk 是一条 SQL 里最多换几份订阅（IN 展开成参数，PG 一条语句至多 65535 个）。
const rotateProxyChunk = 1000

// SubscriptionOwner 是一份订阅与它的账号。
type SubscriptionOwner struct {
	ID     uuid.UUID
	UserID uuid.UUID
}

// SubscriptionsByNodeUIDs 按节点用户号读订阅与账号，不看状态与资格（名单已经算过资格，这里只做映射，
// 不再判一次：两次判之间资格变了会把已在名单上、凭据已泄露的那份漏掉）。认宽限的 grace_node_uid。按 id 升序、去重。
func (s *Service) SubscriptionsByNodeUIDs(ctx context.Context, uids []int64) ([]SubscriptionOwner, error) {
	var out []SubscriptionOwner
	for start := 0; start < len(uids); start += rotateProxyChunk {
		rows, err := s.repo.SubscriptionsByNodeUIDs(ctx, uids[start:min(start+rotateProxyChunk, len(uids))])
		if err != nil {
			return nil, subErr(err)
		}
		for _, r := range rows {
			out = append(out, SubscriptionOwner{ID: r.ID, UserID: r.UserID})
		}
	}
	slices.SortFunc(out, func(a, b SubscriptionOwner) int { return bytes.Compare(a.ID[:], b.ID[:]) })
	// 宽限期里同一份有两个号，可能分在不同块里各查到一次
	return slices.Compact(out), nil
}

// ExposedSubscriptions 是可能出现在这些节点名单上的订阅，不看状态、到期与流量（节点机泄露名单时一起换，
// 免得过期、流量用完的那份续上后旧值复活）：套餐绑的池含这些节点的（planIDs 由 node 按池算好）、管理员的、
// 在这些节点上有过独立授权的。按 id 升序。
func (s *Service) ExposedSubscriptions(ctx context.Context, planIDs, nodeIDs []uuid.UUID) ([]SubscriptionOwner, error) {
	admins, err := s.adminIDs(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.repo.ExposedSubscriptions(ctx, planIDs, admins, nodeIDs)
	if err != nil {
		return nil, subErr(err)
	}
	out := make([]SubscriptionOwner, 0, len(rows))
	for _, r := range rows {
		out = append(out, SubscriptionOwner{ID: r.ID, UserID: r.UserID})
	}
	return out, nil
}

// RotateProxyUUIDs 给这批订阅各换一个新的节点身份（proxy_uuid），订阅令牌与链接不动，也不写用户可见的换链接记录
// （审计由调用方写）。提交后一次推名单纪元：节点名单换成新值；客户端重新拉一次订阅拿到新值（拉取只给新值）。
// grace 为 0 时旧值在节点上随即连不上；大于 0 时旧值在 excluded 以外的服务器上再放行 grace 这么久（ProxyGrace），
// excluded 里的服务器随即不认。不论哪种，这些订阅此前没结束的宽限都随之结束。
// 节点泄露了名单时用（node 的 RotateServerProxyIdentities）。返回实际换了几份（不存在的跳过）。
func (s *Service) RotateProxyUUIDs(ctx context.Context, ids []uuid.UUID, grace time.Duration, excluded []uuid.UUID) (int, error) {
	// 整批按 id 升序再分块，块与块之间的加锁顺序也与 lockOwned 一致
	ids = slices.Clone(ids)
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	ids = slices.Compact(ids)
	var rotated []uuid.UUID
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		now := s.clock()
		var until *time.Time
		if grace > 0 {
			t := now.Add(grace)
			until = &t
		}
		rotated = rotated[:0]
		for start := 0; start < len(ids); start += rotateProxyChunk {
			got, err := s.repo.RotateProxyUUIDs(ctx, ids[start:min(start+rotateProxyChunk, len(ids))], now, until, excluded)
			if err != nil {
				return subErr(err)
			}
			rotated = append(rotated, got...)
		}
		s.notifyRosterBatch(ctx, rotated)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(rotated), nil
}

// rotateLocked 在调用方事务里换掉一份（已锁住的）订阅的链接：吊销有效凭据（立即失效，不留宽限）、签发新凭据、
// 换 proxy_uuid、写 link_rotated 事件，并登记提交后的名单通知。
func (s *Service) rotateLocked(ctx context.Context, sub model.Subscription, actor Actor, source string) error {
	now := s.clock()
	// 凡是签出凭据的入口都过这一关：续费窗口已关的，只有此刻还靠独立节点服务（grantOnlyServing，与名单同一个判断）才签。
	// 不在服务的（后台终止过、授权已解绑等）签出新凭据会让它在节点续费改放时又算「能用」（bindingUsable）
	if StateAt(sub.Status, sub.CurrentPeriodEnd, sub.RenewalClosedAt, sub.ActivationPending, now) == StateEnded {
		serves, err := s.grantOnlyServing(ctx, sub.UserID, []uuid.UUID{sub.ID}, now)
		if err != nil {
			return err
		}
		if !serves[sub.ID] {
			return ErrRotateWhileEnded
		}
	}
	// 节点身份（proxy_uuid）会一起换，宽限期内旧链接仍能把新的节点身份交给泄露方，故 grace 传 nil、立即失效。
	revoked, err := s.repo.RevokeActiveCredentials(ctx, sub.ID, rotateReason, now, nil)
	if err != nil {
		return subErr(err)
	}
	for _, credID := range revoked {
		s.rtChanged(ctx, tableCredentials, realtime.OpUpdate, credID, sub.UserID)
	}
	if err := s.issueCredential(ctx, sub); err != nil {
		return err
	}
	id, err := s.repo.RotateProxyUUID(ctx, sub.ID)
	if err != nil {
		return subErr(err)
	}
	if id == uuid.Nil {
		return ErrNotFound
	}
	s.rtChanged(ctx, tableSubscriptions, realtime.OpUpdate, sub.ID, sub.UserID)
	from := sub.Status
	if err := s.writeEvent(ctx, sub.ID, EventLinkRotated, &from, sub.Status, actor, nil, map[string]any{"source": source}); err != nil {
		return err
	}
	s.notifyRoster(ctx, sub.ID)
	return nil
}
