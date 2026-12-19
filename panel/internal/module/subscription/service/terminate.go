package service

import (
	"context"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

const (
	// ActionTerminatedByAdmin 是后台终止一份订阅的审计动作。
	ActionTerminatedByAdmin = "subscription.terminated_by_admin"
	// RevokedAdminTerminated 是后台终止订阅时吊销凭据的原因。
	RevokedAdminTerminated = "admin_terminated"
	// terminateReasonMsg 是终止原因不合格时给后台的提示。
	terminateReasonMsg = "原因最多 200 个字"
)

// ErrAlreadyTerminated 是这份订阅已经终止过（续费窗口已关、没有有效凭据、没有绑着的授权）后又来终止。
var ErrAlreadyTerminated = errs.Newf(errs.Conflict, "这份订阅已经终止过了")

// AdminTerminate 是后台终止一份订阅（用户账号不动）：生效中的改 expired（到期截到现在），续费窗口关上（之后只能新购），
// 吊销全部有效链接凭据，解绑绑在它上面的独立节点授权，提交后通知名单把它移出节点。记录与账本都留着，不退款。reason 选填，去首尾空白后最多 200 字，不含 NUL。
// 续费窗口已关的：还有有效凭据或绑着授权（自然关窗时绑着有效授权的不吊销链接，第 97 项，还在服务）照常终止、清掉它们；
// 都没有了（终止过，或关窗时已吊销、也没有授权）回 ErrAlreadyTerminated。已注销账号的订阅照 lockForAdmin 的口径拒绝。
func (s *Service) AdminTerminate(ctx context.Context, subID uuid.UUID, reason string) (AdminRotateResult, error) {
	p, err := adminPrincipal(ctx)
	if err != nil {
		return AdminRotateResult{}, err
	}
	reason, err = cleanText(reason, 0, 200, "reason", terminateReasonMsg)
	if err != nil {
		return AdminRotateResult{}, err
	}
	actor := actorFrom(p)
	var email string
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		sub, err := s.lockForAdmin(ctx, subID)
		if err != nil {
			return err
		}
		if sub.Status == StatusExpired && sub.RenewalClosedAt != nil {
			left, err := s.repo.HasTerminateLeftovers(ctx, sub.ID)
			if err != nil {
				return subErr(err)
			}
			if !left {
				return ErrAlreadyTerminated
			}
		}
		emails, err := s.users.Emails(ctx, []uuid.UUID{sub.UserID})
		if err != nil {
			return err
		}
		email = emails[sub.UserID]
		wasActive, revoked, unbound, err := s.terminateLocked(ctx, sub, actor, RevokedAdminTerminated)
		if err != nil {
			return err
		}
		return s.writeAudit(ctx, ActionTerminatedByAdmin, sub.ID, map[string]any{
			"reason":              reason,
			"user_id":             sub.UserID.String(),
			"was_active":          wasActive,
			"revoked_credentials": revoked,
			"unbound_node_grants": unbound,
		})
	})
	if err != nil {
		return AdminRotateResult{}, err
	}
	return AdminRotateResult{SubscriptionID: subID, UserEmail: email}, nil
}

// terminateLocked 停掉一份已锁住的订阅（后台终止与分销销毁共用）：生效中的改 expired（到期截到现在、清掉永久与待激活标记），
// 关续费窗口，吊销全部有效凭据（原因 cause），解绑绑在它上面的有效独立节点授权，写事件、推实时变更，提交后通知名单。
// 返回原来是否生效中、吊销了几条凭据、解绑了几条授权。审计由调用方写。
//
// 为什么要解绑授权：已过期、停用的订阅只要还绑着有效授权，就以 grant_only 留在名单里（repo/serving.go）。不解绑的话，
// 「终止」之后用户手里的旧配置照样能连授权节点。解绑不收回授权（不动 status 与到期时间）：没绑的授权不服务，
// 用户或管理员改绑到另一份订阅后照常用。
func (s *Service) terminateLocked(ctx context.Context, sub model.Subscription, actor Actor, cause string) (wasActive bool, revokedCreds, unboundGrants int, err error) {
	now := s.clock()
	wasActive = sub.Status == StatusActive
	if wasActive {
		// 待激活的一并清掉标记（库里 CHECK：待激活只许 active）
		cols := map[string]any{"activation_pending": false}
		if sub.CurrentPeriodEnd.After(now) && now.After(sub.CurrentPeriodStart) {
			cols["current_period_end"] = now
			cols["permanent"] = false
		}
		if err := s.transition(ctx, sub, StatusExpired, cols); err != nil {
			return false, 0, 0, err
		}
		from := StatusActive
		if err := s.writeEvent(ctx, sub.ID, EventExpired, &from, StatusExpired, actor, nil, map[string]any{
			"reason":       cause,
			"previous_end": sub.CurrentPeriodEnd,
		}); err != nil {
			return false, 0, 0, err
		}
	}

	closed, err := s.repo.CloseRenewalWindows(ctx, []uuid.UUID{sub.ID}, now)
	if err != nil {
		return false, 0, 0, subErr(err)
	}
	if len(closed) > 0 {
		from := StatusExpired
		if err := s.writeEvent(ctx, sub.ID, EventRenewalClosed, &from, StatusExpired, actor, nil, map[string]any{
			"reason": cause,
		}); err != nil {
			return false, 0, 0, err
		}
	}
	if wasActive || len(closed) > 0 {
		s.rtChanged(ctx, tableSubscriptions, realtime.OpUpdate, sub.ID, sub.UserID)
	}

	revoked, err := s.repo.RevokeCredentialsOnClose(ctx, []uuid.UUID{sub.ID}, now, cause)
	if err != nil {
		return false, 0, 0, subErr(err)
	}
	for _, c := range revoked {
		s.rtChanged(ctx, tableCredentials, realtime.OpUpdate, c.ID, c.UserID)
	}
	unbound, err := s.repo.UnbindNodeGrants(ctx, sub.ID, now)
	if err != nil {
		return false, 0, 0, subErr(err)
	}
	graces, err := s.repo.EndProxyGraces(ctx, []uuid.UUID{sub.ID}, now)
	if err != nil {
		return false, 0, 0, subErr(err)
	}
	if wasActive || unbound > 0 || graces > 0 {
		// 已过期、只因授权留在名单里的订阅（grant_only）原来不算生效中，解绑后同样要通知名单把它移出
		s.notifyRoster(ctx, sub.ID)
	}
	return wasActive, len(revoked), int(unbound), nil
}
