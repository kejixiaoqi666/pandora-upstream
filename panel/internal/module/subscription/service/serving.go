package service

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ServingSubscription 是一份订阅侧可服务的订阅：生效中（status=active 且未到期），流量没耗尽（本期窗口里
// 没有任何一行限量流量配额用满，剩余含本期送的量；一次性套餐流量用完后订阅仍 active，但不进名单，直到期末；
// 与扣量同一口径，窗口见 repo.TrafficQuotaGrace）。
// 账号状态、套餐绑池、池的用户组限定不在这里判（属主分别是 identity、catalog、node）。
type ServingSubscription struct {
	ID     uuid.UUID
	UserID uuid.UUID
	// PlanID 是这一份的套餐：节点按套餐取线路（catalog.PlanPools）
	PlanID        uuid.UUID
	PlanVersionID uuid.UUID
	// NodeUID 是节点协议里的整数用户号
	NodeUID int64
	// ProxyUUID 是协议层的用户标识
	ProxyUUID uuid.UUID
	// Grace 非空时这一份还有旧凭据在宽限期内（按服务器换代理身份时留的），名单把它当另一个用户号并进来
	Grace *ProxyGrace
	// DeviceLimit 是管理员在这一份上的设备数覆盖：nil = 沿用套餐版本，0 = 不限
	DeviceLimit *int
	// ThrottleOverride 是后台设的限速覆盖（kbps）：nil = 沿用套餐版本，0 = 不限速（overrides.go）
	ThrottleOverride *int
	PeriodEnd        time.Time
	// Admin 为真表示订阅主人是管理员：节点名单把他放进每个池，不看套餐与池的用户组（admin_nodes.go）；
	// 流量用尽也不移出名单
	Admin bool
	// GrantOnly 为真表示订阅本身已过期，只因绑着有效的独立节点授权才在这里：名单只把它并进授权节点，不进任何池；
	// 流量按冻住的最后一期判，用完就不在这里（repo 的 trafficQuotaSubCond）
	GrantOnly bool
}

// ProxyGrace 是一份订阅在宽限期内的旧凭据：用自己的用户号，限速、设备数与连接数同主凭据；不发给 Excluded 里的服务器。
type ProxyGrace struct {
	NodeUID   int64
	ProxyUUID uuid.UUID
	Excluded  []uuid.UUID
}

// ServingSubscriptions 一次取全部订阅侧可服务的订阅，按 NodeUID 升序，永不为 nil；一条 SQL，外加一次管理员名单。节点名单（node 模块）用。
func (s *Service) ServingSubscriptions(ctx context.Context) ([]ServingSubscription, error) {
	admins, err := s.adminIDs(ctx)
	if err != nil {
		return nil, err
	}
	isAdmin := make(map[uuid.UUID]bool, len(admins))
	for _, id := range admins {
		isAdmin[id] = true
	}
	rows, err := s.repo.ServingSubscriptions(ctx, s.clock(), admins)
	if err != nil {
		return nil, subErr(err)
	}
	out := make([]ServingSubscription, len(rows))
	for i, r := range rows {
		out[i] = ServingSubscription{
			Admin:            isAdmin[r.UserID],
			ID:               r.ID,
			UserID:           r.UserID,
			PlanID:           r.PlanID,
			PlanVersionID:    r.PlanVersionID,
			NodeUID:          r.NodeUID,
			ProxyUUID:        r.ProxyUUID,
			DeviceLimit:      r.DeviceLimit,
			ThrottleOverride: r.ThrottleKbpsOverride,
			PeriodEnd:        r.PeriodEnd,
			GrantOnly:        r.GrantOnly,
		}
		if r.GraceNodeUID != nil && r.GraceProxyUUID != nil {
			g := &ProxyGrace{NodeUID: *r.GraceNodeUID, ProxyUUID: *r.GraceProxyUUID}
			for _, id := range strings.Split(r.GraceExcluded, ",") {
				if sid, err := uuid.Parse(id); err == nil {
					g.Excluded = append(g.Excluded, sid)
				}
			}
			out[i].Grace = g
		}
		if r.GrantOnly {
			out[i].Admin = false
		}
	}
	return out, nil
}
