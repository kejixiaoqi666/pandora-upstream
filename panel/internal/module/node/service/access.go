package service

// 节点访问留证（特性 access_v1）的会话端：协商、入账、回 ack。入账本身在 access 模块（accesssvc），
// 这里只做会话相关的事——没装配入账端口就不声明 access_v1，节点也就不会发；已声明的流收到上报，入账成功（或上报本身不合规）
// 才回 AccessAck，临时失败不回，节点超时后按同一游标重发，面板按窗口去重。

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"go.uber.org/zap"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// FeatureAccessV1 是「能收访问留证上报」的能力名（Hello.features / Welcome.features）。
const FeatureAccessV1 = "access_v1"

// AccessSink 是 access 模块的入账面；*accesssvc.Service 满足。
type AccessSink interface {
	// Enabled 回答面板现在收不收访问留证（后台开关 security.access_evidence，缺省关）；读开关出错返回错误。
	Enabled(ctx context.Context) (bool, error)
	IngestAccess(ctx context.Context, serverID uuid.UUID, r accesssvc.Report) (skipped int, err error)
}

// UseAccess 装配访问留证的入账端口。可选：没装配（如旧测试装配）就不声明 access_v1，MissingPorts 不算它。
// 装配了也要后台把访问留证打开才声明：关着时节点不上传，面板什么都不收。开关在会话建立时看一次；
// 开关切换提交后，声明结果与新值对不上的会话收到 reconnect 重连、重新协商（RenegotiateAccess），
// 重连之前那段时间里还在发的，由入账一侧按当前开关丢弃（accesssvc.IngestAccess）。
func (s *Service) UseAccess(a AccessSink) { s.access = a }

// AccessBackend 是 SessionBackend 的可选扩展：实现了且装配了入账端口才收访问留证上报。
type AccessBackend interface {
	AccessEnabled(ctx context.Context) bool
	IngestAccess(ctx context.Context, serverID uuid.UUID, r accesssvc.Report) (skipped int, err error)
}

var _ AccessBackend = (*Service)(nil)

// AccessEnabled 实现 AccessBackend，只给建流协商用：入账端口装配了，而且后台开着访问留证。
// 读开关出错按「声明」处理：每一份上报进来时入账一侧还会再判一次开关，关着就丢；反过来按「不声明」的话，
// 这条流在下次重连之前都不会上传（面板重启时所有节点同时建流，读一次失败就是整批）。
func (s *Service) AccessEnabled(ctx context.Context) bool {
	if s.access == nil {
		return false
	}
	on, err := s.access.Enabled(ctx)
	if err != nil {
		plog.From(ctx).Warn("建流时读访问留证开关失败，先按开着声明 access_v1，入账时再判", zap.Error(err))
		return true
	}
	return on
}

// RenegotiateAccess 在访问留证开关切换提交后调（app 层接 settings 的开关监听）：让声明结果与新值对不上的在途会话重连。
// 没装配会话管理（worker、测试）时什么也不做。
func (s *Service) RenegotiateAccess(enabled bool) {
	if s.sessions != nil {
		s.sessions.RenegotiateAccess(enabled)
	}
}

// IngestAccess 实现 AccessBackend：转给 access 模块。
func (s *Service) IngestAccess(ctx context.Context, serverID uuid.UUID, r accesssvc.Report) (int, error) {
	if s.access == nil {
		return 0, errors.New("node: 访问留证入账端口未装配")
	}
	return s.access.IngestAccess(ctx, serverID, r)
}

// HandleAccess 入账一份访问留证上报并回 ack。没协商 access_v1 的流发来的忽略（不该发）。
func (s *Session) HandleAccess(ctx context.Context, reportID string, r accesssvc.Report) {
	be, ok := s.m.b.(AccessBackend)
	if !ok || !s.accessV1 {
		return
	}
	skipped, err := be.IngestAccess(ctx, s.serverID, r)
	switch {
	case err == nil:
		if skipped > 0 {
			s.log(ctx).Warn("访问留证上报里有不合规的桶，已跳过", zap.Int("skipped", skipped), zap.String("report_id", reportID))
		}
	case errors.Is(err, accesssvc.ErrReportInvalid):
		s.log(ctx).Warn("访问留证上报不合规，丢弃并回 ack", zap.String("report_id", reportID))
	default:
		s.log(ctx).Error("记录访问留证失败，不回 ack，节点会重发", zap.Error(err), zap.String("report_id", reportID))
		return
	}
	s.enqueue(Outbound{Kind: OutAccessAck, ReportID: reportID})
}

// ServerNames 按 id 取服务器名（未删除的；找不到的不在结果里）。访问留证的健康告警用它把服务器 id 写成人看得懂的名字。
func (s *Service) ServerNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := s.repo.ServersByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out, nil
}
