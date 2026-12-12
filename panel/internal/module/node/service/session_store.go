package service

// 会话的落库（SessionBackend 的 Record* 三项）：节点自报的值先按列约束规整（截断、去 NUL、零值存 NULL），
// 再交 repo 按主键写。

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// 与 00018 的列约束一致的上限。
const (
	maxAgentVersionChars = 64
	maxHostnameChars     = 255
	maxOSNameChars       = 64
	maxArchChars         = 32
	maxRuntimeReason     = 200
	maxFailReasonChars   = 64
	maxFailDetailBytes   = 2048
	maxCertIdentifier    = 253
	maxCertDetailBytes   = 1024
	// 与 00124 的列约束一致
	maxRealityGroup       = 65535
	maxRealityHandshakeMS = 600000
)

var (
	sha256Hex           = regexp.MustCompile(`^[0-9a-f]{64}$`)
	certErrorCodePat    = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	realityErrorCodePat = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
)

// instanceBeatGrain 是机器（实例）心跳落库的粒度：库里的值不到这么旧就不写。
// 实例心跳只给后台机器列表判在线（NodeStaleAfter 90 秒）；缺省每 30 秒一拍时大约隔一拍写一次，
// 库里的值最旧约 45+30 秒，仍在 90 秒以内。服务器行的心跳照旧每拍写（离线→在线的翻转与下发判定靠它）。
const instanceBeatGrain = 45 * time.Second

func (s *Service) touchInstanceBeat(ctx context.Context, inst uuid.UUID, at time.Time) error {
	return s.repo.TouchInstanceHeartbeat(ctx, inst, at, at.Add(-instanceBeatGrain))
}

// recordInstanceApplied 把 Hello 自报的已应用摘要记进这台机器自己那一行：会话层把它当作已下发（不再重发、也就没有回执），
// 不记的话这台机器在列表里一直「配置落后」。坏摘要丢掉；服务器级合并的那份不在这里写（只认回执）。
func (s *Service) recordInstanceApplied(ctx context.Context, serverID, inst uuid.UUID, h Hello, at time.Time) error {
	rows := make([]repo.InstanceApplied, 0, len(h.AppliedConfigs))
	for id, sha := range h.AppliedConfigs {
		if sha256Hex.MatchString(sha) {
			rows = append(rows, repo.InstanceApplied{NodeID: id, SHA256: sha})
		}
	}
	return s.repo.MarkInstanceConfigsReported(ctx, serverID, inst, rows, at)
}

// cleanText 是节点自报文本（Hello、心跳原因、配置回执原因码、接入时的主机信息）唯一的规整入口：
// 去非法 UTF-8、去掉全部 unicode.IsControl（含 NUL、换行、TAB、ESC、DEL、C1）、TrimSpace、按 rune 截到 maxChars、再 TrimSpace；空串返回 nil。
func cleanText(s string, maxChars int) *string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if utf8.RuneCountInString(s) > maxChars {
		s = string([]rune(s)[:maxChars])
		s = strings.TrimSpace(s)
	}
	if s == "" {
		return nil
	}
	return &s
}

// truncateBytes 按 UTF-8 字符边界截到至多 n 字节（先去掉 NUL 与非法 UTF-8）；空串返回 nil。
func truncateBytes(s string, n int) *string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
	if len(s) > n {
		cut := n
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	if s == "" {
		return nil
	}
	return &s
}

// positiveInt32 把节点自报的数量转成列值：0 存 NULL（未知），超出 int32 封顶。
func positiveInt32(v uint64) *int32 {
	if v == 0 {
		return nil
	}
	if v > math.MaxInt32 {
		v = math.MaxInt32
	}
	n := int32(v) //nolint:gosec // 上面已封顶到 MaxInt32
	return &n
}

// processExitFresh 是节点端进程起来多久之内，Hello 还报它上一个进程的非正常退出：过了就是旧事，不再记。
const processExitFresh = time.Hour

// logProcessExit 在节点端刚起来的进程报了上一次非正常退出（panic、被杀、带错误退出）时记一行 error「节点端非正常退出」：
// code 是原因，报错分组（panel/deploy/error-groups.sh）按它归类、开修复线程（xiaobai 12-12 定补代码监控）。
// 机器在线而 pdnd 反复崩溃在面板上只是会话断了又连，不记这一行就和网络抖动分不出来。主机重启节点端自己不算。
func logProcessExit(ctx context.Context, h Hello, at time.Time) {
	p := h.Process
	if p == nil || p.LastExitUnix == 0 || p.StartedUnix == 0 || at.Sub(time.Unix(p.StartedUnix, 0)) > processExitFresh {
		return
	}
	clean := func(v string, n int) string { // 节点自报，进日志前按列值同样规整
		if c := cleanText(v, n); c != nil {
			return *c
		}
		return ""
	}
	plog.From(ctx).Error("节点端非正常退出",
		zap.String("code", clean(p.LastExitReason, 20)),
		zap.String("detail", clean(p.LastExitDetail, 300)),
		zap.Uint32("exits_24h", p.UncleanExits24h),
		zap.String("agent_version", h.AgentVersion),
		zap.Time("exit_at", time.Unix(p.LastExitUnix, 0)))
}

// agentInfo 把 Hello 规整成 servers 的列值。
func agentInfo(h Hello) repo.ServerAgentInfo {
	var sha *string
	if v := strings.ToLower(strings.TrimSpace(h.BinarySHA256)); sha256Hex.MatchString(v) {
		sha = &v
	}
	return repo.ServerAgentInfo{
		AgentVersion: cleanText(h.AgentVersion, maxAgentVersionChars),
		BinarySHA256: sha,
		Hostname:     cleanText(h.Host.Hostname, maxHostnameChars),
		OSName:       cleanText(h.Host.OS, maxOSNameChars),
		Architecture: cleanText(h.Host.Arch, maxArchChars),
		CPUCores:     positiveInt32(uint64(h.Host.CPUCores)),
		MemoryMB:     positiveInt32(h.Host.MemoryBytes >> 20),
		DiskGB:       positiveInt32(h.Host.DiskBytes >> 30),
	}
}

// RecordHello 记 Hello：先记 Hello 带来的这台机器上一次升级的结局；自报信息变了才写（自报信息不推，后台靠轮询）；
// 最后心跳时间照写（建流即视为一拍心跳）；再按这台机器自报的摘要对账它的在线升级任务。
//
// 节点拿到 Welcome 就删本机的结局文件，所以结局记不上时返回 ErrUpgradeOutcomeUnrecorded，建流随之失败、不发 Welcome，
// 节点留着文件重连再报；其余写失败只是展示数据，建流照常。
func (s *Service) RecordHello(ctx context.Context, serverID uuid.UUID, h Hello, at time.Time) error {
	logProcessExit(ctx, h, at)
	// 升级任务按机器建（fleet 的 RequestUpgrades），每台机器只对账自己的任务（实例 id 在 ctx 里）
	if h.LastUpgrade != nil {
		if err := s.RecordUpgradeReport(ctx, serverID, *h.LastUpgrade, at); err != nil {
			return fmt.Errorf("%w: %w", ErrUpgradeOutcomeUnrecorded, err)
		}
	}
	// 服务器行上的版本与摘要只认主实例；加进来的机器只记在自己的实例行，免得几台机器的自报信息轮流盖掉服务器行
	inst, hasInst := instanceFrom(ctx)
	if !hasInst || inst == serverID {
		if _, err := s.repo.UpdateServerAgent(ctx, serverID, agentInfo(h)); err != nil {
			return err
		}
	}
	// 每台机器自己的信息与心跳记在 server_instances
	if hasInst {
		if err := s.repo.UpdateInstanceAgent(ctx, inst, agentInfo(h)); err != nil {
			return err
		}
		if err := s.touchInstanceBeat(ctx, inst, at); err != nil {
			return err
		}
		if err := s.recordInstanceApplied(ctx, serverID, inst, h, at); err != nil {
			return err
		}
	}
	prev, found, err := s.repo.TouchServerHeartbeat(ctx, serverID, at)
	if err != nil {
		return err
	}
	if found && beatFlipsOnline(prev, at) {
		s.serverChanged(ctx, realtime.OpUpdate, serverID)
	}
	return s.succeedUpgradeBySHA(ctx, serverID, h, at)
}

// certRowFrom 把心跳里的证书状态规整成列值；n.Cert 为 nil 时五列全 nil。
func certRowFrom(c *NodeCert) (id *string, notAfter, next *time.Time, code, detail *string) {
	if c == nil {
		return nil, nil, nil, nil, nil
	}
	id = cleanText(c.Identifier, maxCertIdentifier)
	notAfter = c.NotAfter
	next = c.NextAttempt
	if raw := cleanText(c.ErrorCode, 64); raw != nil && certErrorCodePat.MatchString(*raw) {
		code = raw
		// 详情是 CA 的原话，保留换行等排版，只去 NUL 与非法 UTF-8 并按字节截断（列上限 1 KiB）
		detail = truncateBytes(c.ErrorDetail, maxCertDetailBytes)
	}
	return id, notAfter, next, code, detail
}

// realityRowFrom 把心跳里的 REALITY 目标站自测结果写进列值；r 为 nil 时七列全 nil（清空）。
// 认不出的原因码记 unknown，越界的组号记 0、耗时截到上限：节点自报值不可信，不能让一拍心跳撞上 CHECK 整条写失败。
func realityRowFrom(row *repo.NodeRuntimeRow, r *NodeRealityTarget) {
	if r == nil {
		return
	}
	at := r.CheckedAt
	row.RealityCheckedAt = &at
	if r.ErrorCode != "" {
		code := r.ErrorCode
		if !realityErrorCodePat.MatchString(code) {
			code = "unknown"
		}
		row.RealityErrorCode = &code
	}
	tls13, hybrid, h2 := r.TLS13, r.HybridOK, r.H2
	group := int32(0)
	if r.Group <= maxRealityGroup {
		group = int32(r.Group)
	}
	ms := int32(maxRealityHandshakeMS)
	if r.HandshakeMS < maxRealityHandshakeMS {
		ms = int32(r.HandshakeMS)
	}
	row.RealityTLS13, row.RealityHybridOK, row.RealityH2 = &tls13, &hybrid, &h2
	row.RealityGroup, row.RealityHandshakeMS = &group, &ms
}

// runtimeRows 把心跳里的运行状态规整成列值：认不出的状态丢掉，同一节点后出现的为准，running 不带原因。
func runtimeRows(nodes []NodeRuntime) []repo.NodeRuntimeRow {
	idx := make(map[uuid.UUID]int, len(nodes))
	rows := make([]repo.NodeRuntimeRow, 0, len(nodes))
	for _, n := range nodes {
		switch n.Status {
		case RuntimeRunning, RuntimeDegraded, RuntimeDown:
		default:
			continue
		}
		row := repo.NodeRuntimeRow{NodeID: n.NodeID, Status: n.Status}
		if n.Status != RuntimeRunning {
			row.Reason = cleanText(n.Reason, maxRuntimeReason)
			row.ReasonNodeID = n.ReasonNodeID
		}
		row.CertIdentifier, row.CertNotAfter, row.CertNextAttempt, row.CertErrorCode, row.CertErrorDetail = certRowFrom(n.Cert)
		realityRowFrom(&row, n.RealityTarget)
		if i, ok := idx[n.NodeID]; ok {
			rows[i] = row
			continue
		}
		idx[n.NodeID] = len(rows)
		rows = append(rows, row)
	}
	return rows
}

// RecordHeartbeat 记一拍心跳，整拍一条语句（repo.RecordBeat）：服务器的最后心跳时间每拍写；实例的心跳时间按 instanceBeatGrain 的粒度写；
// 节点运行状态只写这台服务器名下、真的变了的（不属于这台服务器的节点 id 由 SQL 条件忽略），这台机器自己的那份同理
// （多机时 nodes 上是最后一台写的为准）；m 不为 nil 时顺带记一个机器指标点（整数口径；CPU 封顶 10000bp；同一时刻重复的点丢弃）。
func (s *Service) RecordHeartbeat(ctx context.Context, serverID uuid.UUID, nodes []NodeRuntime, m *HostMetrics, at time.Time) error {
	w := repo.BeatWrite{ServerID: serverID, At: at, InstanceStaleBefore: at.Add(-instanceBeatGrain), Rows: runtimeRows(nodes)}
	if inst, ok := instanceFrom(ctx); ok {
		w.InstanceID = inst
	}
	if m != nil {
		row := metricRow(*m, at)
		w.Metric = &row
	}
	// 心跳与网段重传都是监控数据，异步提交（tx.Manager.DoAsyncCommit），各自一个事务：重传记不上不能连累心跳
	var res repo.BeatResult
	if err := s.tx.DoAsyncCommit(ctx, func(ctx context.Context) error {
		var err error
		res, err = s.repo.RecordBeat(ctx, w)
		return err
	}); err != nil {
		return err
	}
	if res.Found && m != nil && len(m.PeerLoss) > 0 {
		// 网段重传只是诊断数据，记不上不让心跳失败
		if err := s.tx.DoAsyncCommit(ctx, func(ctx context.Context) error {
			return s.repo.AddPeerLoss(ctx, serverID, at, peerLossRows(m.PeerLoss))
		}); err != nil {
			plog.From(ctx).Warn("记对端网段重传失败", zap.Error(err))
		}
	}
	if res.Found && beatFlipsOnline(res.Prev, at) {
		s.serverChanged(ctx, realtime.OpUpdate, serverID)
	}
	s.nodesChanged(ctx, res.Changed)
	return nil
}

// RecordConfigAck 记配置回执（会话层已核对摘要是最近下发的那份）：
//   - switched、health_passed：节点已在跑这一版 → 写 applied_config_*，清掉 apply_failed_*。
//     health_passed 不单独存：pdnd 只在内核有就绪探测时才报它，入站是否在服务看心跳的运行状态。
//   - failed：写 apply_failed_*（原因码缺省 unknown，详情截到 2KB）；已应用的版本不动（旧配置仍在服务）。
func (s *Service) RecordConfigAck(ctx context.Context, serverID uuid.UUID, a ConfigAck, at time.Time) error {
	sha := strings.ToLower(a.SHA256)
	if !sha256Hex.MatchString(sha) {
		return nil
	}
	switch a.Phase {
	case ConfigSwitched, ConfigHealthPassed:
		if inst, ok := instanceFrom(ctx); ok {
			if err := s.repo.MarkInstanceConfigApplied(ctx, serverID, inst, a.NodeID, sha, at); err != nil {
				return err
			}
		}
		wrote, err := s.repo.MarkConfigApplied(ctx, serverID, a.NodeID, sha, at)
		if err != nil {
			return err
		}
		if wrote {
			s.nodeChanged(ctx, realtime.OpUpdate, a.NodeID)
		}
		return nil
	case ConfigFailed:
		reason := "unknown"
		if r := cleanText(a.ReasonCode, maxFailReasonChars); r != nil {
			reason = *r
		}
		if inst, ok := instanceFrom(ctx); ok {
			if err := s.repo.MarkInstanceConfigFailed(ctx, serverID, inst, a.NodeID, sha, reason, at); err != nil {
				return err
			}
		}
		wrote, err := s.repo.MarkConfigFailed(ctx, serverID, a.NodeID, sha, reason, truncateBytes(a.Detail, maxFailDetailBytes), at)
		if err != nil {
			return err
		}
		if wrote {
			s.nodeChanged(ctx, realtime.OpUpdate, a.NodeID)
		}
		return nil
	}
	return nil
}
