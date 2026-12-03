package service

// 流量上报入账的编排：事务、重试、节点倍率与节点本周期用量在这里；留档、扣量、小时汇总在 usage 模块（RecordTraffic）。
// 在线来源在 online.go，机器指标在 metrics.go。

import (
	"bytes"
	"context"
	"errors"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// errUsageMissing 是没装配 usage（启动装配漏了）。
var errUsageMissing = errors.New("node: 未装配流量与在线入账（usage）")

// trafficRetryAttempts 是入账事务遇到死锁或序列化失败时的总尝试次数（整笔已回滚，重来是安全的）。
const trafficRetryAttempts = 3

// IngestTraffic 入账一份流量上报：读节点倍率，经 usage 留档、扣量、写小时汇总，再累加节点本周期实际用量，同一事务。
//
// 顺序：锁本份上报的节点行（按 id，ServerNodeRateRules）并读节点倍率（按入账时刻在站点时区取时段倍率，没命中用 traffic_rate；带成员编号的条目再读入口链式的成员倍率）→ usage.RecordTraffic（留档 → 扣量 → 两张小时汇总）→
// 累加节点本周期实际用量（新超限推配置与名单纪元）。回滚则都不留，提交则都在。
// 同一 (服务器, report_id) 重复到达且内容摘要相同：什么都不做，返回 nil（会话层照样回 TrafficAck）；内容不同返回
// usagesvc.ErrTrafficReportConflict，编号不合规或条目过多返回 usagesvc.ErrTrafficReportInvalid。
// 遇 40P01 / 40001 整笔重试，最多 trafficRetryAttempts 次；所以不要在已有事务里调（已中止的事务里重试只会报 25P02）。
func (s *Service) IngestTraffic(ctx context.Context, serverID uuid.UUID, r TrafficReport, m RosterMembership) error {
	p, err := usagesvc.PrepareTraffic(usageTraffic(r))
	if err != nil {
		return err
	}
	if s.usage == nil {
		return errUsageMissing
	}
	for attempt := 1; ; attempt++ {
		err := s.tx.Do(ctx, func(ctx context.Context) error { return s.ingestTrafficTx(ctx, serverID, p, m) })
		if err == nil || attempt >= trafficRetryAttempts || !repo.IsRetryable(err) || ctx.Err() != nil {
			return err
		}
		// 死锁的另一方（多半是续费、重置或配额滚动）刚回滚或提交，稍等再整笔重来
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt*attempt) * 5 * time.Millisecond):
		}
	}
}

// usageTraffic 把会话层的上报换成 usage 的入参（字段一一对应）。
func usageTraffic(r TrafficReport) usagesvc.TrafficReport {
	out := usagesvc.TrafficReport{ReportID: r.ReportID, Entries: make([]usagesvc.TrafficEntry, len(r.Entries))}
	for i, e := range r.Entries {
		out.Entries[i] = usagesvc.TrafficEntry(e)
	}
	return out
}

// ingestTrafficTx 在事务里入账一份上报（见 IngestTraffic）。
func (s *Service) ingestTrafficTx(ctx context.Context, serverID uuid.UUID, p usagesvc.PreparedTraffic, m RosterMembership) error {
	now := s.now().UTC().Truncate(time.Microsecond)
	rules, err := s.repo.ServerNodeRateRules(ctx, serverID, p.NodeIDs())
	if err != nil {
		return err
	}
	scheds := make(map[uuid.UUID][]RateRange, len(rules))
	for id, rule := range rules {
		sched, err := decodeRateSchedule(rule.Schedule)
		if err != nil {
			plog.From(ctx).Warn("节点时段倍率解析失败，按基础倍率计", zap.String("node_id", id.String()), zap.Error(err))
			sched = nil
		}
		if len(sched) > 0 {
			scheds[id] = sched
		}
	}
	// 只有本份上报涉及的节点里有人配了时段倍率，才读站点时区（绝大多数上报省掉这次读库）
	var loc *time.Location
	if len(scheds) > 0 {
		if loc, err = s.siteLoc(ctx); err != nil {
			return err
		}
	}
	rates := make(map[uuid.UUID]decimal.Decimal, len(rules))
	for id, rule := range rules {
		rates[id] = effectiveRate(rule.Rate, scheds[id], now, loc)
	}

	// 入口链式：走成员别名的条目按 入口倍率 × 成员倍率 计（与订阅里显示的倍率一致）；没有这类条目时不读库。
	// 成员按 (组, 编号) 认，挂在别的入口名下的组不认；查不到（组删了重建、迟到的上报）按 1
	factorRows, err := s.repo.ChainMemberFactors(ctx, p.ChainGroups())
	if err != nil {
		return err
	}
	var factors usagesvc.ChainFactors
	for _, row := range factorRows {
		if factors == nil {
			factors = usagesvc.ChainFactors{}
		}
		if factors[row.EntryNodeID] == nil {
			factors[row.EntryNodeID] = map[usagesvc.ChainMember]decimal.Decimal{}
		}
		factors[row.EntryNodeID][usagesvc.ChainMember{Group: row.GroupID, Code: row.Code}] = row.Factor
	}

	res, err := s.usage.RecordTraffic(ctx, serverID, p, rates, factors, m, now)
	if err != nil || res.Replay {
		return err
	}

	if err := s.recordChainMemberUsage(ctx, serverID, p, now); err != nil {
		return err
	}

	adds := make([]repo.NodeUsageAdd, 0, len(res.NodeBytes))
	for nodeID, b := range res.NodeBytes {
		adds = append(adds, repo.NodeUsageAdd{NodeID: nodeID, Bytes: b})
	}
	sort.Slice(adds, func(i, j int) bool {
		return bytes.Compare(adds[i].NodeID[:], adds[j].NodeID[:]) < 0
	})

	newlyExceeded, err := s.repo.AddNodeUsage(ctx, adds)
	if err != nil {
		return err
	}
	if len(newlyExceeded) > 0 {
		s.MarkConfigChanged(ctx)
		s.MarkUsersChanged(ctx)
		nodeIDStrs := make([]string, 0, len(newlyExceeded))
		for _, id := range newlyExceeded {
			nodeIDStrs = append(nodeIDStrs, id.String())
		}
		plog.From(ctx).Info("节点本周期流量已达上限，停止下发", zap.Strings("node_ids", nodeIDStrs))
	}
	return nil
}
