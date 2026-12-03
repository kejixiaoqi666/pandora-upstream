package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/notify/model"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// SystemAlert 是系统状态里判为不可用的一项：report 在 serve 里每 5 分钟评估一次，不可用的经这里进告警中心。
type SystemAlert struct {
	Component string // 组件代号（如 task_queues）
	Name      string // 中文名
	Message   string // 系统状态页给的原因
	Day       string // UTC 日期 yyyymmdd：同一组件每天一条，持续不可用只加次数
}

// RaiseSystemAlert 记一条「系统组件不可用」进告警中心（级别严重）。只进告警中心、不发 Telegram：
// 系统状态的提醒放在面板里（用户 11-04 定），而且队列停了时群消息本来也发不出去。
// 去重键 "system:<组件>:<日>"：持续不可用只加次数；组件恢复时 ResolveSystemAlerts 把它收口并换掉去重键，同一天再坏会开新的一条。
func (s *Service) RaiseSystemAlert(ctx context.Context, in SystemAlert) error {
	if in.Component == "" || len(in.Day) != 8 {
		return errs.Wrap(errs.Internal, fmt.Errorf("notify: 系统告警参数无效 %q %q", in.Component, in.Day))
	}
	detail := in.Message
	if detail == "" {
		detail = "系统状态把这一项判为不可用"
	}
	alert := model.AdminAlert{
		Source: AlertSourceSystem, Severity: AlertCritical,
		DedupKey: "system:" + in.Component + ":" + in.Day,
		Title:    "系统组件不可用：" + in.Name,
		Detail:   detail,
		Advice:   "到仪表盘「系统状态」看这一项的读数；恢复后这条不会自己关，确认即可。",
	}
	return s.tx.Do(ctx, func(ctx context.Context) error { return s.raiseAlert(ctx, alert) })
}

// ResolveSystemAlerts 这些组件恢复了：把它们还没收口的系统告警自动收口（标确认、正文加「已自动恢复」、去重键换掉），返回条数。
// 系统动作，不写审计；有变动才推 alerts.changed。组件代号为空时什么都不做。
func (s *Service) ResolveSystemAlerts(ctx context.Context, components []string) (int, error) {
	if len(components) == 0 {
		return 0, nil
	}
	var n int
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		var err error
		if n, err = s.store.ResolveSystemAlerts(ctx, components, s.now()); err != nil || n == 0 {
			return err
		}
		s.rt.Changed(ctx, realtime.TopicAlerts, rtTableAlerts, realtime.OpUpdate, uuid.Nil, nil)
		return nil
	})
	return n, err
}

// RaiseRetentionBacklog 记一条「保留期清理跟不上」进告警中心（级别警告，只进告警中心）：jobs 的 BacklogMiddleware
// 在某个清理任务连续 days 天都删到批数上限时调。去重键 "retention_backlog:<任务>:<日>"：每天一条，持续跟不上只加次数。
func (s *Service) RaiseRetentionBacklog(ctx context.Context, task string, days int, day string) error {
	if task == "" || len(day) != 8 {
		return errs.Wrap(errs.Internal, fmt.Errorf("notify: 清理积压告警参数无效 %q %q", task, day))
	}
	alert := model.AdminAlert{
		Source: AlertSourceSystem, Severity: AlertWarn,
		DedupKey: "retention_backlog:" + task + ":" + day,
		Title:    "保留期清理跟不上：" + task,
		Detail:   fmt.Sprintf("这个清理任务连续 %d 天都删到了单次的批数上限，过期数据每天删不完，在库里堆积", days),
		Advice:   "看 worker 日志里这个任务每张表删了多少行，找出写入量涨上来的那张表；可以到「数据保留」调短它的保留期，删完一大批后按运维手册「数据整理」回收磁盘。",
	}
	return s.tx.Do(ctx, func(ctx context.Context) error { return s.raiseAlert(ctx, alert) })
}

// RaiseStorageAlert 记一条「工单图片占用过大」进告警中心（级别警告，只进告警中心）。
// 去重键 "storage:ticket_attachments:<日>"：每天一条，持续超标只加次数。day 是 UTC 日期 yyyymmdd。
func (s *Service) RaiseStorageAlert(ctx context.Context, bytes int64, day string) error {
	if len(day) != 8 {
		return errs.Wrap(errs.Internal, fmt.Errorf("notify: 存储告警日期无效 %q", day))
	}
	alert := model.AdminAlert{
		Source: AlertSourceSystem, Severity: AlertWarn,
		DedupKey: "storage:ticket_attachments:" + day,
		Title:    "工单图片占用过大",
		Detail:   fmt.Sprintf("工单图片字节表已占用 %d MB，超过 500 MB 的观测线", bytes>>20),
		Advice:   "图片在关单时删除；占用持续上涨时看是否有大量未关闭的工单，或考虑缩短已解决工单的保留时间。",
	}
	return s.tx.Do(ctx, func(ctx context.Context) error { return s.raiseAlert(ctx, alert) })
}

// RaisePaymentAlert 记一条收款异常进告警中心（级别警告，只进告警中心、不发 Telegram）：payment 遇到渠道退款
// 没法自动处理时调（paymentsvc.Alerter）。去重键由 payment 给（带渠道事件 id，同一条通知只记一次）。在调用方事务里调。
func (s *Service) RaisePaymentAlert(ctx context.Context, a paymentsvc.Alert) error {
	alert := model.AdminAlert{
		Source: AlertSourcePayment, Severity: AlertWarn,
		DedupKey: a.Key, Title: a.Title, Detail: a.Detail, Advice: a.Advice,
	}
	return s.tx.Do(ctx, func(ctx context.Context) error { return s.raiseAlert(ctx, alert) })
}
