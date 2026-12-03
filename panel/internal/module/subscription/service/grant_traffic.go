package service

// 独立节点授权的流量按购买日每月清零（00183，用户 2026-12-02 定「按照购买日清零」「都按100G起算」）：锚点是购买时刻，
// 第 n 期结束 = 锚点 + n 个月。「一个月」与套餐的计费周期、配额按月滚动同一口径（AddInterval、naturalRollStart：AddDate，
// 1 月 31 日 + 1 个月 = 3 月 3 日），每次从锚点加 k，不逐期累加，免得月末漂移。
// 周期任务每分钟跟着授权到期巡检跑一轮（task 的 grantExpire），每轮最多 grantRollBatch 条，没清完下一分钟接着清。
// 摘自朋友版 a7186e31b。

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// grantRollBatch 是一轮清零最多处理的授权数。
const grantRollBatch = 500

// nextGrantTrafficEnd 是锚点之后第一个晚于 now 的月度边界（锚点 + k 个月，k ≥ 1）。
func nextGrantTrafficEnd(anchor, now time.Time) time.Time {
	anchor, now = anchor.UTC(), now.UTC()
	k := (now.Year()-anchor.Year())*12 + int(now.Month()) - int(anchor.Month())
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

// RollGrantTraffic 把本期已结束的授权流量清零、推到下一期；清零前已用满（节点被停）的，提交后通知名单让它恢复。返回清了几条。
// 锁序：只锁授权行（SKIP LOCKED，正被扣量锁着的这一轮跳过），不锁订阅与配额。
func (s *Service) RollGrantTraffic(ctx context.Context) (int, error) {
	var n int
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		now := s.clock()
		due, err := s.repo.LockDueGrantTraffic(ctx, now, grantRollBatch)
		if err != nil {
			return subErr(err)
		}
		var resumed []uuid.UUID
		for _, d := range due {
			if err := s.repo.ResetGrantTraffic(ctx, d.ID, nextGrantTrafficEnd(d.Anchor, now), now); err != nil {
				return subErr(err)
			}
			if d.Full && d.SubscriptionID != nil {
				resumed = append(resumed, *d.SubscriptionID)
			}
		}
		n = len(due)
		s.notifyRosterBatch(ctx, sortedUniqueIDs(resumed))
		return nil
	})
	return n, err
}
