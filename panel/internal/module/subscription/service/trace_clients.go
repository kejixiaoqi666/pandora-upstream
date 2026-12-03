package service

import (
	"context"
	"time"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
)

// TraceFetchClients 把时间窗内的拉取日志按客户端家族与返回结果各汇总一次（溯源总览的「客户端」排行）。
func (s *Service) TraceFetchClients(ctx context.Context, since time.Time) (identitysvc.TraceFetchClientSet, error) {
	if since.IsZero() {
		since = s.clock().Add(-24 * time.Hour)
	}
	rows, err := s.repo.TraceClients(ctx, since)
	if err != nil {
		return identitysvc.TraceFetchClientSet{}, subErr(err)
	}
	out := identitysvc.TraceFetchClientSet{Families: []identitysvc.TraceFetchClient{}, Results: []identitysvc.TraceFetchClient{}, Kinds: []identitysvc.TraceFetchClient{}}
	for _, r := range rows {
		row := identitysvc.TraceFetchClient{Key: r.Key, Fetches: r.Fetches, Failures: r.Failures, IPs: r.IPs, Accounts: r.Accounts}
		switch r.Dim {
		case "family":
			out.Families = append(out.Families, row)
		case "kind":
			out.Kinds = append(out.Kinds, row)
		default:
			out.Results = append(out.Results, row)
		}
	}
	return out, nil
}
