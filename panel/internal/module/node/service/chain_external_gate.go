package service

// 外部落地的能力门：入口节点所在服务器的全部在线机器都报了 chain_external_v1（节点端认 public_only，连外部落地只连公网）
// 才下发外部落地成员；vless / vmess / trojan 还要报 outbound_proto_v1（节点端有这几种出站）。下发（chain_config.go）、订阅（node_source.go）、后台加改成员（chain.go）用同一个判断
// chainExternalAllowed，不会出现订阅里有、入口节点却没有这条出站的线路。

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/repo"
)

// FeatureChainExternal：节点端出站认 settings.public_only（与 pdnd `panel/types.go` 同值）。
const FeatureChainExternal = "chain_external_v1"

// chainExternalUnsupportedMsg 是入口节点所在服务器不支持外部落地时给后台看的原因。
const chainExternalUnsupportedMsg = "入口节点的节点端版本不支持外部落地，先把这台服务器上所有在线机器升级"

// chainExternalAllowed 报告类型为 typ 的外部落地能不能经 serverID 上的入口节点下发、进订阅。服务器离线算不能。
func (s *Service) chainExternalAllowed(serverID uuid.UUID, typ string) bool {
	return s.featureSupported(serverID, FeatureChainExternal) &&
		(!chainExternalNeedsProto(typ) || s.featureSupported(serverID, FeatureOutboundProto))
}

// checkChainExternalGate 是后台加、改外部落地时的检查：入口所在服务器在线却不支持时拒绝。服务器离线或入口没绑服务器时
// 放行（上线后由下发与订阅的同一个判断把关，组上显示原因）。
func (s *Service) checkChainExternalGate(ctx context.Context, entryNodeID uuid.UUID, external *string) error {
	ext := parseChainExternal(external)
	if ext == nil {
		return nil
	}
	entry, found, err := s.repo.NodeByID(ctx, entryNodeID, false)
	if err != nil {
		return err
	}
	if !found || entry.ServerID == nil || !s.serverOnline(*entry.ServerID) {
		return nil
	}
	if !s.chainExternalAllowed(*entry.ServerID, ext.Type) {
		return chainExternalErr(chainExternalUnsupportedMsg)
	}
	return nil
}

// serverOnline 报告服务器当前有没有在线实例。
func (s *Service) serverOnline(serverID uuid.UUID) bool {
	return s.sessions != nil && len(s.sessions.TransportFacts(serverID)) > 0
}

// chainExternalSkipNote 是外部落地因入口节点端太旧没下发时给后台看的原因（下发与组列表同一句）。
func chainExternalSkipNote(codes []string) string {
	return fmt.Sprintf("外部落地（编号 %s）没下发：%s", strings.Join(codes, "、"), chainExternalUnsupportedMsg)
}

// fillChainExternalNotes 给有外部落地、入口服务器在线却不支持的组填原因（服务器离线时不填）。开了路由的组随后由
// fillChainRouteNotes 按真实下发结果覆盖，原因里同样含这一句。
func (s *Service) fillChainExternalNotes(ctx context.Context, groups []ChainGroup) error {
	var entries []uuid.UUID
	for _, g := range groups {
		if chainHasExternal(g) {
			entries = append(entries, g.EntryNodeID)
		}
	}
	if len(entries) == 0 || s.sessions == nil {
		return nil
	}
	servers, err := s.repo.EntryServerIDs(ctx, entries)
	if err != nil {
		return err
	}
	for i := range groups {
		g := &groups[i]
		sid, ok := servers[g.EntryNodeID]
		if !ok || !s.serverOnline(sid) {
			continue
		}
		var codes []string
		for _, m := range g.Members {
			if m.Enabled && m.External != nil && !s.chainExternalAllowed(sid, m.External.Type) {
				codes = append(codes, strconv.Itoa(m.Code))
			}
		}
		if len(codes) > 0 {
			g.RouteNote = chainExternalSkipNote(codes)
		}
	}
	return nil
}

// gateChainExternal 给订阅去掉入口服务器不支持的外部落地成员线路（与下发 applyChainSections 同一个判断）。
// 成员全被去掉的入口整行去掉，不退化成普通节点线路（入口节点本身只出成员线路）。不改入参里的链式组（行可能是共享缓存）。
func gateChainExternal(rows []repo.DeliveryNodeRow, allowed func(serverID uuid.UUID, typ string) bool) []repo.DeliveryNodeRow {
	out := rows[:0:0]
	for _, row := range rows {
		if row.Chain == nil || len(row.Chain.Members) == 0 {
			out = append(out, row)
			continue
		}
		members := make([]repo.DeliveryChainMember, 0, len(row.Chain.Members))
		for _, m := range row.Chain.Members {
			if m.ExternalType == "" || allowed(row.ServerID, m.ExternalType) {
				members = append(members, m)
			}
		}
		if len(members) == 0 {
			continue
		}
		if len(members) != len(row.Chain.Members) {
			chain := *row.Chain
			chain.Members = members
			row.Chain = &chain
		}
		out = append(out, row)
	}
	return out
}

func chainHasExternal(g ChainGroup) bool {
	for _, m := range g.Members {
		if m.Enabled && m.External != nil {
			return true
		}
	}
	return false
}
