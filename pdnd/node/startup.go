package node

import (
	"context"
	"errors"
	"math"
	"strings"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
)

// PrepareHandoff 在主循环暂停后调用。未确认的报告保留在本进程，不能让新进程重新编号。
func (s *Server) PrepareHandoff() error {
	s.flushUsersCache()
	if !s.traffic.empty() {
		return errors.New("流量报告尚未确认")
	}
	for _, n := range s.nodes {
		if n.usersDirty {
			return errors.New("名单尚未落盘")
		}
	}
	return nil
}

func (s *Server) HandoffLimits(prefix string) (map[string]map[int64]int, map[int64]int) {
	devices := make(map[string]map[int64]int)
	speeds := make(map[int64]int)
	for _, n := range s.nodes {
		if !n.started {
			continue
		}
		tag := prefix + n.tag
		for _, u := range n.known {
			if u.DeviceLimit > 0 {
				if devices[tag] == nil {
					devices[tag] = make(map[int64]int)
				}
				devices[tag][u.ID] = u.DeviceLimit
			}
			if u.SpeedLimit > 0 {
				speeds[u.ID] = u.SpeedLimit
			}
		}
	}
	return devices, speeds
}

// HandoffUsers 在主循环启动前或暂停后取快照。不限额用户也要迁移，升级期间可能收紧上限。
func (s *Server) HandoffUsers() []int64 {
	ids := make(map[int64]bool)
	for _, n := range s.nodes {
		for _, u := range n.known {
			if u.ID > 0 {
				ids[u.ID] = true
			}
		}
	}
	out := make([]int64, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	return out
}

// RunWelcomed 在交接成功后消费预先等到的首条 Welcome，随后恢复正常事件循环。
func (s *Server) RunWelcomed(ctx context.Context, link Link, first panel.Event) {
	s.link = link
	s.runCtx = ctx
	s.handleEvent(first)
	s.Run(ctx, link)
}

// Start 是冷启动：在会话建立之前、主循环之前，把落盘缓存里的配置与名单装上。
//
// 面板不可达（升级、崩溃、VPS 重启时面板也在重启）时节点照常服务；面板回来后 Hello 报的
// 就是这些版本，面板只发不同的部分。按缓存顺序（即上次面板下发的顺序）装，同机端口冲突时
// 赢家与上次一致。
func (s *Server) Start() {
	if s.cache == nil {
		return
	}
	order, err := s.cache.loadOrder()
	if err != nil {
		s.log.Info("没有可用的落盘缓存，等面板下发配置", "err", err)
		s.pruneRuleSets()
		return
	}
	var cached []*nodev1.NodeConfig
	for _, id := range order {
		if _, dup := s.nodes[id]; dup || id == "" {
			continue
		}
		nc, err := s.cache.node(id).loadConfig()
		if err != nil {
			s.log.Warn("节点的落盘配置不可用，等面板下发", "node", id, "err", err)
			continue
		}
		cached = append(cached, nc)
	}
	s.wantCerts(cached)
	for _, nc := range cached {
		id := nc.GetNodeId()
		if _, dup := s.nodes[id]; dup || id == "" {
			continue
		}
		n := s.newNode(id, nc.GetNodeType())
		s.nodes[id] = n
		s.order = append(s.order, id)
		n.offlineStart = true
		err = s.installNodeConfig(n, nc)
		n.offlineStart = false
		if err != nil {
			// 记进坏版本台账：缓存的 acme 证书不在（被删或坏了）时，证书一到 onCertReady 就能重装，
			// 别的原因按「已停」的间隔由内务节拍重试，重试照样带落盘名单；不记的话面板连上之前这个节点一直不服务（certs 审查 S4）
			n.failed = &applyFailure{
				sha: strings.ToLower(nc.GetContentSha256()), cfg: nc, attempts: 1,
				nextRetry: s.clock().Add(panel.Jitter(stoppedRetryInterval)),
				reason:    reasonOf(err), detail: reportDetail(err.Error()), fromCache: true,
			}
			n.log.Warn("没能用落盘缓存起服务，等面板下发或稍后重试", "err", err)
			continue
		}
		n.fromCache = true
		n.healthPending = false
		n.log.Warn("面板确认之前先用落盘缓存的配置起服务", "版本", n.appliedSHA, "名单版本", n.userVersion)
	}
	// 缓存的配置不再引用的规则集（上次运行留下的旧版本）在第一条 Hello 之前删掉
	s.pruneRuleSets()
	s.publishApplied()
}

// Shutdown 是进程退出时的最后一次上报：主循环已停（Run 返回之后）、会话还在跑时调用。
//
// drained 是内核关停后按入站 tag（即节点 id）交出的最后一轮流量（haveDrained 为真时）：先关内核、
// 让在途 TCP 连接把流量入账，再报——顺序反了的话每次重启、升级都丢掉在途连接的流量。内核不支持
// 关停交流量时（haveDrained 为假）退回先取再报。之后等面板确认，直到缓冲清空或 ctx 到期。
func (s *Server) Shutdown(ctx context.Context, drained map[string][]core.UserTraffic, haveDrained bool) {
	if haveDrained {
		for tag, t := range drained {
			id := tag
			if n := s.nodes[tag]; n != nil {
				id = n.id
			}
			// 关停尾流量不受长期缓冲上限截断，防止满缓冲时踢掉 inflight 或丢弃新尾流量。
			s.traffic.addLimited(id, t, math.MaxInt)
		}
	} else {
		for _, id := range s.order {
			if n := s.nodes[id]; n != nil && n.started {
				s.collectNodeTraffic(n)
			}
		}
	}
	s.flushUsersCache()

	if s.link != nil {
		s.drain.stopping = true
		s.flushTraffic()
		s.FlushDrain()
	wait:
		for !s.traffic.empty() || s.drain.in != nil {
			select {
			case <-ctx.Done():
				break wait
			case ev := <-s.link.Events():
				switch ev.Kind {
				case panel.EventWelcome:
					s.connected = true
					s.flushTraffic()
					s.FlushDrain()
				case panel.EventTrafficAck:
					s.onTrafficAck(ev.ReportID)
				case panel.EventDisconnected, panel.EventTombstone:
					s.connected = false
				}
			}
		}
	}
	if !s.traffic.empty() && s.drain.dir != "" {
		var persistErr error
		persistedBytes := int64(0)
		// 优先用原始 report_id 落盘在途未确认批次，确保重启续报不丢不重。
		if in := s.traffic.inflight; in != nil {
			if err := PersistReport(s.drain.dir, in.id, in.sealedWall, in.entries); err != nil {
				persistErr = err
			} else {
				persistedBytes += entriesBytes(in.entries)
				s.traffic.inflight = nil
			}
		}
		if persistErr == nil && len(s.traffic.pending) > 0 {
			pendingBytes := s.traffic.bytes()
			if err := PersistDrain(s.drain.dir, pendingToTrafficMap(s.traffic.pending)); err != nil {
				persistErr = err
			} else {
				persistedBytes += pendingBytes
				s.traffic.pending = nil
			}
		}
		if persistErr != nil {
			s.log.Error("退出前尾流量落盘失败，未确认部分已丢失", "err", persistErr,
				"字节", s.traffic.bytes(), "累计丢弃字节", s.traffic.droppedBytes)
		} else {
			s.log.Info("退出前已将未确认流量落盘待下次启动续报", "字节", persistedBytes)
		}
	} else if !s.traffic.empty() {
		s.log.Error("退出前流量没能交给面板，这部分已丢失", "字节", s.traffic.bytes(),
			"累计丢弃字节", s.traffic.droppedBytes)
	}
}

func pendingToTrafficMap(pending map[trafficKey]*nodev1.TrafficEntry) map[string][]core.UserTraffic {
	if len(pending) == 0 {
		return nil
	}
	out := make(map[string][]core.UserTraffic)
	for _, e := range pending {
		if e == nil || (e.Upload == 0 && e.Download == 0) {
			continue
		}
		up := int64(min(e.Upload, math.MaxInt64))
		down := int64(min(e.Download, math.MaxInt64))
		out[e.NodeId] = append(out[e.NodeId], core.UserTraffic{
			ID:         e.Uid,
			ChainGroup: e.ChainGroup,
			ChainCode:  int(e.ChainCode),
			Upload:     up,
			Download:   down,
		})
	}
	return out
}
