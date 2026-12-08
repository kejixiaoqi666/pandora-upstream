package service

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// TraceClientReport 是溯源总览的「客户端」排行：拉取日志按客户端家族、按返回结果各汇总一次（对照订阅网关的客户端与返回码统计）。
type TraceClientReport struct {
	Window   string
	Since    time.Time
	Families []TraceFetchClient
	Results  []TraceFetchClient
	// Kinds 是按订阅类型（分销 / 零售）的汇总
	Kinds []TraceFetchClient
}

// TraceClients 返回时间窗内的客户端家族与返回结果汇总；只有统计，没有 IP，不写审计。
// 窗口只收 24h、7d：两组去重计数要把整窗拉取行各排一次序，30 天（约等于整表）在大站会顶到语句超时（见 module-subscription-pull「溯源」的实测）。
func (s *Service) TraceClients(ctx context.Context, window string) (TraceClientReport, error) {
	if _, err := principal(ctx); err != nil {
		return TraceClientReport{}, err
	}
	win, since, err := s.traceWindow(window)
	if err != nil {
		return TraceClientReport{}, err
	}
	if win == TraceWindow30d {
		return TraceClientReport{}, errs.Invalid(map[string]string{"window": "客户端排行最多看 7 天"})
	}
	fetches, err := s.needTraceFetches()
	if err != nil {
		return TraceClientReport{}, err
	}
	set, err := fetches.TraceFetchClients(ctx, since)
	if err != nil {
		return TraceClientReport{}, err
	}
	return TraceClientReport{Window: win, Since: since, Families: set.Families, Results: set.Results, Kinds: set.Kinds}, nil
}
