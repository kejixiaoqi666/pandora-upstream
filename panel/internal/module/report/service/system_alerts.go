package service

import (
	"context"
	"time"

	"go.uber.org/zap"

	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 系统状态的不可用项自动进告警中心：serve 里每 5 分钟评估一次（不放 worker：worker 停了正是要报的事）。
// 只报 down；warn 只在系统状态页显示。同一组件每个 UTC 日一条告警，持续不可用只加次数；回到 ok / warn 时自动收口。

// systemAlertEvery 是评估间隔；systemAlertDelay 是启动后第一次评估前等多久（让节点连上、证书缓存建好，免得刚重启就误报）。
const (
	systemAlertEvery = 5 * time.Minute
	systemAlertDelay = time.Minute
)

// componentNames 是告警标题里的组件中文名，与前端 dash/system.ts 的 COMPONENT_NAMES 同名。
var componentNames = map[string]string{
	"postgres":          "PostgreSQL 主库",
	"redis":             "Redis 缓存",
	"node_fabric":       "节点调度",
	"payment_callbacks": "支付回调队列",
	"mail":              "邮件投递",
	"telegram":          "Telegram",
	"sse":               "SSE 推送",
	"backup":            "数据库备份",
	"disk":              "磁盘空间",
	"jobs":              "后台作业",
	"task_queues":       "任务队列",
	"subscription_pull": "订阅拉取",
	"tls_certs":         "域名与证书",
	"node_access":       "节点访问留证",
	"geo_db":            "IP 归属地库",
}

// offsiteAlertKey 是异地备份告警的组件代号：它不是系统状态里单独的一行（归在「数据库备份」里），只借系统告警的去重与收口。
const offsiteAlertKey = "backup_offsite"

// RunSystemAlerts 周期评估系统状态，直到 ctx 结束；只在 serve 里跑。
func (s *Service) RunSystemAlerts(ctx context.Context) {
	timer := time.NewTimer(systemAlertDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		s.EvaluateSystemAlerts(ctx)
		timer.Reset(systemAlertEvery)
	}
}

// EvaluateSystemAlerts 现算一次系统状态（不走 30 秒缓存），把 down 的组件逐个报进告警中心；单项报失败只记日志。
func (s *Service) EvaluateSystemAlerts(ctx context.Context) {
	st, err := s.loadSystemStatus(ctx)
	if err != nil {
		plog.From(ctx).Warn("系统状态评估失败", zap.Error(err))
		return
	}
	day := s.now().UTC().Format("20060102")
	var recovered []string
	for _, c := range st.Components {
		if c.State == StateOK || c.State == StateWarn {
			recovered = append(recovered, c.Key)
		}
		if c.State != StateDown {
			continue
		}
		name := componentNames[c.Key]
		if name == "" {
			name = c.Key
		}
		in := notifysvc.SystemAlert{Component: c.Key, Name: name, Message: c.Message, Day: day}
		if err := s.deps.Notices.RaiseSystemAlert(ctx, in); err != nil {
			plog.From(ctx).Warn("系统告警写入失败", zap.String("component", c.Key), zap.Error(err))
		}
	}
	// 异地备份是可选的：只在配了、且停了或连续几天没传成时报（backupOffsiteAlert）；读不到备份目录时不报也不收口
	if st.Backup.Readable {
		if st.Backup.OffsiteProblem == "" {
			recovered = append(recovered, offsiteAlertKey)
		} else {
			in := notifysvc.SystemAlert{Component: offsiteAlertKey, Name: "异地备份", Message: st.Backup.OffsiteProblem, Day: day}
			if err := s.deps.Notices.RaiseSystemAlert(ctx, in); err != nil {
				plog.From(ctx).Warn("系统告警写入失败", zap.String("component", offsiteAlertKey), zap.Error(err))
			}
		}
	}
	// 恢复（ok / warn）的组件把它的告警自动收口；unknown 是读不到，不当成恢复
	if _, err := s.deps.Notices.ResolveSystemAlerts(ctx, recovered); err != nil {
		plog.From(ctx).Warn("系统告警自动收口失败", zap.Error(err))
	}
}
