package service

// 按服务器换代理身份：节点机被入侵、名单（各订阅的 proxy_uuid）可能已泄露时，给此刻在这些服务器名单上的订阅
// 统一换新的 proxy_uuid。订阅链接不动；新值随名单纪元下发到所有节点，旧值随即连不上，客户端重新拉一次订阅即可。

import (
	"context"
	"slices"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// ProxyRotator 按名单用户号找订阅、换一批订阅的节点身份，由 subscription service 实现。
type ProxyRotator interface {
	SubscriptionsByNodeUIDs(ctx context.Context, uids []int64) ([]subsvc.SubscriptionOwner, error)
	RotateProxyUUIDs(ctx context.Context, ids []uuid.UUID) (int, error)
}

var _ ProxyRotator = (*subsvc.Service)(nil)

// UseProxyRotator 只在启动装配时调用（不并发安全）。
func (s *Service) UseProxyRotator(r ProxyRotator) { s.proxyRotator = r }

// maxProxyRotationServers 是一次最多选几台服务器（一次事故涉及的机器，不是全量操作）。
const maxProxyRotationServers = 20

// ProxyRotation 是按服务器换代理身份的结果（预览时是将要换的）。
type ProxyRotation struct {
	// Nodes 是这些服务器上此刻该跑、有名单的节点数（链路节点不算）
	Nodes int
	// Subscriptions、Users 是名单上的订阅份数与它们的账号数
	Subscriptions int
	Users         int
	// Rotated 是实际换了的订阅份数；预览时为 0
	Rotated int
}

// RotateServerProxyIdentities 给此刻在这些服务器任一节点名单上的订阅换代理身份（名单与下发给节点的是同一份，Rosters）。
// dryRun 只统计不改。服务器须都存在；一次 1–maxProxyRotationServers 台。
// 名单只看此刻：已过期、流量用尽、被设备限制移出名单的订阅不在里面，它们以后重新进名单时用的还是旧值。
func (s *Service) RotateServerProxyIdentities(ctx context.Context, serverIDs []uuid.UUID, dryRun bool) (ProxyRotation, error) {
	ids := slices.Clone(serverIDs)
	slices.SortFunc(ids, compareUUID)
	ids = slices.Compact(ids)
	if len(ids) == 0 || len(ids) > maxProxyRotationServers {
		return ProxyRotation{}, errs.Invalid(map[string]string{"server_ids": "一次选 1–20 台服务器"})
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
	var out ProxyRotation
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
	// 只按这一份名单里的用户号回查，不再判一次资格：两次判之间资格变了（流量刚用完）会把已在名单上、
	// 凭据已经泄露的那份漏掉，等它重新进名单时旧值又能用
	owners, err := s.proxyRotator.SubscriptionsByNodeUIDs(ctx, uids)
	if err != nil {
		return ProxyRotation{}, err
	}
	subIDs := make([]uuid.UUID, 0, len(owners))
	users := make(map[uuid.UUID]bool)
	for _, o := range owners {
		subIDs = append(subIDs, o.ID)
		users[o.UserID] = true
	}
	out.Subscriptions, out.Users = len(subIDs), len(users)
	if dryRun || len(subIDs) == 0 {
		return out, nil
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		n, err := s.proxyRotator.RotateProxyUUIDs(ctx, subIDs)
		if err != nil {
			return err
		}
		out.Rotated = n
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       "server.proxy_identities.rotate",
			ResourceType: "server",
			Data: map[string]any{
				"server_ids":    uuidStrings(ids),
				"nodes":         out.Nodes,
				"subscriptions": out.Subscriptions,
				"users":         out.Users,
				"rotated":       n,
			},
		})
	})
	if err != nil {
		return ProxyRotation{}, err
	}
	return out, nil
}
