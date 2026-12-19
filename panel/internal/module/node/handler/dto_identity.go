package handler

import (
	"time"

	"github.com/aegispanel/aegis/internal/module/node/service"
)

type bootstrapTokenRequest struct {
	TTLMinutes int `json:"ttl_minutes"` // 0 或省略 = 缺省 20 分钟
	// Join 为真是「加一台机器」：新机器作为这台服务器的新实例接入，不顶替已有机器；省略 = 重新接入
	Join bool `json:"join"`
}

type bootstrapTokenResponse struct {
	Token          string    `json:"token"`
	ExpiresAt      time.Time `json:"expires_at"`
	InstallCommand string    `json:"install_command"`
}

// proxyRotationRequest 是按服务器换代理身份：dry_run 为真只统计将要换的，不改；
// grace_hours 缺省 0（旧凭据随即全部失效），1–72 是旧凭据在没选的服务器上再放行的小时数。
type proxyRotationRequest struct {
	ServerIDs  []string `json:"server_ids"`
	DryRun     bool     `json:"dry_run"`
	GraceHours int      `json:"grace_hours"`
}

type proxyRotationResponse struct {
	DryRun        bool `json:"dry_run"`
	GraceHours    int  `json:"grace_hours"`
	Nodes         int  `json:"nodes"`
	Subscriptions int  `json:"subscriptions"`
	Users         int  `json:"users"`
	OnRoster      int  `json:"on_roster"` // 其中此刻就在名单上的
	Rotated       int  `json:"rotated"`
}

type nodeIdentityResponse struct {
	Identity               *identityResponse `json:"identity"` // null = 从未接入
	BootstrapTokensPending int64             `json:"bootstrap_tokens_pending"`
}

type identityResponse struct {
	Serial            int64      `json:"serial"` // 这台服务器第几次签发
	Status            string     `json:"status"`
	SPIFFEID          string     `json:"spiffe_id"`
	FingerprintSHA256 string     `json:"fingerprint_sha256"`
	IssuedAt          time.Time  `json:"issued_at"`
	ExpiresAt         time.Time  `json:"expires_at"`
	RevokedAt         *time.Time `json:"revoked_at,omitempty"`
	RevokedReason     *string    `json:"revoked_reason,omitempty"`
}

type identityOKResponse struct {
	OK bool `json:"ok"`
}

func bootstrapTokenResponseFrom(r service.BootstrapTokenIssued) bootstrapTokenResponse {
	return bootstrapTokenResponse{
		Token:          r.Token,
		ExpiresAt:      r.ExpiresAt.UTC(),
		InstallCommand: r.InstallCommand,
	}
}

func nodeIdentityResponseFrom(v service.NodeIdentityView) nodeIdentityResponse {
	out := nodeIdentityResponse{
		BootstrapTokensPending: v.PendingTokens,
	}
	if v.Identity != nil {
		id := v.Identity
		revokedAt := id.RevokedAt
		if revokedAt != nil {
			t := revokedAt.UTC()
			revokedAt = &t
		}
		out.Identity = &identityResponse{
			Serial:            int64(id.Seq),
			Status:            id.Status,
			SPIFFEID:          id.SPIFFEID,
			FingerprintSHA256: id.FingerprintSHA256,
			IssuedAt:          id.IssuedAt.UTC(),
			ExpiresAt:         id.ExpiresAt.UTC(),
			RevokedAt:         revokedAt,
			RevokedReason:     id.RevokedReason,
		}
	}
	return out
}

// instanceResponse 是服务器详情里「机器」列表的一行。
type instanceResponse struct {
	ID       string `json:"id"`
	Main     bool   `json:"main"`
	RemoteIP string `json:"remote_ip"`
	// RemoteViaCDN：remote_ip 是 CDN 边缘（经 WebSocket 接入），不是机器的地址
	RemoteViaCDN    bool       `json:"remote_via_cdn"`
	Hostname        string     `json:"hostname"`
	OS              string     `json:"os"`
	Arch            string     `json:"arch"`
	Version         string     `json:"version"`
	Online          bool       `json:"online"`
	LastHeartbeatAt *time.Time `json:"last_heartbeat_at"`
	// Transport：这台机器在途会话走的通道 grpc / websocket / https；没有在途会话为空
	Transport string `json:"transport"`
	// ConfiguredTransports：在线机器自报已配置的通道；旧节点或离线为空
	ConfiguredTransports []string `json:"configured_transports"`
	// IdentityStatus：active、revoked、superseded；空 = 还没接入成功
	IdentityStatus string     `json:"identity_status"`
	IdentityExpiry *time.Time `json:"identity_expires_at"`
	CreatedAt      time.Time  `json:"created_at"`
	// Nodes：这台机器自己报的节点状态汇总（多机时与服务器合并的那份可能不同）
	Nodes instanceNodesResponse `json:"nodes"`
	// Capabilities：在途会话协商到的可选能力，不支持的带原因；没有在途会话为空数组
	Capabilities []capabilityResponse `json:"capabilities"`
	// OutboundGroups：这台机器最近一拍心跳报的出站组成员健康（只在内存）；离线或没用组为空数组
	OutboundGroups []outboundGroupMemberResponse `json:"outbound_groups"`
	// Upgrade：这台机器现在能不能在线升级（与服务器的 upgrade 同形）
	Upgrade serverUpgradeOptionResponse `json:"upgrade"`
	// LastUpgrade：这台机器最近一次在线升级任务；没升过为 null
	LastUpgrade *serverLastUpgradeResponse `json:"last_upgrade"`
}

// outboundGroupMemberResponse 是某节点某出站组里一个成员的状态；up=false 表示节点连续检查失败、正跳过它。
type outboundGroupMemberResponse struct {
	NodeID string `json:"node_id"`
	Group  string `json:"group"`
	Member string `json:"member"`
	Up     bool   `json:"up"`
}

// capabilityResponse 是一台机器的一项可选能力；reason 只在不支持时非空（原因与影响，给管理员看）。
type capabilityResponse struct {
	Code      string `json:"code"`
	Label     string `json:"label"`
	Supported bool   `json:"supported"`
	Reason    string `json:"reason"`
}

// instanceNodesResponse 是一台机器上节点的汇总：expected 是面板要这台服务器跑的节点数。
type instanceNodesResponse struct {
	Expected      int `json:"expected"`
	Running       int `json:"running"`
	Degraded      int `json:"degraded"`
	Down          int `json:"down"`
	ConfigCurrent int `json:"config_current"`
	ConfigLagging int `json:"config_lagging"`
	ConfigFailed  int `json:"config_failed"`
}

type instancesResponse struct {
	Instances []instanceResponse `json:"instances"`
}

func instancesResponseFrom(in []service.InstanceView) instancesResponse {
	out := instancesResponse{Instances: make([]instanceResponse, len(in))}
	for i, v := range in {
		out.Instances[i] = instanceResponse{
			ID: v.ID.String(), Main: v.Main, RemoteIP: v.RemoteIP, RemoteViaCDN: v.RemoteViaCDN, Hostname: v.Hostname, OS: v.OS, Arch: v.Arch,
			Version: v.Version, Online: v.Online, LastHeartbeatAt: utcPtr(v.LastHeartbeatAt), Transport: v.Transport,
			ConfiguredTransports: append([]string{}, v.ConfiguredTransports...),
			IdentityStatus:       v.IdentityStatus, IdentityExpiry: utcPtr(v.IdentityExpiry), CreatedAt: v.CreatedAt.UTC(),
			Nodes: instanceNodesResponse{
				Expected: v.Nodes.Expected, Running: v.Nodes.Running, Degraded: v.Nodes.Degraded, Down: v.Nodes.Down,
				ConfigCurrent: v.Nodes.ConfigCurrent, ConfigLagging: v.Nodes.ConfigLagging, ConfigFailed: v.Nodes.ConfigFailed,
			},
			Upgrade: serverUpgradeOptionResponse{
				Available: v.Upgrade.Available, TargetVersion: optString(v.Upgrade.TargetVersion), Reason: optString(v.Upgrade.Reason),
			},
			Capabilities:   make([]capabilityResponse, len(v.Capabilities)),
			OutboundGroups: make([]outboundGroupMemberResponse, len(v.OutboundGroups)),
		}
		if p := v.Upgrade.Preflight; p != nil {
			out.Instances[i].Upgrade.Preflight = &preflightResponse{Process: p.Process, Backup: p.Backup, CheckedAt: p.CheckedAt}
		}
		if j := v.LastUpgrade; j != nil {
			out.Instances[i].LastUpgrade = &serverLastUpgradeResponse{Status: j.Status, TargetVersion: j.TargetVersion, ReasonCode: j.ReasonCode, UpdatedAt: j.UpdatedAt.UTC()}
		}
		for j, c := range v.Capabilities {
			out.Instances[i].Capabilities[j] = capabilityResponse{Code: c.Code, Label: c.Label, Supported: c.Supported, Reason: c.Reason}
		}
		for j, g := range v.OutboundGroups {
			out.Instances[i].OutboundGroups[j] = outboundGroupMemberResponse{NodeID: g.NodeID.String(), Group: g.Group, Member: g.Member, Up: g.Up}
		}
	}
	return out
}

// utcPtr 把可空时间转成 UTC（nil 原样）。
func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
