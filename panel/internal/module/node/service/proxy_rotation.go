package service

// 按服务器换代理身份：节点机被入侵、名单（各订阅的 proxy_uuid）可能已泄露时，给此刻在这些服务器名单上的订阅
// 统一换新的 proxy_uuid。订阅链接不动；新值随名单纪元下发到所有节点，客户端重新拉一次订阅即可。
// 旧值默认随即连不上；带宽限（graceHours > 0）时旧值只在所选服务器上随即失效，在其余服务器上再放行这么久，
// 免得没刷新订阅的客户端一下全断。

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// ProxyRotator 按名单用户号找订阅、换一批订阅的节点身份，由 subscription service 实现。
type ProxyRotator interface {
	ExposedSubscriptions(ctx context.Context, planIDs, nodeIDs []uuid.UUID) ([]subsvc.SubscriptionOwner, error)
	SubscriptionsByNodeUIDs(ctx context.Context, uids []int64) ([]subsvc.SubscriptionOwner, error)
	RotateProxyUUIDs(ctx context.Context, ids []uuid.UUID, grace time.Duration, excluded []uuid.UUID) (int, error)
}

var _ ProxyRotator = (*subsvc.Service)(nil)

// UseProxyRotator 只在启动装配时调用（不并发安全）。
func (s *Service) UseProxyRotator(r ProxyRotator) { s.proxyRotator = r }

const (
	// maxProxyRotationServers 是一次最多选几台服务器（一次事故涉及的机器，不是全量操作）。
	maxProxyRotationServers = 20
	// maxProxyRotationGraceHours 是旧凭据在其余服务器上最多再放行几小时。
	maxProxyRotationGraceHours = 72
)

// ProxyRotation 是按服务器换代理身份的结果（预览时是将要换的）。
type ProxyRotation struct {
	// Nodes 是这些服务器上此刻该跑、有名单的节点数（链路节点不算）
	Nodes int
	// Subscriptions、Users 是要换的订阅份数与它们的账号数；OnRoster 是其中此刻就在名单上的份数
	Subscriptions int
	Users         int
	OnRoster      int
	// Rotated 是实际换了的订阅份数；预览时为 0
	Rotated int
	// GraceHours 是旧凭据在其余服务器上的宽限小时数（0 = 全部随即失效）
	GraceHours int
}

// RotateServerProxyIdentities 给可能出现在这些服务器名单上的订阅换代理身份。dryRun 只统计不改。
// graceHours 为 0..maxProxyRotationGraceHours：大于 0 时旧凭据在这些服务器上随即失效，在其余服务器上再放行这么久。
// 服务器须都存在；一次 1–maxProxyRotationServers 台。选人是三部分的并集：
//   - 此刻的名单（与下发给节点的是同一份，Rosters）；
//   - 这些服务器上全部节点（含停用、已删除的）现在所属的池被哪些套餐绑定，这些套餐的全部订阅，不看状态、到期、流量与用户组；
//   - 管理员的订阅（进每个池）与在这些节点上有过独立授权的订阅（任何状态）。
//
// 后两部分是为了过期、流量用完、被设备限制移出名单的那份：它们被入侵时可能在名单上，续上后旧值不能复活
// （用户 12-12 定「一起换」）。名单没有历史记录、入侵时间也不知道，所以按现在的绑定算超集，不按时间段；
// 换掉不受影响的人只是要多拉一次订阅。池或套餐绑定在入侵之后改过的，按旧绑定能进名单的人不在这里。
func (s *Service) RotateServerProxyIdentities(ctx context.Context, serverIDs []uuid.UUID, dryRun bool, graceHours int) (ProxyRotation, error) {
	ids := slices.Clone(serverIDs)
	slices.SortFunc(ids, compareUUID)
	ids = slices.Compact(ids)
	if len(ids) == 0 || len(ids) > maxProxyRotationServers {
		return ProxyRotation{}, errs.Invalid(map[string]string{"server_ids": "一次选 1–20 台服务器"})
	}
	if graceHours < 0 || graceHours > maxProxyRotationGraceHours {
		return ProxyRotation{}, errs.Invalid(map[string]string{"grace_hours": "宽限期是 0–72 小时"})
	}
	if s.proxyRotator == nil {
		return ProxyRotation{}, errDeliveryPortMissing
	}
	rosters, err := s.Rosters(ctx, ids)
	if err != nil {
		return ProxyRotation{}, err
	}
	if len(rosters) != len(ids) {
		return ProxyRotation{}, errs.Newf(errs.NotFound, "有服务器不存在或已删除")
	}
	out := ProxyRotation{GraceHours: graceHours}
	seen := make(map[int64]bool)
	var uids []int64
	for _, list := range rosters {
		for _, r := range list {
			if len(r.Users) > 0 {
				out.Nodes++
			}
			for _, u := range r.Users {
				// uid ≤ 0 是链路服务账号（chain_link.go），不是订阅
				if u.UID > 0 && !seen[u.UID] {
					seen[u.UID] = true
					uids = append(uids, u.UID)
				}
			}
		}
	}
	// 名单只按用户号回查，不再判一次资格：两次判之间资格变了（流量刚用完）会把已在名单上的那份漏掉
	onRoster, err := s.proxyRotator.SubscriptionsByNodeUIDs(ctx, uids)
	if err != nil {
		return ProxyRotation{}, err
	}
	exposed, err := s.exposedSubscriptions(ctx, ids)
	if err != nil {
		return ProxyRotation{}, err
	}
	var subIDs []uuid.UUID
	picked := make(map[uuid.UUID]bool)
	users := make(map[uuid.UUID]bool)
	for _, o := range append(onRoster, exposed...) {
		if !picked[o.ID] {
			picked[o.ID] = true
			subIDs = append(subIDs, o.ID)
			users[o.UserID] = true
		}
	}
	out.Subscriptions, out.Users, out.OnRoster = len(subIDs), len(users), len(onRoster)
	if dryRun || len(subIDs) == 0 {
		return out, nil
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		n, err := s.proxyRotator.RotateProxyUUIDs(ctx, subIDs, time.Duration(graceHours)*time.Hour, ids)
		if err != nil {
			return err
		}
		out.Rotated = n
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       "server.proxy_identities.rotate",
			ResourceType: "server",
			Data: map[string]any{
				"server_ids":    uuidStrings(ids),
				"grace_hours":   graceHours,
				"nodes":         out.Nodes,
				"subscriptions": out.Subscriptions,
				"users":         out.Users,
				"on_roster":     out.OnRoster,
				"rotated":       n,
			},
		})
	})
	if err != nil {
		return ProxyRotation{}, err
	}
	return out, nil
}

// exposedSubscriptions 是不看状态、按现在的池与套餐绑定可能进这些服务器名单的订阅（见 RotateServerProxyIdentities）。
func (s *Service) exposedSubscriptions(ctx context.Context, serverIDs []uuid.UUID) ([]subsvc.SubscriptionOwner, error) {
	nodeIDs, err := s.repo.NodeIDsOnServers(ctx, serverIDs)
	if err != nil {
		return nil, err
	}
	byNode, err := s.repo.NodePoolIDs(ctx, nodeIDs)
	if err != nil {
		return nil, err
	}
	var pools []uuid.UUID
	for _, ps := range byNode {
		pools = append(pools, ps...)
	}
	usage, err := s.catalog.PoolUsage(ctx, dedupeUUIDs(pools))
	if err != nil {
		return nil, err
	}
	var plans []uuid.UUID
	for _, u := range usage {
		for _, b := range u.Bindings {
			plans = append(plans, b.PlanID)
		}
	}
	return s.proxyRotator.ExposedSubscriptions(ctx, dedupeUUIDs(plans), nodeIDs)
}
