package service

// 入口链式成员的用量汇总：落地服务器上每个成员的内部链路节点只有一个服务账号（uid -1），
// 经它走的字节就是这个成员（落地）的用量。这些条目在 usage 里算不合规、只留档不扣费，
// 这里按链路节点找回所属的组与成员编号，累加进 chain_member_usage_hourly；扣量仍只在入口节点（按 入口倍率 × 成员倍率，见 traffic_ingest.go），这里不碰。

import (
	"context"
	"time"

	"github.com/google/uuid"

	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
)

// recordChainMemberUsage 在流量入账的事务里记成员小时用量。没有 uid <= 0 的条目（绝大多数上报）直接返回，不读库。
// 只认上报的这台服务器自己的链路节点：别的服务器上的链路节点 id 出现在上报里不记。
func (s *Service) recordChainMemberUsage(ctx context.Context, serverID uuid.UUID, p usagesvc.PreparedTraffic, now time.Time) error {
	svc := p.ServiceBytes()
	if len(svc) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(svc))
	for id := range svc {
		ids = append(ids, id)
	}
	refs, err := s.repo.ChainLinkRefs(ctx, serverID, ids)
	if err != nil {
		return err
	}
	for _, r := range refs {
		b := svc[r.LinkNodeID]
		if b[0] == 0 && b[1] == 0 {
			continue
		}
		if err := s.repo.AddChainMemberUsage(ctx, r.GroupID, r.Code, now, b[0], b[1]); err != nil {
			return err
		}
	}
	return nil
}
