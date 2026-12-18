package service

// 订阅的可下发线路（装配为 subscription 的 NodeSource）。结果按（套餐版本, 用户组；管理员单独一份）缓存几秒，见 delivery_cache.go。

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/protocol"
	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// DeliverableNodes 实现 subscription 的 NodeSource：这份订阅能拿的线路，协议配置已是内核字段名，已按新鲜度分层排好序。
//
// 订阅生效、账号 active 由拉取路径先判过，这里只管节点：套餐版本所属套餐绑的池里满足 repo.DeliverableNodeCond 的节点，
// 经 poolAdmits 按订阅主人的用户组过滤，再按 preferFresh 分层。
// 套餐线路只取决于 q.PlanVersionID、q.UserGroupID 与 q.Admin（SubscriptionID 不参与），按这三项缓存 deliveryCacheTTL
// （delivery_cache.go）；再把绑在这一份订阅上的独立节点授权排到它前面（独立节点排最前）（withGrantedNodes，按 q.SubscriptionID，不进缓存）。
// 没有授权时返回的切片与其中的 Config 被所有命中者共享，有授权时是新切片但 Config 仍共享：调用方只读不改。永不为 nil。
//
// q.Admin（订阅主人是管理员）拿全部池里满足 repo.DeliverableNodeCond 的节点，不看套餐绑池、池的用户组限定，
// 缓存键单独一个（adminDeliveryKey）：不带这个标记会把管理员的全节点列表缓存给同版本的普通用户。
func (s *Service) DeliverableNodes(ctx context.Context, q subsvc.NodeQuery) ([]render.Node, error) {
	if s.catalog == nil || s.versions == nil {
		return nil, errDeliveryPortMissing
	}
	if q.GrantOnly {
		// 订阅已过期，只给授权的独立节点（授权不进共享缓存）
		return s.withGrantedNodes(ctx, []render.Node{}, q.SubscriptionID)
	}
	if q.Admin {
		return s.lineCache.get(ctx, adminDeliveryKey, s.loadAdminDeliverableNodes)
	}
	versionID, groupID := q.PlanVersionID, q.UserGroupID
	base, err := s.lineCache.get(ctx, deliveryKey(versionID, groupID), func(ctx context.Context) ([]render.Node, error) {
		return s.loadDeliverableNodes(ctx, versionID, groupID)
	})
	if err != nil {
		return nil, err
	}
	return s.withGrantedNodes(ctx, base, q.SubscriptionID)
}

// withGrantedNodes 把绑在这一份订阅上的独立节点授权（node_grants.subscription_id）排在套餐线路之前并上（用户 2026-11-11 定：独立节点排最前）：
// 有效（未收回、未到期）且满足可下发条件的节点，不看池与池的用户组限定，已经在套餐线路里的不重复。
// 同一用户的别的几份订阅看不到它（用户 2026-11-11 定：节点绑一份订阅）。
// 授权是按订阅的，不能进共享缓存，所以每次拉取单读一次（没有授权时只多一条走索引的查询）。
// base 是共享缓存里的切片，只读：有要并的就新建切片返回，没有就原样返回。
func (s *Service) withGrantedNodes(ctx context.Context, base []render.Node, subscriptionID uuid.UUID) ([]render.Node, error) {
	if subscriptionID == uuid.Nil {
		return base, nil
	}
	ids, err := s.activeGrantNodeIDs(ctx, subscriptionID)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return base, nil
	}
	rows, err := s.repo.DeliveryNodesByIDs(ctx, ids, s.now().Add(-HeartbeatFreshWindow))
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].PoolGroupIDs = nil
	}
	granted, err := s.deliverableFromRowsLoc(ctx, rows, nil)
	if err != nil {
		return nil, err
	}
	type lineKey struct {
		name, host string
		port       int
	}
	// 授权的排最前；套餐线路里与授权同一条的不再重复
	out := make([]render.Node, 0, len(base)+len(granted))
	have := make(map[lineKey]bool, len(base)+len(granted))
	for _, n := range granted {
		k := lineKey{n.Name, n.Host, n.Port}
		if !have[k] {
			have[k] = true
			out = append(out, n)
		}
	}
	for _, n := range base {
		if k := (lineKey{n.Name, n.Host, n.Port}); !have[k] {
			have[k] = true
			out = append(out, n)
		}
	}
	return out, nil
}

// loadDeliverableNodes 现算一份线路，不经缓存。三次读：版本取套餐（catalog）、套餐绑池（catalog）、候选节点（一条 SQL）。永不为 nil。
func (s *Service) loadDeliverableNodes(ctx context.Context, planVersionID uuid.UUID, userGroupID *uuid.UUID) ([]render.Node, error) {
	verMap, err := s.versions.VersionsByIDs(ctx, []uuid.UUID{planVersionID})
	if err != nil {
		return nil, err
	}
	v, ok := verMap[planVersionID]
	if !ok {
		return []render.Node{}, nil
	}
	pp, err := s.catalog.PlanPools(ctx, []uuid.UUID{v.PlanID})
	if err != nil {
		return nil, err
	}
	pools := pp[v.PlanID]
	if len(pools) == 0 {
		return []render.Node{}, nil
	}
	return s.deliverableFromPools(ctx, pools, userGroupID, false)
}

// loadAdminDeliverableNodes 现算管理员的线路：全部池（含停用的池，节点是否可下发只看 DeliverableNodeCond，
// 与普通用户同一口径）的节点，池的用户组限定不适用。不经缓存。永不为 nil。
func (s *Service) loadAdminDeliverableNodes(ctx context.Context) ([]render.Node, error) {
	all, err := s.repo.ListPools(ctx)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return []render.Node{}, nil
	}
	pools := make([]uuid.UUID, len(all))
	for i, p := range all {
		pools[i] = p.ID
	}
	return s.deliverableFromPools(ctx, pools, nil, true)
}

// deliverableFromPools 取这些池里可下发的节点并翻成线路；ignorePoolGroups 为真时不按池的用户组限定过滤（管理员）。
func (s *Service) deliverableFromPools(ctx context.Context, pools []uuid.UUID, userGroupID *uuid.UUID, ignorePoolGroups bool) ([]render.Node, error) {
	rows, err := s.repo.DeliveryNodes(ctx, pools, s.now().Add(-HeartbeatFreshWindow))
	if err != nil {
		return nil, err
	}
	if ignorePoolGroups {
		for i := range rows {
			rows[i].PoolGroupIDs = nil
		}
	}
	return s.deliverableFromRowsLoc(ctx, rows, userGroupID)
}

// deliverableFromRowsLoc 把候选节点翻成线路：先按节点端能力去掉不能出的跳跃端口（gateHy2Hop）。只有候选节点里有人配了时段倍率才读站点时区；没配的节点不看时区（effectiveRate 直接回基础倍率）。
func (s *Service) deliverableFromRowsLoc(ctx context.Context, rows []repo.DeliveryNodeRow, userGroupID *uuid.UUID) ([]render.Node, error) {
	var loc *time.Location
	for _, row := range rows {
		if rateScheduleSet(row.RateSchedule) {
			var err error
			if loc, err = s.siteLoc(ctx); err != nil {
				return nil, err
			}
			break
		}
	}
	// 三协议的能力门：服务器不支持就不进订阅（节点端也不会下发，见 config_docs.go）
	rows = slices.DeleteFunc(rows, func(r repo.DeliveryNodeRow) bool {
		return !s.protoSupported(r.ServerID, r.NodeType, []byte(r.ProtocolConfig))
	})
	// 出站组、源 IP、监听 IP 的能力门：同样不进订阅（routing_send_through.go）
	rows, err := s.dropFeatureSkipped(ctx, rows)
	if err != nil {
		return nil, err
	}
	if err := gateHy2Hop(rows, s.hy2HopSupported); err != nil {
		return nil, err
	}
	if err := gateSSUoT(rows, s.ssUoTSupported); err != nil {
		return nil, err
	}
	markRealitySID(rows, s.realitySIDMarkSupported)
	// 外部落地的能力门：与下发同一个判断（chain_external_gate.go），入口节点端不支持时这条成员线路不进订阅
	rows = gateChainExternal(rows, s.chainExternalAllowed)
	return deliverableFromRows(rows, userGroupID, s.now(), loc, s.psk)
}

// deliverableFromRows 把候选节点按池的用户组限定过滤（poolAdmits），协议配置翻成内核字段名，再按 preferFresh 分层。
// shadowsocks 2022 节点的 Config 带 password（服务端身份密钥），中转经 relayRenderNode 浅拷贝沿用父节点那把。
// 每次调用都重新解析协议配置，结果与 rows 不共享引用。永不为 nil。
// 中转紧跟父节点、继承父节点的一切，只换名称地址端口与 SNI/Host。
func deliverableFromRows(rows []repo.DeliveryNodeRow, userGroupID *uuid.UUID, now time.Time, loc *time.Location, psk PSKDeriver) ([]render.Node, error) {
	cands := make([]deliveryCandidate, 0, len(rows))
	for _, row := range rows {
		if !poolAdmits(row.PoolGroupIDs, userGroupID) {
			continue
		}
		stored := map[string]any{}
		if row.ProtocolConfig != "" {
			if err := json.Unmarshal([]byte(row.ProtocolConfig), &stored); err != nil {
				return nil, fmt.Errorf("node: 节点 %s 的协议配置不是 JSON 对象: %w", row.ID, err)
			}
		}

		sched, err := decodeRateSchedule(row.RateSchedule)
		if err != nil {
			sched = nil
		}

		kernel := protocol.KernelConfig(row.NodeType, stored)
		if err := applySS2022ServerPSK(psk, row.ID, row.NodeType, kernel); err != nil {
			return nil, fmt.Errorf("node: 节点 %s: %w", row.ID, err)
		}
		applyFlessScope(row.ID, row.NodeType, kernel)
		if row.SelfCertFingerprint != "" && protocol.CertMode(row.NodeType, kernel) == protocol.CertModeSelf {
			kernel["cert_fingerprint"] = row.SelfCertFingerprint
		}
		var echConfigList []byte
		if len(row.ECHConfigList) > 0 && protocol.ECHCapable(row.NodeType, kernel) {
			echConfigList = row.ECHConfigList
		}

		parentNode := render.Node{
			Name: row.Name,
			Type: protocol.CanonicalType(row.NodeType),
			Host: row.Host,
			Port: row.Port,
			// Config 浅拷贝内核配置
			Config: kernel,
			// 倍率只作展示（客户端里的节点名后缀、用户端预览），取装载时刻的生效倍率，缓存几秒内不变，转 float64 不参与任何计费
			TrafficRate:    effectiveRate(row.TrafficRate, sched, now, loc).InexactFloat64(),
			ECHConfigList:  echConfigList,
			Tags:           row.Tags,
			CountryCode:    row.CountryCode,
			RealitySIDMark: row.RealitySIDMark,
		}

		// 入口链式组：入口节点只出成员线路，一个落地一条，凭据在渲染时按（用户、组、编号）派生；
		// Config 与父节点共享（只读），倍率 = 入口倍率 × 成员倍率（这里只作展示；计费在流量入账时按同一乘法，见 traffic_ingest.go）
		// 入口节点挂了启用的中转（如入口机 443 前有按 SNI 分流的四层转发）时，成员线路与普通节点同规矩：
		// 只出中转线时每个成员只走中转地址，否则入口自身地址一条、每条中转各一条。
		if row.Chain != nil && len(row.Chain.Members) > 0 {
			bases := chainEntryBases(parentNode, row.RelayOnly, row.Relays)
			for _, m := range row.Chain.Members {
				for _, b := range bases {
					n := b.node
					n.Name = m.Name
					if len(bases) > 1 && b.suffix != "" {
						n.Name = m.Name + " · " + b.suffix
					}
					n.CountryCode = m.CountryCode // 落地未标注时也不能继承入口国家。
					n.TrafficRate = parentNode.TrafficRate * m.Factor.InexactFloat64()
					n.ChainGroup = row.Chain.GroupID.String()
					n.ChainCode = m.Code
					cands = append(cands, deliveryCandidate{node: n, fresh: row.HeartbeatFresh, degraded: row.Degraded})
				}
			}
			continue
		}

		// 只出中转线：入口转发在别的面板做，节点自己的线（落地地址）不进订阅；没有启用的中转时照常出，免得节点整条消失
		if !row.RelayOnly || len(row.Relays) == 0 {
			cands = append(cands, deliveryCandidate{
				node:     parentNode,
				fresh:    row.HeartbeatFresh,
				degraded: row.Degraded,
			})
		}

		for _, rel := range row.Relays {
			cands = append(cands, deliveryCandidate{
				node:     relayRenderNode(parentNode, rel),
				fresh:    row.HeartbeatFresh,
				degraded: row.Degraded,
			})
		}
	}
	return preferFresh(cands), nil
}
