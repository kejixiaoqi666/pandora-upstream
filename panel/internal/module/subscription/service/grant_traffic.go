package service

// 独立节点授权的流量按购买日每月清零（00183，用户 2026-12-02 定「按照购买日清零」）：锚点是购买时刻，第 n 期结束 = 锚点 + n 个月
// （AddDate 口径，与计费周期一致）。周期任务每分钟跟着授权到期巡检跑一轮，每轮最多 grantRollBatch 条，没清完下一分钟接着清。

import (
	"context"
	"time"
)

// grantRollBatch 是一轮清零最多处理的授权数。
const grantRollBatch = 500

// nextGrantTrafficEnd 是锚点之后第一个晚于 now 的月度边界（锚点 + k 个月，k ≥ 1）。每次都从锚点加 k，不逐期累加，免得月末漂移。
func nextGrantTrafficEnd(anchor, now time.Time) time.Time {
	anchor = anchor.UTC()
	k := (now.Year()-anchor.Year())*12 + int(now.UTC().Month()) - int(anchor.Month())
	if k < 1 {
		k = 1
	}
	for k > 1 && anchor.AddDate(0, k-1, 0).After(now) {
		k--
	}
	for !anchor.AddDate(0, k, 0).After(now) {
		k++
	}
	return anchor.AddDate(0, k, 0).Truncate(time.Microsecond)
}

// RollGrantTraffic 把本期已结束的授权流量清零、推到下一期；清零前已用满（节点被停）的，提交后推名单纪元让它恢复。返回清了几条。
func (s *Service) RollGrantTraffic(ctx context.Context) (int, error) {
	gn, err := s.grantNodesPort()
	if err != nil {
		return 0, err
	}
	var n int
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		now := s.now()
		due, err := s.repo.LockDueGrantTraffic(ctx, now, grantRollBatch)
		if err != nil {
			return err
		}
		resumed := false
		for _, d := range due {
			if err := s.repo.ResetGrantTraffic(ctx, d.ID, nextGrantTrafficEnd(d.Anchor, now), now); err != nil {
				return err
			}
			resumed = resumed || d.Full
		}
		n = len(due)
		if resumed {
			gn.MarkUsersChanged(ctx)
		}
		return nil
	})
	return n, err
}
