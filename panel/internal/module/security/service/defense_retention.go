package service

import (
	"context"
	"fmt"
	"time"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// 防御上报的保留期：小时汇总与按天汇总取后台「数据保留」设置（defense_hourly_days 缺省 30 天，guard_rollup_days 缺省 400 天；
// 待拍板第 3、7 项，取代 11-09「主要数据永久保存」）；规则历史 node_defense_rules 永久保留；批次号水位 3 天没动就清（进程早已换代，更旧的重发按年龄拒收）。
// 清理仍由 node 的 retention:node 任务按它的 RetentionTables 逐表调（表顺序与任务名不变），防御的表委托到这里。
const (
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

// UseRetention 接上数据保留设置（启动装配时调用，不并发安全）。
func (s *Service) UseRetention(src settingssvc.RetentionSource) { s.retention = src }

// defenseHourlyDays 是小时汇总现在的保留天数（总览窗口的上限跟着它）；读设置失败按缺省值。
func (s *Service) defenseHourlyDays(ctx context.Context) int {
	r, err := settingssvc.ReadRetention(ctx, s.retention)
	if err != nil {
		r = settingssvc.DefaultRetention()
	}
	return r.Get(settingssvc.RetentionDefenseHourly)
}

// PurgeDefenseRetention 删防御表里过了保留期的一批（最多 batch 行），返回删除行数；不是防御的表返回错误。
func (s *Service) PurgeDefenseRetention(ctx context.Context, table string, now time.Time, batch int) (int64, error) {
	r, err := settingssvc.ReadRetention(ctx, s.retention)
	if err != nil {
		return 0, err
	}
	switch table {
	case "node_defense_watermarks":
		return s.repo.PurgeDefenseWatermarks(ctx, now.AddDate(0, 0, -DefenseWatermarkRetentionDays), batch)
	case "node_defense_hourly":
		return s.repo.PurgeDefenseHourly(ctx, now.AddDate(0, 0, -r.Get(settingssvc.RetentionDefenseHourly)), batch)
	case "node_defense_daily":
		return s.repo.PurgeDefenseDaily(ctx, now.AddDate(0, 0, -r.Get(settingssvc.RetentionGuardRollup)), batch)
	case "node_defense_auth_sources":
		return s.repo.PurgeAuthSources(ctx, now.AddDate(0, 0, -DefenseAuthSourceRetentionDays), batch)
	default:
		return 0, fmt.Errorf("未知的防御保留期清理表: %s", table)
	}
}
