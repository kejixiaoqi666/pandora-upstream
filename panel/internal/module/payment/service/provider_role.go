package service

import (
	"context"
	"strings"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/payment/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func supportsRoutingRole(methods []string, defaultMethod string) bool {
	for _, method := range providerMethods(providerRecord{Methods: methods, DefaultMethod: defaultMethod}, true) {
		switch method {
		case "alipay", "wxpay", "wechat":
			return true
		}
	}
	return false
}

// SetProviderRoutingRole 只改路由角色，不改变启用和收新单开关。
func (s *Service) SetProviderRoutingRole(ctx context.Context, code, role string) error {
	switch role {
	case "primary", "normal", "backup":
	default:
		return errs.Invalid(map[string]string{"routing_role": "请选择主收、普通或备用"})
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		if role == "primary" {
			if err := s.repo.LockProviderBatch(ctx); err != nil {
				return err
			}
		}
		p, ok, err := s.repo.LockProviderByCode(ctx, strings.TrimSpace(code))
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		if p.DeletedAt != nil {
			return ErrProviderDeleted
		}
		if role != "normal" && !supportsRoutingRole(p.Methods, p.DefaultMethod) {
			return errs.Invalid(map[string]string{"routing_role": "只有支持支付宝或微信支付的渠道可设为主收或备用"})
		}
		if p.RoutingRole == role {
			return nil
		}
		if role == "primary" {
			old, found, err := s.repo.LockPrimaryProvider(ctx)
			if err != nil {
				return err
			}
			if found {
				if err := s.writeRoutingRole(ctx, old, "normal"); err != nil {
					return err
				}
			}
		}
		return s.writeRoutingRole(ctx, p, role)
	})
}

func (s *Service) writeRoutingRole(ctx context.Context, p model.Provider, role string) error {
	after := map[string]any{"routing_role": role}
	if _, err := s.repo.UpdateProviderFields(ctx, p.ID, after); err != nil {
		return err
	}
	return s.audit.Write(ctx, auditsvc.Event{
		Action: "payment_provider.routing_role", ResourceType: "payment_provider", ResourceID: &p.ID,
		Data: map[string]any{"before": map[string]any{"routing_role": p.RoutingRole}, "after": after},
	})
}
