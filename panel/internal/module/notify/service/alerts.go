package service

// 后台告警中心（迁移 00126，00133 加系统组件）：节点防御、订阅防御、访问记录健康、数据巡检、系统组件不可用五类告警都经这里，
// 先落 admin_alerts（不管 Telegram 管理员群组配没配），同一去重键再触发只加次数；再照旧排 Telegram 群消息。
// 管理员在后台确认后不再算待处理。写在调用方事务里（s.tx.Do 加入）。

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/notify/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// 告警来源，与库里 admin_alerts.source 的 CHECK 同值。
const (
	AlertSourceNodeDefense = "node_defense"
	AlertSourceSubDefense  = "sub_defense"
	AlertSourceAccess      = "access"
	AlertSourceIntegrity   = "integrity"
	AlertSourceSystem      = "system"
	AlertSourcePayment     = "payment"
)

// 告警级别，与库里 admin_alerts.severity 的 CHECK 同值。
const (
	AlertInfo     = "info"
	AlertWarn     = "warn"
	AlertCritical = "critical"
)

// AlertRetentionDays 是告警的保留期：最近一次触发早于它的整条删掉（产品定，比投递记录长，够回看半年）。
const AlertRetentionDays = 180

const (
	alertAuditAcked    = "alert.acked"
	alertAuditAckedAll = "alert.acked_all"
	alertResourceType  = "admin_alert"
	rtTableAlerts      = "admin_alerts"
	alertTitleMax      = 120
)

// alertStore 是告警表的读写；*repo.Repo 实现它。
type alertStore interface {
	RaiseAlert(ctx context.Context, a model.AdminAlert) (id uuid.UUID, inserted bool, err error)
	ListAlerts(ctx context.Context, openOnly bool, limit, offset int) ([]model.AdminAlert, int64, error)
	CountOpenAlerts(ctx context.Context) (int64, error)
	AckAlert(ctx context.Context, id uuid.UUID, at time.Time) (a model.AdminAlert, found, changed bool, err error)
	AckAllAlerts(ctx context.Context, at time.Time) (int, error)
	ResolveSystemAlerts(ctx context.Context, components []string, at time.Time) (int, error)
	PurgeAlerts(ctx context.Context, before time.Time, batch int) (int, error)
}

// AlertView 是后台看到的一条告警。
type AlertView struct {
	ID       uuid.UUID
	Source   string
	Severity string
	Title    string
	Server   string
	Detail   string
	Advice   string
	// Trace 是「溯源」链接的查询串（如 account=<用户 id>），空 = 没有链接
	Trace   string
	Hits    int
	FirstAt time.Time
	LastAt  time.Time
	AckedAt *time.Time
}

// AlertPage 是一页告警与计数：Total 是符合筛选的条数，Open 是全部没确认的条数（工作台徽标用）。
type AlertPage struct {
	Items []AlertView
	Total int64
	Open  int64
}

// raiseAlert 落一条告警（新的或加次数），提交后推 alerts.changed。在调用方事务里调。
func (s *Service) raiseAlert(ctx context.Context, a model.AdminAlert) error {
	if !validSource(a.Source) || !validSeverity(a.Severity) || a.DedupKey == "" {
		return errs.Wrap(errs.Internal, fmt.Errorf("notify: 告警参数无效 %q %q %q", a.Source, a.Severity, a.DedupKey))
	}
	a.Title = clipRunes(a.Title, alertTitleMax)
	a.Server = clipRunes(a.Server, defenseAlertServerMax)
	a.Detail = clipRunes(a.Detail, defenseAlertDetailMax)
	a.Advice = clipRunes(a.Advice, defenseAlertAdviceMax)
	id, _, err := s.store.RaiseAlert(ctx, a)
	if err != nil {
		return err
	}
	s.rt.Changed(ctx, realtime.TopicAlerts, rtTableAlerts, realtime.OpUpdate, id, nil)
	return nil
}

func validSource(v string) bool {
	switch v {
	case AlertSourceNodeDefense, AlertSourceSubDefense, AlertSourceAccess, AlertSourceIntegrity, AlertSourceSystem, AlertSourcePayment:
		return true
	}
	return false
}

func validSeverity(v string) bool {
	return v == AlertInfo || v == AlertWarn || v == AlertCritical
}

// ListAlerts 后台告警列表：openOnly 只看没确认的，按最近一次触发倒序。
func (s *Service) ListAlerts(ctx context.Context, openOnly bool, limit, offset int) (AlertPage, error) {
	rows, total, err := s.store.ListAlerts(ctx, openOnly, limit, offset)
	if err != nil {
		return AlertPage{}, err
	}
	open := total
	if !openOnly {
		if open, err = s.store.CountOpenAlerts(ctx); err != nil {
			return AlertPage{}, err
		}
	}
	out := AlertPage{Items: make([]AlertView, 0, len(rows)), Total: total, Open: open}
	for _, r := range rows {
		out.Items = append(out.Items, alertView(r))
	}
	return out, nil
}

func alertView(r model.AdminAlert) AlertView {
	return AlertView{ID: r.ID, Source: r.Source, Severity: r.Severity, Title: r.Title, Server: r.Server, Detail: r.Detail,
		Advice: r.Advice, Trace: r.Trace, Hits: r.Hits, FirstAt: r.FirstAt, LastAt: r.LastAt, AckedAt: r.AckedAt}
}

// traceOf 只认两种溯源查询串：account=<用户 id>、ip=<地址>（与后台 #/security/todo/trace 的参数同口径），其余一律清空，
// 免得调用方把任意文字写进链接。
func traceOf(q string) string {
	k, v, ok := strings.Cut(q, "=")
	if !ok {
		return ""
	}
	switch k {
	case "account":
		if id, err := uuid.Parse(v); err == nil {
			return "account=" + id.String()
		}
	case "ip":
		if a, err := netip.ParseAddr(v); err == nil {
			return "ip=" + a.Unmap().String()
		}
	}
	return ""
}

// AckAlert 确认一条告警（写审计）；不存在回 404，早已确认的照样成功、不再写审计。
func (s *Service) AckAlert(ctx context.Context, id uuid.UUID) (AlertView, error) {
	var out AlertView
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		a, found, changed, err := s.store.AckAlert(ctx, id, s.now())
		if err != nil {
			return err
		}
		if !found {
			return errs.New(errs.NotFound)
		}
		out = alertView(a)
		if !changed {
			return nil
		}
		s.rt.Changed(ctx, realtime.TopicAlerts, rtTableAlerts, realtime.OpUpdate, id, nil)
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       alertAuditAcked,
			ResourceType: alertResourceType,
			ResourceID:   &id,
			Data:         map[string]any{"source": a.Source, "severity": a.Severity, "title": a.Title, "hits": a.Hits},
		})
	})
	return out, err
}

// AckAllAlerts 一次确认全部没确认的告警（写一条审计），返回条数；没有可确认的不写审计。
func (s *Service) AckAllAlerts(ctx context.Context) (int, error) {
	var n int
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		var err error
		if n, err = s.store.AckAllAlerts(ctx, s.now()); err != nil || n == 0 {
			return err
		}
		s.rt.Changed(ctx, realtime.TopicAlerts, rtTableAlerts, realtime.OpUpdate, uuid.Nil, nil)
		return s.audit.Write(ctx, auditsvc.Event{Action: alertAuditAckedAll, ResourceType: alertResourceType, Data: map[string]any{"count": n}})
	})
	return n, err
}

// PurgeAlerts 删最近一次触发早于 before 的告警（retention:notify）。
func (s *Service) PurgeAlerts(ctx context.Context, before time.Time, batch int) (int, error) {
	return s.store.PurgeAlerts(ctx, before, batch)
}

// alertSourceOf 把调用方给的来源归一；空串按节点防御算（DefenseAlert 最早只有节点防御在用）。
func alertSourceOf(v string) string {
	if v = strings.TrimSpace(v); v == "" {
		return AlertSourceNodeDefense
	}
	return v
}

// alertSeverityOf 同上，空串按警告算。
func alertSeverityOf(v string) string {
	if v = strings.TrimSpace(v); v == "" {
		return AlertWarn
	}
	return v
}
