package service

// 服务器下的机器（实例）：同一个服务器可以有多台真实机器用同一份配置同时接入，后台看清有几台、各自状态，并能单台吊销。
// 接入与会话怎么区分机器见 enroll.go（join 令牌）与 session.go（按实例登记）；库表见迁移 00116。

import (
	"context"
	"errors"
	"maps"
	"net/netip"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

const identityRevokeReasonInstance = "后台吊销单台机器"

// InstanceView 是后台机器列表的一行。
type InstanceView struct {
	ID       uuid.UUID
	RemoteIP string
	// RemoteViaCDN 为真表示 RemoteIP 是 CDN 边缘（经 WebSocket 接入时记下的），不是机器的地址
	RemoteViaCDN bool
	Hostname     string
	OS           string
	Arch         string
	Version      string
	// Main 为真是主实例（存量服务器与重新接入的那台，id 等于服务器 id）
	Main bool
	// Online：最近心跳在 NodeStaleAfter 之内
	Online          bool
	LastHeartbeatAt *time.Time
	// Transport 是这台机器在途会话走的通道（TransportGRPC 等）；没有在途会话为空
	Transport string
	// ConfiguredTransports 是这台在线机器自报已配置的通道；旧节点或离线为空。
	ConfiguredTransports []string
	// IdentityStatus 是这台机器最近一份身份的状态：active、revoked、superseded；从没接入成功为空
	IdentityStatus string
	IdentityExpiry *time.Time
	CreatedAt      time.Time
	// Nodes 是这台机器自己报的节点状态汇总（server_instance_nodes）；旧版只有服务器合并的那份
	Nodes InstanceNodeSummary
	// Capabilities 是这台机器在途会话协商到的可选能力（capabilities.go）；没有在途会话为空，不猜
	Capabilities []CapabilityView
	// OutboundGroups 是这台机器最近一拍心跳报的出站组成员健康（只在内存）；没有在途会话或没用组为空
	OutboundGroups []NodeGroupMember
	// Upgrade 是这台机器现在能不能在线升级（与服务器同一口径，逐台判；后台机器列表的「升级」按钮看它）
	Upgrade fleetsvc.ServerUpgradeOption
	// LastUpgrade 是这台机器最近一次在线升级任务（server_instance_upgrades 按机器建）；没升过为 nil
	LastUpgrade *fleetsvc.ServerUpgradeJob
}

// InstanceNodeSummary 是一台机器上节点的汇总：运行状态按这台机器最近一拍心跳，配置按这台机器的回执。
type InstanceNodeSummary struct {
	// Expected 是面板此刻要这台服务器跑的节点数（下发文档里的节点 + 生成失败被跳过的）
	Expected int
	Running  int
	Degraded int
	Down     int
	// ConfigCurrent：回执的已应用摘要等于面板期望摘要的节点数
	ConfigCurrent int
	// ConfigLagging：期望的节点里没跟上的（没回执过、摘要不同、面板生成失败）
	ConfigLagging int
	// ConfigFailed：这台机器报过装不上的节点数（旧配置仍在服务）
	ConfigFailed int
}

// ServerInstances 列出这台服务器下的机器（最早接入的在前）。服务器不存在回 NotFound。
func (s *Service) ServerInstances(ctx context.Context, serverID uuid.UUID) ([]InstanceView, error) {
	srv, found, err := s.repo.ServerByID(ctx, serverID, false)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errs.New(errs.NotFound)
	}
	rows, err := s.repo.ListInstances(ctx, serverID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	var transports map[uuid.UUID]SessionTransportFacts
	if s.sessions != nil {
		transports = s.sessions.TransportFacts(serverID)
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	sums, err := s.instanceNodeSummaries(ctx, serverID, ids)
	if err != nil {
		return nil, err
	}
	opts, jobs, err := s.fleet.InstanceUpgradeViews(ctx, upgradeServerOf(srv), ids)
	if err != nil {
		return nil, err
	}
	out := make([]InstanceView, len(rows))
	for i, r := range rows {
		v := InstanceView{
			ID: r.ID, Main: r.ID == serverID, LastHeartbeatAt: r.LastHeartbeatAt, RemoteViaCDN: r.RemoteViaProxy,
			IdentityExpiry: r.IdentityExpiry, CreatedAt: r.CreatedAt, Transport: transports[r.ID].Current,
			ConfiguredTransports: append([]string{}, transports[r.ID].Configured...),
			Nodes:                sums[r.ID],
			Upgrade:              opts[r.ID],
		}
		if j, ok := jobs[r.ID]; ok {
			v.LastUpgrade = &j
		}
		if f, ok := transports[r.ID]; ok {
			v.Capabilities = capabilitiesOf(f)
			v.OutboundGroups = f.OutboundGroups
		}
		if r.RemoteIP != nil {
			// inet 列读出来可能带 /32 之类的掩码，只留地址
			if p, err := netip.ParsePrefix(*r.RemoteIP); err == nil {
				v.RemoteIP = p.Addr().String()
			} else {
				v.RemoteIP = *r.RemoteIP
			}
		}
		if r.Hostname != nil {
			v.Hostname = *r.Hostname
		}
		if r.OSName != nil {
			v.OS = *r.OSName
		}
		if r.Architecture != nil {
			v.Arch = *r.Architecture
		}
		if r.AgentVersion != nil {
			v.Version = *r.AgentVersion
		}
		if r.IdentityStatus != nil {
			v.IdentityStatus = *r.IdentityStatus
		}
		v.Online = r.LastHeartbeatAt != nil && now.Sub(*r.LastHeartbeatAt) <= NodeStaleAfter && v.IdentityStatus == identityActive
		out[i] = v
	}
	return out, nil
}

// RevokeInstance 吊销这台服务器下某一台机器的有效与待生效身份，提交后只断这一台的流；同服务器的其他机器不受影响。
// 这台机器没有有效身份回 409；实例不属于这台服务器回 NotFound。
func (s *Service) RevokeInstance(ctx context.Context, serverID, instanceID uuid.UUID) error {
	return s.tx.Do(ctx, func(ctx context.Context) error {
		st, err := s.repo.LockServerForIdentity(ctx, serverID)
		if err != nil {
			return err
		}
		if st == nil {
			return errs.New(errs.NotFound)
		}
		switch err := s.revokeInstanceLocked(ctx, serverID, instanceID, nil); {
		case errors.Is(err, errInstanceNotOnServer):
			return errs.New(errs.NotFound)
		case errors.Is(err, errInstanceNoIdentity):
			return errs.Newf(errs.Conflict, "这台机器没有有效的接入身份")
		default:
			return err
		}
	})
}

var (
	errInstanceNotOnServer = errors.New("instance not on server")
	errInstanceNoIdentity  = errors.New("instance has no active identity")
)

// revokeInstanceLocked 吊销一台机器的有效与待生效身份并写审计 server.instance.revoke，提交后只断这一台的流。
// 调用方已在事务里锁住服务器行；extra 并进审计数据（换机时带上是哪次换机）。
// 实例不属于这台服务器回 errInstanceNotOnServer，没有可吊销的身份回 errInstanceNoIdentity，由调用方翻成对外错误。
func (s *Service) revokeInstanceLocked(ctx context.Context, serverID, instanceID uuid.UUID, extra map[string]any) error {
	owner, err := s.repo.InstanceServerID(ctx, instanceID)
	if err != nil {
		return err
	}
	if owner == nil || *owner != serverID {
		return errInstanceNotOnServer
	}
	revoked, err := s.repo.RevokeInstanceIdentities(ctx, instanceID, identityRevokeReasonInstance, s.identityNow())
	if err != nil {
		return err
	}
	if len(revoked) == 0 {
		return errInstanceNoIdentity
	}
	s.serverChanged(ctx, realtime.OpUpdate, serverID)
	tx.AfterCommit(ctx, "node:tombstone:"+instanceID.String(), func(context.Context) {
		s.tombstoneInstance(serverID, instanceID, TombstoneIdentityRevoked)
	})
	data := map[string]any{
		"instance_id":  instanceID.String(),
		"identity_ids": identityIDStrings(revoked),
	}
	maps.Copy(data, extra)
	return s.audit.Write(ctx, auditsvc.Event{
		Action:       "server.instance.revoke",
		ResourceType: "server",
		ResourceID:   &serverID,
		Data:         data,
	})
}
