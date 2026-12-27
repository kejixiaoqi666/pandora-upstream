// 数据保留（retention 组）：各类遥测与日志留多少天，外加「每周一份全量备份」的开关。
// 缺省值是合并待拍板清单第 1–9、11 项的定案；每项有上下限，下限不低于库里清理函数的最后一道闸（迁移 00200）。
// 读的一方是各模块每天一次的保留期清理（现查库，改了下一次清理即生效）与备份脚本（backup-postgres.sh 直接读 settings 行）。
// 账本、订单、支付、订阅事件不在这里：业务留痕不提供删除。
package service

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	// KeyBackupWeeklyFull 是「每周一份全量备份」（bool，缺省 false）。备份脚本 backup-postgres.sh 以超级用户直接读这一行，
	// 改键名要同时改脚本（backup-scripts_mock_test.sh 核对两边一致）。
	KeyBackupWeeklyFull  = "retention.backup_weekly_full"
	auditRetentionChange = "settings.retention_updated"
)

// RetentionItem 是一项保留期：键、请求与响应里的字段名、缺省与上下限（天），以及它管的表（给后台页面算占用）。
type RetentionItem struct {
	Key     string
	Field   string
	Default int
	Min     int
	Max     int
	Tables  []string
}

// RetentionItems 是全部保留期，后台页面按这个顺序显示（前端 system/retention.ts 的 RETENTION_LABELS 同序，上下限由接口给）。
var RetentionItems = []RetentionItem{
	// 流量明细：上报留档（原文 3 天后已清空，剩下的行只用来去重与统计上报质量；有问题的上报库函数另留满 31 天）
	{"retention.traffic_reports_days", "traffic_reports_days", 7, 3, 31, []string{"node_traffic_reports"}},
	// 节点 × 订阅按小时（之后并成每天一行）
	{"retention.user_traffic_hourly_days", "user_traffic_hourly_days", 8, 2, 63, nil},
	// 节点 × 订阅按天（整份留多久）
	{"retention.user_traffic_daily_days", "user_traffic_daily_days", 90, 30, 400, []string{"node_user_traffic_hourly"}},
	// 流量汇总：节点每小时、每订阅每天、链式成员每小时
	{"retention.traffic_rollup_days", "traffic_rollup_days", 400, 90, 800, []string{"node_traffic_hourly", "subscription_usage_daily", "chain_member_usage_hourly"}},
	// 订阅拉取日志
	{"retention.fetch_log_days", "fetch_log_days", 31, 7, 90, []string{"subscription_fetch_log"}},
	// 访问留证明细（逐行、打包、中转、缺口、网站汇总）
	{"retention.access_days", "access_days", 90, 7, 180, []string{"access_daily", "access_packed_daily", "access_relay_daily", "access_gaps", "access_site_daily"}},
	// 设备与来源画像、在线来源
	{"retention.profile_days", "profile_days", 31, 7, 90, []string{"node_usage_daily", "node_alive_ips"}},
	// 风控事件（拦截、探测）
	{"retention.guard_events_days", "guard_events_days", 30, 7, 90, []string{"guard_events", "guard_probe_daily"}},
	// 节点防御小时统计（下限 30：来源画像与回放按 30 天窗口读它）
	{"retention.defense_hourly_days", "defense_hourly_days", 30, 30, 365, []string{"node_defense_hourly"}},
	// 风控与防御的每天、每小时汇总，导入的网关历史
	{"retention.guard_rollup_days", "guard_rollup_days", 400, 90, 800, []string{"guard_hourly", "guard_pull_daily", "node_defense_daily", "guard_gateway_history"}},
	// 通知与投递（投递记录、站内信、Webhook 投递）
	{"retention.delivery_days", "delivery_days", 90, 30, 400, []string{"notification_deliveries", "notification_inbox", "plugin_hook_deliveries"}},
	// 机器指标（1 天以后降采样）
	{"retention.metrics_days", "metrics_days", 31, 7, 90, []string{"node_metrics"}},
	// 审计（登录、登出之外）
	{"retention.audit_days", "audit_days", 400, 180, 1825, []string{"audit_events"}},
	// 审计里的登录、登出
	{"retention.audit_session_days", "audit_session_days", 90, 30, 400, nil},
	// 用户端站内行为事件（下限 30：续费要看到期前 7 天到到期后 14 天，注册要看之后 30 天）
	{"retention.behavior_days", "behavior_days", 90, 30, 400, []string{"behavior_events"}},
}

// Retention 是数据保留设置：Days 以 RetentionItem.Field 为键，WeeklyFullBackup 是每周全量备份的开关。
type Retention struct {
	Days             map[string]int
	WeeklyFullBackup bool
}

// Get 取一项的天数（字段名必须在 RetentionItems 里，否则 panic：调用方写错了字段名是程序错误）。
func (r Retention) Get(field string) int {
	v, ok := r.Days[field]
	if !ok {
		panic(fmt.Sprintf("settings: 未知的保留期字段 %q", field))
	}
	return v
}

// 各模块读保留期用的字段名（与 RetentionItems 的 Field 一致）。
const (
	RetentionTrafficReports    = "traffic_reports_days"
	RetentionUserTrafficHourly = "user_traffic_hourly_days"
	RetentionUserTrafficDaily  = "user_traffic_daily_days"
	RetentionTrafficRollup     = "traffic_rollup_days"
	RetentionFetchLog          = "fetch_log_days"
	RetentionAccess            = "access_days"
	RetentionProfile           = "profile_days"
	RetentionGuardEvents       = "guard_events_days"
	RetentionDefenseHourly     = "defense_hourly_days"
	RetentionGuardRollup       = "guard_rollup_days"
	RetentionDelivery          = "delivery_days"
	RetentionMetrics           = "metrics_days"
	RetentionAudit             = "audit_days"
	RetentionAuditSession      = "audit_session_days"
	RetentionBehavior          = "behavior_days"
)

// DefaultRetention 是全部缺省值（没装 settings 的单测与没有设置行时用）。
func DefaultRetention() Retention {
	r := Retention{Days: make(map[string]int, len(RetentionItems))}
	for _, it := range RetentionItems {
		r.Days[it.Field] = it.Default
	}
	return r
}

func retentionKeys() []string {
	keys := make([]string, 0, len(RetentionItems)+1)
	for _, it := range RetentionItems {
		keys = append(keys, it.Key)
	}
	return append(keys, KeyBackupWeeklyFull)
}

// Retention 读数据保留设置。库里的值解不开或越界时按缺省值并记 Warn：保留期清理每天都要跑，不因一行坏值停掉。
func (s *Service) Retention(ctx context.Context) (Retention, error) {
	vals, err := s.store.Values(ctx, retentionKeys())
	if err != nil {
		return Retention{}, err
	}
	return decodeRetention(ctx, vals), nil
}

func decodeRetention(ctx context.Context, vals map[string]json.RawMessage) Retention {
	r := Retention{Days: make(map[string]int, len(RetentionItems))}
	for _, it := range RetentionItems {
		r.Days[it.Field] = decodePurchaseItem(ctx, vals, it.Key, it.Default, func(n int) bool { return n >= it.Min && n <= it.Max })
	}
	r.WeeklyFullBackup = decodePurchaseItem(ctx, vals, KeyBackupWeeklyFull, false, func(bool) bool { return true })
	return r
}

// ValidateRetention 校验每项在上下限内，且「按小时」不长于「按天」、登录登出不长于审计。
// fields 的键是请求里的位置 days.<字段名>（请求体是 {"days": {...}, "weekly_full_backup": …}）。
func ValidateRetention(r Retention) error {
	fields := map[string]string{}
	for _, it := range RetentionItems {
		v, ok := r.Days[it.Field]
		if !ok {
			fields["days."+it.Field] = "必填"
			continue
		}
		if v < it.Min || v > it.Max {
			fields["days."+it.Field] = fmt.Sprintf("要在 %d 到 %d 天之间", it.Min, it.Max)
		}
	}
	if len(fields) == 0 {
		if r.Days[RetentionUserTrafficHourly] > r.Days[RetentionUserTrafficDaily] {
			fields["days."+RetentionUserTrafficHourly] = "按小时的不能比按天的留得久"
		}
		if r.Days[RetentionAuditSession] > r.Days[RetentionAudit] {
			fields["days."+RetentionAuditSession] = "登录登出不能比其余审计留得久"
		}
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	return nil
}

// SetRetention 在锁住本组各行的事务里整份写入；有改动才写 settings.retention_updated 审计。
func (s *Service) SetRetention(ctx context.Context, v Retention) error {
	if err := ValidateRetention(v); err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		vals, err := s.store.LockValues(ctx, retentionKeys())
		if err != nil {
			return err
		}
		old := decodeRetention(ctx, vals)
		changes, b, a := diff(retentionMap(old), retentionMap(v))
		if len(changes) == 0 {
			return nil
		}
		if err := s.writeChanges(ctx, changes); err != nil {
			return err
		}
		return s.writeAudit(ctx, auditRetentionChange, auditResourceSettings, map[string]any{
			"group":  "retention",
			"before": b,
			"after":  a,
		})
	})
}

func retentionMap(r Retention) map[string]any {
	m := make(map[string]any, len(RetentionItems)+1)
	for _, it := range RetentionItems {
		m[it.Key] = r.Days[it.Field]
	}
	m[KeyBackupWeeklyFull] = r.WeeklyFullBackup
	return m
}

// RetentionSource 是保留期的读取面（*Service 实现它）；各模块在自己的 service 里经 UseRetention 注入。
type RetentionSource interface {
	Retention(ctx context.Context) (Retention, error)
}

// ReadRetention 读保留期；src 为 nil（单测里没装配）时给缺省值。读失败原样返回：保留期清理拿不到设置就不删，等下一轮。
func ReadRetention(ctx context.Context, src RetentionSource) (Retention, error) {
	if src == nil {
		return DefaultRetention(), nil
	}
	return src.Retention(ctx)
}
