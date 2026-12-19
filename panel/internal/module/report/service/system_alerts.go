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

// stallComponents 是不可用时另记一行 warn「业务停转」（code 为组件代号）的几项：后台作业、任务队列、业务指标停了多半是程序的事，
// 报错分组（panel/deploy/error-groups.sh）按日志归类开修复线程（xiaobai 12-12 定补代码监控，根 AGENTS.md「职责划分」）。
// 支付渠道、邮件、Telegram、磁盘、数据库这些是外部服务或机器的事，只进告警中心。走日志不走告警中心表：
// 那张表里有别的告警带来源 IP、打码邮箱，巡检只读账号不给读。
var stallComponents = map[string]bool{"jobs": true, "task_queues": true, "business_activity": true}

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
	"payment_channels":  "支付渠道连通",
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
	"business_activity": "业务指标",
}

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
// 支付渠道的定时连通测试也挂在这一轮上（到点才真测，见 refreshPaymentPings），测完的结果由同一轮的系统状态读到。
func (s *Service) EvaluateSystemAlerts(ctx context.Context) {
	s.refreshPaymentPings(ctx, s.now())
	st, err := s.loadSystemStatus(ctx)
	// serve 停机时 ctx 被取消，探测全读成失败：这一轮读数不可信，整轮跳过（探测自己的超时不算，照常判 down）
	if ctx.Err() != nil {
		return
	}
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
		if stallComponents[c.Key] {
			plog.From(ctx).Warn("业务停转", zap.String("code", c.Key), zap.String("detail", c.Message))
		}
		in := notifysvc.SystemAlert{Component: c.Key, Name: name, Message: c.Message, Day: day}
		if err := s.deps.Notices.RaiseSystemAlert(ctx, in); err != nil {
			plog.From(ctx).Warn("系统告警写入失败", zap.String("component", c.Key), zap.Error(err))
		}
	}
	// 备份的几项单独告警（异地、空间不足没开始、突然变大）不是系统状态里单独的一行，只借系统告警的去重与收口。
	// 异地是可选的：只在配了、且停了或连续几天没传成时有值。读不到备份目录时不报也不收口
	if st.Backup.Readable {
		for _, p := range st.Backup.Problems() {
			if p.Message == "" {
				recovered = append(recovered, p.Key)
				continue
			}
			in := notifysvc.SystemAlert{Component: p.Key, Name: p.Name, Message: p.Message, Day: day}
			if err := s.deps.Notices.RaiseSystemAlert(ctx, in); err != nil {
				plog.From(ctx).Warn("系统告警写入失败", zap.String("component", p.Key), zap.Error(err))
			}
		}
	}
	// 恢复（ok / warn）的组件把它的告警自动收口；unknown 是读不到，不当成恢复
	if _, err := s.deps.Notices.ResolveSystemAlerts(ctx, recovered); err != nil {
		plog.From(ctx).Warn("系统告警自动收口失败", zap.Error(err))
	}
}
