package service

import (
	"context"
	"net/mail"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 内鬼名单的类型。
const (
	InsiderEmail = "email"
	InsiderIP    = "ip"
)

// ActionInsiderAdd 是加内鬼名单的审计动作。名单只增不删（库里触发器拒绝改与删），所以没有删除动作。
const ActionInsiderAdd = "guard.insider.add"

const (
	maxInsidersPerRequest = 1000
	maxInsiderLabelRunes  = 100
)

// Insider 是内鬼名单的一条。
type Insider struct {
	ID        uuid.UUID
	Kind      string
	Value     string
	Label     string
	Note      string
	CreatedAt time.Time
}

// InsiderFilter 是内鬼名单的筛选。
type InsiderFilter struct {
	Kind, Q       string
	Limit, Offset int
}

// InsiderCounts 是整张名单的邮箱数与 IP 数。
type InsiderCounts struct{ Emails, IPs int64 }

// InsiderEntry 是要加的一条：类型、值、来源标签（如「内鬼账号」）。
type InsiderEntry struct{ Kind, Value, Label string }

// AddInsidersInput 是批量加内鬼名单；Reason 选填（≤200 字），写进审计。
type AddInsidersInput struct {
	Entries      []InsiderEntry
	Note, Reason string
}

// AddInsidersResult 是加名单的结果：新增几条、已存在跳过几条、写错了的值（原样回给界面）。
type AddInsidersResult struct {
	Added, Existing int
	Invalid         []string
}

// NormalizeInsiderValue 规整一条值：邮箱小写并要求形如 a@b；IP 只收单个地址（网段不收，名单记的是具体来源）。
func NormalizeInsiderValue(kind, raw string) (string, bool) {
	v := strings.TrimSpace(raw)
	switch kind {
	case InsiderEmail:
		v = strings.ToLower(v)
		a, err := mail.ParseAddress(v)
		if err != nil || a.Address != v || len(v) > 254 {
			return "", false
		}
		return v, true
	case InsiderIP:
		a, err := netip.ParseAddr(v)
		if err != nil {
			return "", false
		}
		return a.Unmap().String(), true
	}
	return "", false
}

// ListInsiders 分页列内鬼名单，并带整张名单的条数。
func (s *Service) ListInsiders(ctx context.Context, f InsiderFilter) ([]Insider, int64, InsiderCounts, error) {
	rows, total, err := s.repo.ListInsiders(ctx, repo.InsiderFilter{Kind: f.Kind, Q: strings.TrimSpace(f.Q), Limit: f.Limit, Offset: f.Offset})
	if err != nil {
		return nil, 0, InsiderCounts{}, err
	}
	c, err := s.repo.CountInsiders(ctx)
	if err != nil {
		return nil, 0, InsiderCounts{}, err
	}
	out := make([]Insider, 0, len(rows))
	for _, r := range rows {
		out = append(out, Insider{ID: r.ID, Kind: r.Kind, Value: r.Value, Label: r.Label, Note: r.Note, CreatedAt: r.CreatedAt})
	}
	return out, total, InsiderCounts(c), nil
}

// AddInsiders 批量加内鬼名单，只增不删。名单不参与任何防御判定，所以不用刷新快照。
func (s *Service) AddInsiders(ctx context.Context, in AddInsidersInput) (AddInsidersResult, error) {
	fields := map[string]string{}
	if len(in.Entries) == 0 || len(in.Entries) > maxInsidersPerRequest {
		fields["entries"] = "一次填 1 到 1000 条"
	}
	if len([]rune(in.Note)) > 200 {
		fields["note"] = "备注最多 200 个字"
	}
	reason, rerr := requireReason(in.Reason)
	if rerr != nil {
		fields["reason"] = rerr.Fields["reason"]
	}
	if len(fields) > 0 {
		return AddInsidersResult{}, errs.Invalid(fields)
	}
	var creator *uuid.UUID
	if p, ok := authn.From(ctx); ok {
		id := p.UserID
		creator = &id
	}
	type key struct{ kind, value string }
	seen := map[key]bool{}
	rows := make([]model.Insider, 0, len(in.Entries))
	var res AddInsidersResult
	for _, e := range in.Entries {
		if strings.TrimSpace(e.Value) == "" {
			continue
		}
		v, ok := NormalizeInsiderValue(e.Kind, e.Value)
		if !ok {
			res.Invalid = append(res.Invalid, strings.TrimSpace(e.Value))
			continue
		}
		label := strings.TrimSpace(e.Label)
		if len([]rune(label)) > maxInsiderLabelRunes {
			label = string([]rune(label)[:maxInsiderLabelRunes])
		}
		k := key{e.Kind, v}
		if seen[k] {
			continue
		}
		seen[k] = true
		rows = append(rows, model.Insider{Kind: e.Kind, Value: v, Label: label, Note: strings.TrimSpace(in.Note), CreatedBy: creator})
	}
	if len(res.Invalid) > 0 && len(rows) == 0 {
		return res, errs.Invalid(map[string]string{"entries": "没有一条能识别：邮箱写完整地址，IP 写单个地址"})
	}
	// 登记与审计同一个事务：审计写不进去，登记也不落库
	if err := s.inTx(ctx, func(ctx context.Context) error {
		added, err := s.repo.InsertInsiders(ctx, rows)
		if err != nil {
			return err
		}
		res.Added = int(added)
		res.Existing = len(rows) - res.Added
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionInsiderAdd, ResourceType: "guard_insider", Data: map[string]any{
			"added": res.Added, "existing": res.Existing, "invalid": len(res.Invalid), "reason": reason,
		}})
	}); err != nil {
		return AddInsidersResult{}, err
	}
	return res, nil
}
