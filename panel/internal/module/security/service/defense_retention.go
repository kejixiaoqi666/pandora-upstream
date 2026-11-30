package service

import (
	"context"
	"fmt"
	"time"
)

// 防御上报的保留期（用户 2026-11-09 定：主要数据永久保存，日志类留一年）：小时汇总 365 天；按天汇总 node_defense_daily 与
// 规则历史 node_defense_rules 永久保留；批次号水位 3 天没动就清（进程早已换代，更旧的重发按年龄拒收）。
// 清理仍由 node 的 retention:node 任务按它的 RetentionTables 逐表调（表顺序与任务名不变），防御的三张表委托到这里。
const (
	DefenseHourlyRetentionDays    = 365
	DefenseWatermarkRetentionDays = 3
	// 认证来源回放：机房类来源最近一次出现后留 30 天，回放与启用门禁要看满 30 天的窗口。
	DefenseAuthSourceRetentionDays = 30
)

// RollupDefenseDaily 从小时汇总重算昨天与今天（UTC）的按天汇总；更早的天小时数据不会再变，不重算。返回写了几行。
// 每小时跑一次（任务 node:defense_daily），漏跑几次也只是晚一点，任何一次都能补齐这两天。
func (s *Service) RollupDefenseDaily(ctx context.Context) (int64, error) {
	now := s.clock().UTC()
	return s.repo.RollupDefenseDaily(ctx, now.AddDate(0, 0, -1), now.Add(time.Hour))
}

// PurgeDefenseRetention 删防御表里过了保留期的一批（最多 batch 行），返回删除行数；不是防御的三张表返回错误。
func (s *Service) PurgeDefenseRetention(ctx context.Context, table string, now time.Time, batch int) (int64, error) {
	switch table {
	case "node_defense_watermarks":
		return s.repo.PurgeDefenseWatermarks(ctx, now.AddDate(0, 0, -DefenseWatermarkRetentionDays), batch)
	case "node_defense_hourly":
		return s.repo.PurgeDefenseHourly(ctx, now.AddDate(0, 0, -DefenseHourlyRetentionDays), batch)
	case "node_defense_auth_sources":
		return s.repo.PurgeAuthSources(ctx, now.AddDate(0, 0, -DefenseAuthSourceRetentionDays), batch)
	default:
		return 0, fmt.Errorf("未知的防御保留期清理表: %s", table)
	}
}
