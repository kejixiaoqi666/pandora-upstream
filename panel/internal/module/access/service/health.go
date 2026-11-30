package service

// 记录器健康告警（V-71 切片 4）：节点留证记不全、或者很久没有上报时，给管理员群组排一条提醒。
// 判断只看 access_status（每台服务器最近一份报告带来的计数）：不碰日汇总，也不猜用户行为。

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/access/repo"
)

const (
	// staleAfter：这么久没有收到某台服务器的上报就提醒（节点正常每 5 分钟一个窗口、2 分钟内重发；留足重启与断线的余量）。
	staleAfter = 6 * time.Hour
	// staleGiveUp：超过这么久没上报的当作已下线或已关掉留证，不再提醒（否则退役的服务器会永远响）。
	staleGiveUp = 7 * 24 * time.Hour
)

// Alert 是一条要发给管理员群组的告警。Key 在同一次事件里稳定、事件变了就变，重复评估撞去重键不会重发。
type Alert struct {
	Key    string
	Title  string
	Server string
	Detail string
	Advice string
}

// AlertSender 把告警排给管理员群组（群组不可发时什么都不写，返回 false, nil）。
type AlertSender interface {
	NotifyAdmins(ctx context.Context, a Alert) (bool, error)
}

// ServerNamer 按 id 取服务器名（服务器表归 node 模块）。
type ServerNamer interface {
	ServerNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
}

// UseHealthAlerts 装配健康告警的两个端口。可选：没装配时 EvaluateHealth 什么都不做。
func (s *Service) UseHealthAlerts(sender AlertSender, names ServerNamer) {
	s.alerts, s.names = sender, names
}

// HealthResult 是一轮评估的结果。
type HealthResult struct{ Raised, Sent int }

// EvaluateHealth 跑一轮评估。某一条发送失败不影响其他条，返回第一个错误。
// 访问留证开关关着时节点本就不上报，「很久没上报」不是故障，什么都不评；读开关出错原样返回。
func (s *Service) EvaluateHealth(ctx context.Context) (HealthResult, error) {
	var res HealthResult
	if s.alerts == nil || s.names == nil {
		return res, nil
	}
	if on, err := s.Enabled(ctx); err != nil || !on {
		return res, err
	}
	rows, err := s.repo.StatusRows(ctx)
	if err != nil {
		return res, err
	}
	specs := healthAlerts(rows, s.now().UTC())
	res.Raised = len(specs)
	if len(specs) == 0 {
		return res, nil
	}
	ids := make([]uuid.UUID, 0, len(specs))
	for _, sp := range specs {
		ids = append(ids, sp.serverID)
	}
	names, err := s.names.ServerNames(ctx, ids)
	if err != nil {
		return res, err
	}
	var first error
	for _, sp := range specs {
		a := sp.Alert
		a.Server = names[sp.serverID]
		if a.Server == "" {
			a.Server = sp.serverID.String()[:8]
		}
		sent, err := s.alerts.NotifyAdmins(ctx, a)
		switch {
		case err != nil:
			if first == nil {
				first = err
			}
		case sent:
			res.Sent++
		}
	}
	return res, first
}

type alertSpec struct {
	Alert
	serverID uuid.UUID
}

// healthAlerts 是纯函数：由各服务器的健康行得出此刻成立的告警，按服务器 id 再按类别稳定排序。
func healthAlerts(rows []repo.StatusRow, now time.Time) []alertSpec {
	var out []alertSpec
	for _, r := range rows {
		age := now.Sub(r.ReportedAt)
		who := r.ServerID.String()
		switch {
		case age > staleAfter && age <= staleGiveUp:
			out = append(out, alertSpec{serverID: r.ServerID, Alert: Alert{
				Key:    "access-stale:" + who + ":" + strconv.FormatInt(r.ReportedAt.Unix(), 10),
				Title:  "节点访问留证很久没有上报",
				Detail: fmt.Sprintf("这台服务器最近一次上报是 %s 前（%s）。期间这台节点上的用户访问记录没有进面板。", humanAge(age), r.ReportedAt.UTC().Format("2006-01-02 15:04")),
				Advice: "先看节点是否在线、节点进程有没有重启；节点本地还留着最近 30 天的记录，恢复后会按游标补传，补得上的不会丢。如果这台已不再使用，在后台退役它，过 7 天不再提醒。",
			}})
		case age <= staleAfter && (r.LostDisk > 0 || r.WriteErrors > 0):
			out = append(out, alertSpec{serverID: r.ServerID, Alert: Alert{
				Key:    "access-loss:" + who + ":" + strconv.FormatInt(r.LostDisk, 10) + ":" + strconv.FormatInt(r.WriteErrors, 10),
				Title:  "节点访问留证记不全",
				Detail: fmt.Sprintf("节点自启动以来写盘失败 %d 次、因目录满或写盘失败丢掉的记录约 %d 条；这段时间的访问汇总会偏少（用户页「节点访问」会标出缺口）。", r.WriteErrors, r.LostDisk),
				Advice: "到节点上看 /var/lib/pandora-native 所在磁盘的剩余空间与权限；留证目录默认上限 2 GiB，满了最旧的窗口会改记缺口。",
			}})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].serverID != out[j].serverID {
			return out[i].serverID.String() < out[j].serverID.String()
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func humanAge(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%d 天", int(d.Hours()/24))
	}
	return fmt.Sprintf("%d 小时", int(d.Hours()))
}

// Issue 是此刻成立的一条记录器健康问题，给后台仪表盘「系统状态」卡显示（不发外部通知）。
type Issue struct {
	Stale  bool // 真：很久没上报；假：记不全
	Server string
}

// CurrentIssues 返回此刻成立的健康问题，与 EvaluateHealth 同一套判断（开关关着时没有问题）。名字端口没装配时 Server 退回 id 前 8 位。
func (s *Service) CurrentIssues(ctx context.Context) ([]Issue, error) {
	if on, err := s.Enabled(ctx); err != nil || !on {
		return nil, err
	}
	rows, err := s.repo.StatusRows(ctx)
	if err != nil {
		return nil, err
	}
	specs := healthAlerts(rows, s.now().UTC())
	if len(specs) == 0 {
		return nil, nil
	}
	ids := make([]uuid.UUID, 0, len(specs))
	for _, sp := range specs {
		ids = append(ids, sp.serverID)
	}
	var names map[uuid.UUID]string
	if s.names != nil {
		if names, err = s.names.ServerNames(ctx, ids); err != nil {
			return nil, err
		}
	}
	out := make([]Issue, 0, len(specs))
	for _, sp := range specs {
		name := names[sp.serverID]
		if name == "" {
			name = sp.serverID.String()[:8]
		}
		out = append(out, Issue{Stale: strings.HasPrefix(sp.Key, "access-stale:"), Server: name})
	}
	return out, nil
}
