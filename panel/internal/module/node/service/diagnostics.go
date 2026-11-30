package service

import (
	"context"
	"time"
)

// ServerDiagnostics 分开记录业务状态、观测状态和身份资格，不能合成同一种“离线”。
type ServerDiagnostics struct{ Ready, Stale, Draining, Retired, IdentityLost int64 }

func (s *Service) ServerDiagnostics(ctx context.Context, now time.Time) (ServerDiagnostics, error) {
	r, err := s.repo.ServerDiagnostics(ctx, now, now.Add(-NodeStaleAfter))
	return ServerDiagnostics{Ready: r.Ready, Stale: r.Stale, Draining: r.Draining, Retired: r.Retired, IdentityLost: r.IdentityLost}, err
}
