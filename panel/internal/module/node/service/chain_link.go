package service

// 入口链式组的内部链路开通：入口节点到每个落地各有一条 SS2022 链路。
// 链路在落地所在服务器上是一个普通的 shadowsocks 节点（不进任何池、不发给用户，后台节点列表里藏起来），
// 监听端口从 chainLinkPortStart 起自动取；落地节点端不用升级，认证用的服务账号由名单注入（roster.go）：
// 账号 UUID 由链路节点 id 派生、不存库，uid 取 -1（用量侧把 uid ≤ 0 当不合规，只留档不扣量，落地不扣）。

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

const (
	// chainLinkPortStart 是链路端口的起点（用户定：从 211 起，自动加）
	chainLinkPortStart = 211
	// chainLinkCipher 是链路用的 SS2022 方法
	chainLinkCipher = "2022-blake3-aes-256-gcm"
	// chainLinkUID 是链路服务账号在名单里的 uid：非正数，用量侧只留档不扣量
	chainLinkUID = -1
)

// chainLinkUserUUID 派生链路节点上的服务账号 UUID（v8 形状）。
func chainLinkUserUUID(d PSKDeriver, linkNodeID uuid.UUID) (uuid.UUID, error) {
	if d == nil {
		return uuid.Nil, errSS2022KeysMissing
	}
	var out uuid.UUID
	copy(out[:], d.Derive(crypto.InfoChainLinkUser+"\x00"+string(linkNodeID[:]), 16))
	out[6] = out[6]&0x0f | 0x80
	out[8] = out[8]&0x3f | 0x80
	return out, nil
}

// chainLinkRoster 是链路节点的名单：只有一个服务账号。
func chainLinkRoster(d PSKDeriver, linkNodeID uuid.UUID) (poolRoster, error) {
	id, err := chainLinkUserUUID(d, linkNodeID)
	if err != nil {
		return poolRoster{}, err
	}
	users := []RosterUser{{UID: chainLinkUID, UUID: id}}
	return poolRoster{users: users, version: rosterVersion(users)}, nil
}

// pickChainLinkPort 取 chainLinkPortStart 起第一个不在 used 里的端口。
func pickChainLinkPort(used []int) (int, error) {
	for p := chainLinkPortStart; p <= 65535; p++ {
		if !slices.Contains(used, p) {
			return p, nil
		}
	}
	return 0, inventoryConflict("落地服务器上没有空闲的链路端口")
}

// chainLinkHost 是入口连落地链路用的地址：配了动态域名（家宽 IP 会变，记录里的 IP 可能已过期）就用域名，其次公网 IPv4，再其次公网 IPv6。
func chainLinkHost(srv model.Server) string {
	for _, v := range []*string{srv.DDNSHost, srv.PublicIPv4, srv.PublicIPv6} {
		if v != nil && *v != "" {
			return *v
		}
	}
	return ""
}

// releaseChainLinksOfLanding 在落地节点退役或删除时撤掉以它为落地的成员的链路节点：成员留在组里，
// 只是链路置空（入口配置不再带它），换落地或重新加成员再开通。
func (s *Service) releaseChainLinksOfLanding(ctx context.Context, landingID uuid.UUID) error {
	members, err := s.repo.ChainLinkedMembersByLanding(ctx, landingID)
	if err != nil {
		return err
	}
	return s.releaseChainLinks(ctx, members)
}

// releaseChainLinksOfServer 在删服务器前撤掉落地在这台服务器上的成员的链路（链路节点本身也在这台上）。
func (s *Service) releaseChainLinksOfServer(ctx context.Context, serverID uuid.UUID) error {
	members, err := s.repo.ChainLinkedMembersByServer(ctx, serverID)
	if err != nil {
		return err
	}
	return s.releaseChainLinks(ctx, members)
}

func (s *Service) releaseChainLinks(ctx context.Context, members []model.ChainMember) error {
	for _, m := range members {
		if err := s.repo.SetChainMemberLink(ctx, m.ID, nil, nil); err != nil {
			return err
		}
		if err := s.dropChainLink(ctx, *m.LinkNodeID); err != nil {
			return err
		}
	}
	if len(members) > 0 {
		s.MarkLinesChanged(ctx)
	}
	return nil
}

// checkChainLinkable 在写成员之前先挡掉开不了链路的组与落地（不占成员编号）。
func checkChainLinkable(g model.ChainGroup, landing model.Node) error {
	if g.LinkProtocol != model.ChainLinkSS2022 {
		return inventoryConflict("这个链路协议暂未开通，目前只能用 SS2022")
	}
	if landing.ServerID == nil {
		return inventoryInvalid("landing_node_id", "落地节点要先绑定服务器，才能开通到它的链路")
	}
	return nil
}

// provisionChainLink 给刚加进组的成员开通到落地的链路：在落地服务器上建一个内部 SS2022 节点并上线，
// 回写成员的 link_node_id / link_port。落地没绑服务器、服务器没公网地址、没接入都会 409，整笔回滚。
func (s *Service) provisionChainLink(ctx context.Context, g model.ChainGroup, m model.ChainMember, landing model.Node) error {
	if err := checkChainLinkable(g, landing); err != nil {
		return err
	}
	srv, err := s.lockServerForNodes(ctx, *landing.ServerID)
	if err != nil {
		return err
	}
	host := chainLinkHost(srv)
	if host == "" {
		return inventoryConflict("落地节点所在的服务器没有公网地址（IP 或动态域名），先在服务器页补上")
	}
	used, err := s.repo.ServerPortsInUse(ctx, srv.ID)
	if err != nil {
		return err
	}
	port, err := pickChainLinkPort(used)
	if err != nil {
		return err
	}
	cfg, _ := json.Marshal(map[string]any{"cipher": chainLinkCipher})
	created, err := s.createNode(ctx, NodeInput{
		Name:           fmt.Sprintf("链路-%s-%d", g.ID.String()[:8], m.Code),
		ServerID:       &srv.ID,
		NodeType:       "shadowsocks",
		ServerHost:     host,
		ServerPort:     port,
		ProtocolConfig: cfg,
	}, map[string]any{"chain_link": true, "chain_group_id": g.ID.String(), "chain_code": m.Code})
	if err != nil {
		return err
	}
	if _, err := s.ActivateNode(ctx, created.ID, created.RowVersion); err != nil {
		return err
	}
	return s.repo.SetChainMemberLink(ctx, m.ID, &created.ID, &port)
}

// dropChainLink 撤掉成员的链路节点：退役并软删（端口随之释放）。节点已不在则什么都不做。
func (s *Service) dropChainLink(ctx context.Context, linkNodeID uuid.UUID) error {
	n, found, err := s.repo.NodeByID(ctx, linkNodeID, true)
	if err != nil || !found {
		return err
	}
	version := n.RowVersion
	if n.ServingStatus != NodeRetired {
		if !CanNodeTransition(n.ServingStatus, NodeRetired) {
			return inventoryConflict("链路节点处于「" + statusLabel(nodeStatusLabels, n.ServingStatus) + "」，不能撤")
		}
		ok, err := s.repo.SetNodeServing(ctx, linkNodeID, n.ServingStatus, version, NodeRetired)
		if err != nil {
			return err
		}
		if !ok {
			return nodeVersionConflict(version)
		}
		version++
	}
	ok, err := s.repo.SoftDeleteNode(ctx, linkNodeID, version)
	if err != nil {
		return err
	}
	if !ok {
		return nodeVersionConflict(version)
	}
	s.nodeChanged(ctx, realtime.OpUpdate, linkNodeID)
	if err := s.nodeAudit(ctx, "node.chain_link_drop", linkNodeID, map[string]any{"serving_status_before": n.ServingStatus}); err != nil {
		return err
	}
	s.MarkUsersChanged(ctx)
	s.MarkConfigChanged(ctx)
	return nil
}
