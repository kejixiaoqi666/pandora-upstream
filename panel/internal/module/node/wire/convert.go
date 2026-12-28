package wire

// ControlService 的 proto 与 service 类型互转。节点发来的 id 解析不了的条目丢掉（流量上报除外，见 TrafficFromProto）；摘要一律转小写。

import (
	"iter"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"github.com/google/uuid"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/module/node/service"
	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
)

// reportIDPattern 是流量上报编号的合法形状（proto：1–64 个 [A-Za-z0-9._:-]）。
var reportIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

func parseID(s string) (uuid.UUID, bool) {
	id, err := uuid.Parse(strings.TrimSpace(s))
	return id, err == nil
}

func HelloFromProto(h *nodev1.Hello) service.Hello {
	out := service.Hello{
		AgentVersion:   h.GetAgentVersion(),
		BinarySHA256:   h.GetBinarySha256(),
		Features:       h.GetFeatures(),
		AppliedConfigs: map[uuid.UUID]string{},
		AppliedUsers:   map[uuid.UUID]string{},
	}
	if host := h.GetHost(); host != nil {
		out.Host = service.HostInfo{
			Hostname: host.GetHostname(), OS: host.GetOs(), Arch: host.GetArch(),
			CPUCores: host.GetCpuCores(), MemoryBytes: host.GetMemoryBytes(), DiskBytes: host.GetDiskBytes(),
		}
	}
	for _, a := range h.GetAppliedConfigs() {
		if id, ok := parseID(a.GetNodeId()); ok && a.GetContentSha256() != "" {
			out.AppliedConfigs[id] = strings.ToLower(a.GetContentSha256())
		}
	}
	for _, a := range h.GetAppliedUsers() {
		if id, ok := parseID(a.GetNodeId()); ok && a.GetVersion() != "" {
			out.AppliedUsers[id] = a.GetVersion()
		}
	}
	out.BuildSerial = h.GetBuildSerial()
	for _, sha := range h.GetRuleSetSha256() {
		out.RuleSetSHA256 = append(out.RuleSetSHA256, strings.ToLower(sha))
	}
	for _, t := range h.GetConfiguredTransports() {
		if name := transportName(t); name != "" && !slices.Contains(out.ConfiguredTransports, name) {
			out.ConfiguredTransports = append(out.ConfiguredTransports, name)
		}
	}
	if p := h.GetProcess(); p != nil {
		out.Process = &service.ProcessHealth{
			StartedUnix: p.GetStartedUnix(), UncleanExits24h: p.GetUncleanExits_24H(), LastExitUnix: p.GetLastExitUnix(),
			LastExitReason: p.GetLastExitReason(), LastExitDetail: p.GetLastExitDetail(),
		}
	}
	if lu := h.GetLastUpgrade(); lu != nil {
		if r, ok := UpgradeReportFromProto(lu); ok {
			out.LastUpgrade = &r
		}
	}
	return out
}

func runtimeStatusFromProto(s nodev1.RuntimeStatus) string {
	switch s {
	case nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING:
		return service.RuntimeRunning
	case nodev1.RuntimeStatus_RUNTIME_STATUS_DEGRADED:
		return service.RuntimeDegraded
	case nodev1.RuntimeStatus_RUNTIME_STATUS_DOWN:
		return service.RuntimeDown
	default:
		return ""
	}
}

func HeartbeatFromProto(hb *nodev1.Heartbeat) service.Heartbeat {
	var out service.Heartbeat
	if p := hb.GetUpgradePreflight(); p != nil && len(p.Process) <= 8 && len(p.Backup) <= 8 && len(p.PreviousSha256) <= 64 {
		out.Preflight = fleetsvc.UpgradePreflight{Process: p.Process, Backup: p.Backup, PreviousSHA256: p.PreviousSha256, RemainingSec: p.RemainingSec}
		out.Preflight.AutoDeferred = p.AutoUpgradeReady != nil && !p.GetAutoUpgradeReady()
	}
	if m := hb.GetMetrics(); m != nil {
		out.Metrics = &service.HostMetrics{
			CPUBp:         m.GetCpuBp(),
			MemUsedBytes:  m.GetMemUsedBytes(),
			MemTotalBytes: m.GetMemTotalBytes(),
			DiskUsedBytes: m.GetDiskUsedBytes(), DiskTotalBytes: m.GetDiskTotalBytes(),
			Load1Cp: m.GetLoad1Cp(), Load5Cp: m.GetLoad5Cp(), Load15Cp: m.GetLoad15Cp(),
			NetRxBytes: m.GetNetRxBytes(), NetTxBytes: m.GetNetTxBytes(),
			TCPConns:        m.GetTcpConns(),
			UptimeSec:       m.GetUptimeSec(),
			Partial:         m.GetPartial(),
			ProcessRSSBytes: m.GetProcessRssBytes(), ProcessCPUBp: m.GetProcessCpuBp(), ProcessGoroutines: m.GetProcessGoroutines(),
		}
		for _, p := range m.GetPeerLoss() {
			out.Metrics.PeerLoss = append(out.Metrics.PeerLoss, service.PeerLoss{
				Prefix: p.GetPrefix(), Conns: p.GetConns(),
				SegsOut: p.GetSegsOut(), SegsRetrans: p.GetSegsRetrans(),
				BytesSent: p.GetBytesSent(), BytesRetrans: p.GetBytesRetrans(),
			})
		}
	}
	for _, n := range hb.GetNodes() {
		id, ok := parseID(n.GetNodeId())
		st := runtimeStatusFromProto(n.GetStatus())
		if !ok || st == "" {
			continue
		}
		rt := service.NodeRuntime{NodeID: id, Status: st, Reason: n.GetReason()}
		if other, ok := parseID(n.GetReasonNodeId()); ok {
			rt.ReasonNodeID = &other
		}
		if c := n.GetCert(); c != nil {
			cert := &service.NodeCert{
				Identifier:  c.GetIdentifier(),
				ErrorCode:   c.GetErrorCode(),
				ErrorDetail: c.GetErrorDetail(),
			}
			cert.NotAfter = certUnixTime(c.GetNotAfterUnix())
			cert.NextAttempt = certUnixTime(c.GetNextAttemptUnix())
			rt.Cert = cert
		}
		if r := n.GetRealityTarget(); r != nil {
			// 检测时间不合理（0、越界）的整条丢掉，按没带处理
			if at := certUnixTime(r.GetCheckedAtUnix()); at != nil {
				rt.RealityTarget = &service.NodeRealityTarget{
					CheckedAt: *at, ErrorCode: r.GetErrorCode(), TLS13: r.GetTls13(), HybridOK: r.GetHybridOnlyOk(),
					Group: r.GetSelectedGroup(), H2: r.GetH2(), HandshakeMS: r.GetHandshakeMs(),
				}
			}
		}
		for _, g := range n.GetOutboundGroups() {
			rt.OutboundGroups = append(rt.OutboundGroups, service.OutboundGroupMember{Group: g.GetGroup(), Member: g.GetMember(), Up: g.GetUp()})
		}
		out.Nodes = append(out.Nodes, rt)
	}
	return out
}

// TrafficFromProto 转流量上报；编号不合法时 ok 为 false。节点 id 解析不了的条目以 uuid.Nil 保留，
// 服务端把不属于这台服务器的节点（uuid.Nil 必然不是）记为不合规并计入 invalid_count，不能在这里丢。
func TrafficFromProto(r *nodev1.TrafficReport) (service.TrafficReport, bool) {
	if !reportIDPattern.MatchString(r.GetReportId()) {
		return service.TrafficReport{}, false
	}
	out := service.TrafficReport{ReportID: r.GetReportId()}
	for _, e := range r.GetEntries() {
		id, ok := parseID(e.GetNodeId())
		if !ok {
			id = uuid.Nil
		}
		te := service.TrafficEntry{NodeID: id, UID: e.GetUid(), ChainCode: int(e.GetChainCode()), Upload: e.GetUpload(), Download: e.GetDownload()}
		if te.ChainCode != 0 {
			// 组解析不了按零值：查不到成员，按入口倍率计（宁少扣不多扣）
			te.ChainGroup, _ = parseID(e.GetChainGroup())
		}
		out.Entries = append(out.Entries, te)
	}
	return out, true
}

// OnlineFromProto 转在线 IP；节点 id 或地址解析不了的丢掉。
func OnlineFromProto(o *nodev1.OnlineIPs) []service.OnlineEntry {
	var out []service.OnlineEntry
	for _, e := range o.GetEntries() {
		id, ok := parseID(e.GetNodeId())
		if !ok {
			continue
		}
		ent := service.OnlineEntry{NodeID: id, UID: e.GetUid()}
		for _, s := range e.GetIps() {
			if ip, ok := onlineAddr(strings.TrimSpace(s)); ok {
				ent.IPs = append(ent.IPs, ip)
			}
		}
		out = append(out, ent)
	}
	return out
}

// onlineAddr 解析一个在线设备键：节点报的是 pdnd core.DeviceKey，IPv4 是地址，IPv6 是规范的 /64 网段（如 2001:db8::/64），
// 取网段地址（面板按同一口径再归一，见 usage 的 DeviceKey）；旧节点报的裸地址照收。别的掩码、主机位不为零的网段不认。
func onlineAddr(s string) (netip.Addr, bool) {
	if ip, err := netip.ParseAddr(s); err == nil {
		return ip, true
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || !p.Addr().Is6() || p.Addr().Is4In6() || p.Bits() != 64 || p != p.Masked() {
		return netip.Addr{}, false
	}
	return p.Addr(), true
}

// DefenseFromProto 转防御上报；来源地址解析不了的桶丢掉（其余校验在 service.IngestDefense）。
func DefenseFromProto(d *nodev1.DefenseReport) securitysvc.DefenseReport {
	out := securitysvc.DefenseReport{
		BootID:         d.GetBootId(),
		BatchSeq:       d.GetBatchSeq(),
		WindowStart:    time.UnixMilli(d.GetWindowStartUnixMs()).UTC(),
		WindowEnd:      time.UnixMilli(d.GetWindowEndUnixMs()).UTC(),
		DroppedBuckets: d.GetDroppedBuckets(),
	}
	if st := d.GetStats(); st != nil {
		out.Stats = securitysvc.DefenseStats{
			ThrottledHandshakes: st.GetThrottledHandshakes(), RefusedFallbacks: st.GetRefusedFallbacks(), Tarpitted: st.GetTarpitted(),
			UDPObserved: st.GetUdpObserved(), WouldDegrade: st.GetWouldDegrade(), WouldTarpit: st.GetWouldTarpit(),
			DegradedEvents: st.GetDegradedEvents(), Panics: st.GetPanics(), TrackedSources: st.GetTrackedSources(),
			Mode: st.GetMode(), Tripped: st.GetTripped(),
			EffectiveLevels: st.GetEffectiveLevels(), AppliedSettingsRevision: st.GetAppliedSettingsRevision(),
			AppliedRulesSeq: st.GetAppliedRulesSeq(), RulesActive: st.GetRulesActive(), RulesRejected: st.GetRulesRejected(),
			BreakerTrips: st.GetBreakerTrips(), RuleDrops: st.GetRuleDrops(), WouldRuleDrop: st.GetWouldRuleDrop(),
			GreyApplied: st.GetGreyApplied(), WouldGrey: st.GetWouldGrey(),
			KernelFW: st.GetKernelFw(), KernelFWScanFlags: st.GetKernelFwScanFlags(),
		}
	}
	// 桶数超限的整份交给 service 拒收（长度要原样带过去），所以这里不截断。
	out.Buckets = make([]securitysvc.DefenseBucket, 0, len(d.GetBuckets()))
	for _, b := range d.GetBuckets() {
		ip, err := netip.ParseAddr(strings.TrimSpace(b.GetSource()))
		if err != nil {
			continue
		}
		out.Buckets = append(out.Buckets, securitysvc.DefenseBucket{
			Source: ip, Scenario: int(b.GetScenario()), Count: b.GetCount(),
			FirstAt: time.UnixMilli(b.GetFirstUnixMs()).UTC(), LastAt: time.UnixMilli(b.GetLastUnixMs()).UTC(),
			Inbound: b.GetInbound(), Level: int(b.GetLevel()), Authenticated: b.GetAuthenticated(), ObserveOnly: b.GetObserveOnly(),
			PortPairs: b.GetPortPairs(), PortSame: b.GetPortSame(), PortSeq: b.GetPortSeq(),
			Detail: int(b.GetDetail()), DistinctCredentials: b.GetDistinctCredentials(), Infrastructure: b.GetInfrastructure(),
		})
	}
	return out
}

// ConfigAckFromProto 转配置回执；节点 id 解析不了或阶段未知时 ok 为 false。
func ConfigAckFromProto(a *nodev1.ConfigAck) (service.ConfigAck, bool) {
	id, ok := parseID(a.GetNodeId())
	if !ok {
		return service.ConfigAck{}, false
	}
	var phase service.ConfigPhase
	switch a.GetPhase() {
	case nodev1.ConfigPhase_CONFIG_PHASE_SWITCHED:
		phase = service.ConfigSwitched
	case nodev1.ConfigPhase_CONFIG_PHASE_HEALTH_PASSED:
		phase = service.ConfigHealthPassed
	case nodev1.ConfigPhase_CONFIG_PHASE_FAILED:
		phase = service.ConfigFailed
	default:
		return service.ConfigAck{}, false
	}
	return service.ConfigAck{
		NodeID: id, SHA256: strings.ToLower(a.GetContentSha256()), Phase: phase,
		ReasonCode: a.GetReasonCode(), Detail: a.GetDetail(),
	}, true
}

// UpgradeReportFromProto 转升级回报；job_id 不是 UUID 或阶段未知时 ok 为 false。
func UpgradeReportFromProto(r *nodev1.UpgradeReport) (fleetsvc.UpgradeReport, bool) {
	id, ok := parseID(r.GetJobId())
	if !ok {
		return fleetsvc.UpgradeReport{}, false
	}
	var phase fleetsvc.UpgradePhase
	switch r.GetPhase() {
	case nodev1.UpgradePhase_UPGRADE_PHASE_STAGED:
		phase = fleetsvc.UpgradePhaseStaged
	case nodev1.UpgradePhase_UPGRADE_PHASE_FAILED:
		phase = fleetsvc.UpgradePhaseFailed
	case nodev1.UpgradePhase_UPGRADE_PHASE_ROLLED_BACK:
		phase = fleetsvc.UpgradePhaseRolledBack
	default:
		return fleetsvc.UpgradeReport{}, false
	}
	return fleetsvc.UpgradeReport{
		JobID: id, Phase: phase, ReasonCode: r.GetReasonCode(), Detail: r.GetDetail(),
	}, true
}

// UsersAckFromProto 转名单回执；节点 id 解析不了时 ok 为 false。
func UsersAckFromProto(a *nodev1.UsersAck) (service.UsersAck, bool) {
	id, ok := parseID(a.GetNodeId())
	if !ok {
		return service.UsersAck{}, false
	}
	return service.UsersAck{NodeID: id, Version: a.GetVersion(), OK: a.GetOk(), ReasonCode: a.GetReasonCode()}, true
}

func usersToProto(users []service.RosterUser) []*nodev1.User {
	out := make([]*nodev1.User, 0, len(users))
	for _, u := range users {
		out = append(out, &nodev1.User{
			Uid: u.UID, Uuid: u.UUID.String(), SpeedLimitKbps: u.SpeedLimitKbps, DeviceLimit: u.DeviceLimit, ConnLimit: u.ConnLimit,
		})
	}
	return out
}

func durationMs(d int64) uint32 {
	ms := d / 1e6
	if ms < 0 {
		return 0
	}
	if ms > int64(^uint32(0)) {
		return ^uint32(0)
	}
	return uint32(ms)
}

func command(c *nodev1.Command) *nodev1.SessionResponse {
	return &nodev1.SessionResponse{Body: &nodev1.SessionResponse_Command{Command: c}}
}

// OutboundMessages 是一条逻辑消息要发的 proto 消息，seq 由发送循环填。全量名单逐块现转（UsersFullChunks），
// 其余消息只有一条。
func OutboundMessages(o service.Outbound) iter.Seq[*nodev1.SessionResponse] {
	if o.Kind == service.OutUsersFull {
		return UsersFullChunks(o.Roster)
	}
	return slices.Values(outboundToProto(o))
}

// UsersFullChunks 把全量名单按 UsersChunkSize 分块（空名单也发一块），发一块才转一块：
// 一条流同一时刻只有一块的 proto 与发送缓冲在内存里（冷启动时几百条流会同时发全量，见 UsersChunkSize）。
func UsersFullChunks(r *service.NodeRoster) iter.Seq[*nodev1.SessionResponse] {
	return func(yield func(*nodev1.SessionResponse) bool) {
		total := (len(r.Users) + service.UsersChunkSize - 1) / service.UsersChunkSize
		if total == 0 {
			total = 1
		}
		for i := 0; i < total; i++ {
			lo, hi := i*service.UsersChunkSize, min((i+1)*service.UsersChunkSize, len(r.Users))
			msg := &nodev1.SessionResponse{Body: &nodev1.SessionResponse_UsersFull{UsersFull: &nodev1.UsersFull{
				NodeId: r.NodeID.String(), Version: r.Version,
				ChunkIndex: uint32(i), ChunkTotal: uint32(total), //nolint:gosec // 块数以名单人数 / UsersChunkSize 为界，远小于 uint32
				Users: usersToProto(r.Users[lo:hi]),
			}}}
			if !yield(msg) {
				return
			}
		}
	}
}

// outboundToProto 把全量名单以外的一条逻辑消息转成 proto 消息（全量名单见 UsersFullChunks）。
// ruleSetsToProto 把规则集排成消息，每份一条。
func ruleSetsToProto(sets []service.RuleSetData) []*nodev1.SessionResponse {
	out := make([]*nodev1.SessionResponse, 0, len(sets)+1)
	for _, rs := range sets {
		out = append(out, &nodev1.SessionResponse{Body: &nodev1.SessionResponse_RuleSets{RuleSets: &nodev1.RuleSets{
			Sets: []*nodev1.RuleSet{{Sha256: rs.SHA256, Content: rs.Content}},
		}}})
	}
	return out
}

func outboundToProto(o service.Outbound) []*nodev1.SessionResponse {
	switch o.Kind {
	case service.OutWelcome:
		w := o.Welcome
		msg := &nodev1.Welcome{
			SessionId:            w.SessionID,
			Features:             w.Features,
			PushIntervalSec:      uint32(w.PushInterval.Seconds()),
			HeartbeatIntervalSec: uint32(w.HeartbeatInterval.Seconds()),
			ServerTimeUnixMs:     w.ServerTime.UnixMilli(),
		}
		if len(w.TransportOrder) > 0 {
			order := make([]nodev1.Transport, 0, len(w.TransportOrder))
			for _, name := range w.TransportOrder {
				if t := transportOf(name); t != nodev1.Transport_TRANSPORT_UNSPECIFIED {
					order = append(order, t)
				}
			}
			msg.TransportPolicy = &nodev1.TransportPolicy{Order: order}
		}
		return []*nodev1.SessionResponse{{Body: &nodev1.SessionResponse_Welcome{Welcome: msg}}}
	case service.OutDefenseRules:
		r := o.Rules
		return []*nodev1.SessionResponse{{Body: &nodev1.SessionResponse_DefenseRules{DefenseRules: &nodev1.DefenseRules{
			Bundle: r.Bundle, Signature: r.Signature, KeyId: r.KeyID, PublicKey: r.PublicKey,
		}}}}
	case service.OutDefenseSettings:
		d := o.Defense
		return []*nodev1.SessionResponse{{Body: &nodev1.SessionResponse_DefenseSettings{DefenseSettings: &nodev1.DefenseSettings{
			Revision: uint64(max(d.Revision, 0)), Mode: d.Mode, Level2: d.Level2, Level3: d.Level3, Level4: d.Level4, Level5: d.Level5, //nolint:gosec // max(…, 0) 后非负
		}}}}
	case service.OutConfig:
		nodes := make([]*nodev1.NodeConfig, 0, len(o.Config.Nodes))
		for _, d := range o.Config.Nodes {
			nodes = append(nodes, &nodev1.NodeConfig{
				NodeId: d.NodeID.String(), NodeType: d.NodeType, ConfigJson: d.JSON, ContentSha256: d.SHA256,
			})
		}
		// 引用到的规则集先发（每份一条，单份上限 3 MiB，合在一条里会超单帧上限），节点收到配置时已经有了
		out := ruleSetsToProto(o.Config.RuleSets)
		return append(out, &nodev1.SessionResponse{Body: &nodev1.SessionResponse_Config{Config: &nodev1.ServerConfig{
			ReleaseId: o.Config.ReleaseID, Nodes: nodes,
		}}})
	case service.OutRuleSets:
		return ruleSetsToProto(o.RuleSets)
	case service.OutUsersDelta:
		return []*nodev1.SessionResponse{{Body: &nodev1.SessionResponse_UsersDelta{UsersDelta: &nodev1.UsersDelta{
			NodeId: o.Roster.NodeID.String(), FromVersion: o.DeltaFrom, ToVersion: o.Roster.Version,
			Upserted: usersToProto(o.Upserted), RemovedUids: o.Removed,
		}}}}
	case service.OutTrafficAck:
		return []*nodev1.SessionResponse{{Body: &nodev1.SessionResponse_TrafficAck{TrafficAck: &nodev1.TrafficAck{
			ReportId: o.ReportID,
		}}}}
	case service.OutAccessAck:
		return []*nodev1.SessionResponse{{Body: &nodev1.SessionResponse_AccessAck{AccessAck: &nodev1.AccessAck{
			ReportId: o.ReportID,
		}}}}
	case service.OutAuditAck:
		return []*nodev1.SessionResponse{{Body: &nodev1.SessionResponse_AuditAck{AuditAck: &nodev1.AuditAck{
			ReportId: o.ReportID,
		}}}}
	case service.OutCertificate:
		return []*nodev1.SessionResponse{{Body: &nodev1.SessionResponse_Certificate{Certificate: &nodev1.Certificate{
			CertChainPem: o.CertChainPEM, CaBundlePem: o.CAPEM,
		}}}}
	case service.OutReconnect:
		return []*nodev1.SessionResponse{command(&nodev1.Command{Kind: &nodev1.Command_Reconnect{Reconnect: &nodev1.Reconnect{
			InMs: durationMs(int64(o.Reconnect.In)), JitterMs: durationMs(int64(o.Reconnect.Jitter)),
		}}})}
	case service.OutTombstone:
		return []*nodev1.SessionResponse{command(&nodev1.Command{Kind: &nodev1.Command_Tombstone{Tombstone: &nodev1.Tombstone{
			Reason: o.Reason,
		}}})}
	case service.OutUpgrade:
		return []*nodev1.SessionResponse{command(&nodev1.Command{Kind: &nodev1.Command_Upgrade{Upgrade: &nodev1.Upgrade{
			JobId: o.Upgrade.JobID.String(), Manifest: o.Upgrade.Manifest, Signature: o.Upgrade.Signature,
			BinaryUrl: o.Upgrade.BinaryURL, ConfirmWithinSec: o.Upgrade.ConfirmWithinSec, Revert: o.Upgrade.Revert,
		}}})}
	}
	return nil
}

// certUnixTime 把节点端自报的秒级时间戳转成时间；0 与 2000–2200 年以外的值当没报（nil）。
// 节点端内容按不可信输入处理：毫秒误写成秒或 int64 极值会让整拍运行状态 json.Marshal 失败（certs 审查 S6）。
func certUnixTime(u int64) *time.Time {
	if u < certUnixMin || u > certUnixMax {
		return nil
	}
	t := time.Unix(u, 0).UTC()
	return &t
}

var (
	certUnixMin = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	certUnixMax = time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
)

// AuditFromProto 转分流规则审计上报；条数上限与单条合规在 access 的 IngestAudit 判（超限整份不合规，单条坏的跳过计数），
// 这里只搬字段。node_id 不用：命中按（服务器, 订阅, 审计编号）汇总，不分节点。
func AuditFromProto(a *nodev1.AuditReport) []accesssvc.AuditHit {
	out := make([]accesssvc.AuditHit, 0, len(a.GetHits()))
	for _, h := range a.GetHits() {
		out = append(out, accesssvc.AuditHit{NodeUID: h.GetUid(), AuditID: h.GetAuditId(), Hits: h.GetHits()})
	}
	return out
}

// AccessFromProto 转访问留证上报；来源地址解析不了的桶带零值地址过去，由 access 模块按不合规桶计数跳过（不在这里静默丢）。
func AccessFromProto(a *nodev1.AccessReport) accesssvc.Report {
	out := accesssvc.Report{Windows: make([]accesssvc.Window, 0, len(a.GetWindows()))}
	if st := a.GetStats(); st != nil {
		out.Stats = &accesssvc.Stats{
			Queued: st.GetQueued(), LostQueueFull: st.GetLostQueueFull(), LostDisk: st.GetLostDisk(),
			WindowsWritten: st.GetWindowsWritten(), WriteErrors: st.GetWriteErrors(), PendingBuckets: st.GetPendingBuckets(),
		}
	}
	for _, w := range a.GetWindows() {
		win := accesssvc.Window{
			Start: time.UnixMilli(w.GetStartUnixMs()).UTC(), End: time.UnixMilli(w.GetEndUnixMs()).UTC(),
			Buckets: make([]accesssvc.Bucket, 0, len(w.GetBuckets())),
		}
		for _, g := range w.GetGaps() {
			win.Gaps = append(win.Gaps, accesssvc.Gap{Reason: g.GetReason(), Lost: g.GetLost()})
		}
		for _, b := range w.GetBuckets() {
			ip, _ := netip.ParseAddr(strings.TrimSpace(b.GetSrc()))
			win.Buckets = append(win.Buckets, accesssvc.Bucket{
				NodeUID: b.GetUid(), Src: ip, Inbound: b.GetInbound(), Dst: b.GetDst(), Port: b.GetPort(), Network: b.GetNetwork(),
				Conns: b.GetConns(), Fail: b.GetFail(),
				First: time.UnixMilli(b.GetFirstUnixMs()).UTC(), Last: time.UnixMilli(b.GetLastUnixMs()).UTC(),
			})
		}
		out.Windows = append(out.Windows, win)
	}
	return out
}
