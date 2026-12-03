package service

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Registration 是一条注册记录：账号、注册时的来源 IP（解封后的明文，解不开为空）、时间与同 IP 注册的账号数。
type Registration struct {
	UserID uuid.UUID
	IP     string
	At     time.Time
	// SameIP 是在这个来源 IP 上注册过的账号数（审计保留期内，含本人）；达到 SharedEgressRegistrations 是共用出口
	SameIP int
}

// RegistrationScanMax 是一次最多读的注册记录数；超过时只看最新的这些，调用方据此标「只看了最近 N 条」。
const RegistrationScanMax = 20000

// Registrations 取 since 之后的注册记录（新的在前，最多 RegistrationScanMax 条），给 identity 的境外注册观察用。
func (s *Service) Registrations(ctx context.Context, since time.Time) ([]Registration, error) {
	rows, err := s.repo.Registrations(ctx, since, RegistrationScanMax)
	if err != nil {
		return nil, err
	}
	out := make([]Registration, 0, len(rows))
	for _, r := range rows {
		out = append(out, Registration{UserID: r.ActorID, IP: s.openIP(r.IPEnc), At: r.OccurredAt, SameIP: r.SameIP})
	}
	return out, nil
}
