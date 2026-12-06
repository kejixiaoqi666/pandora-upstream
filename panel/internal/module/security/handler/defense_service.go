package handler

// 节点防御（/v1/node-defense/…，2026-11-12 批 4.5b 从 node 迁入，路径、JSON、幂等作用域不变）用到的 service 方法。

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
)

// DefenseService 是节点防御接口用到的 service 方法。
type DefenseService interface {
	DefenseOverview(ctx context.Context, hours int) (service.DefenseOverviewView, error)
	DefenseSettings(ctx context.Context) (service.DefenseSettings, error)
	UpdateDefenseSettings(ctx context.Context, in service.DefenseSettingsInput) (service.DefenseSettings, error)
	DomesticDatacenterReplay(ctx context.Context) (service.ReplayReport, error)
	ExemptionOverview(ctx context.Context) (service.ExemptionOverview, error)
	CreateExemption(ctx context.Context, in service.DefenseExemptionInput) (service.Exemption, error)
	CreateExemptionHost(ctx context.Context, in service.DefenseExemptionInput) (service.ExemptionHost, error)
	DeleteExemption(ctx context.Context, id uuid.UUID, note string) error
	CreateOwnSource(ctx context.Context, prefix, note string) (service.OwnSource, error)
	DeleteOwnSource(ctx context.Context, id uuid.UUID, note string) error
	DefenseRulesOverview(ctx context.Context) (service.RulesOverview, error)
	CreateDefenseRule(ctx context.Context, in service.DefenseRuleInput) (service.DefenseRule, error)
	ConfirmDefenseRule(ctx context.Context, id int64, ttl time.Duration, note string) (service.DefenseRule, error)
	RevokeDefenseRule(ctx context.Context, id int64, note string) error
	UpdateDefensePolicyCN(ctx context.Context, mode, note string, ack service.EnforceAck) (service.DefensePolicy, error)
	UpdateDefensePolicyGreylist(ctx context.Context, mode, note string) (service.DefensePolicy, error)
	DefenseGroupSettings(ctx context.Context) ([]service.DefenseGroupSettings, error)
	UpsertDefenseGroupSettings(ctx context.Context, in service.DefenseGroupInput) (service.DefenseGroupSettings, error)
	DeleteDefenseGroupSettings(ctx context.Context, poolID uuid.UUID, note string) error
	IPIntelSummary(ctx context.Context, days int) (service.IPIntelSummaryView, error)
	IPIntelSources(ctx context.Context, f service.IPIntelFilter) (service.IPIntelSourcesView, error)
	IPIntelTop(ctx context.Context, days int) (service.IPIntelTopView, error)
}
