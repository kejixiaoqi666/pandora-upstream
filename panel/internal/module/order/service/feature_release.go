package service

import (
	"context"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// 发布开关（settings 的 release.*）：独立节点与流量加油包卖不卖看它。迁移 00210 按当时库里是否已经在用来种，
// 在用的种成开，新装和没用过的种成关，要卖时在管理后台打开。
// 只管用户端的售卖入口（商品列表、报价、建单）；已建的订单照常付款、结算、履约，已买下的权益不受影响。
// 全站关着时，后台「安全 → 开关」名单里的账号照样能买（先给少数人开），所以判断时带上买家。

// FeatureSwitches 是降级与发布开关的读取面（属 settings）；*settingssvc.Service 直接满足，进程内缓存几秒。
type FeatureSwitches interface {
	// SwitchEnabledFor 开关开着，或这个账号在发布开关的名单里，就算开
	SwitchEnabledFor(ctx context.Context, code string, userID uuid.UUID) (bool, error)
}

// UseSwitches 接上开关（启动装配时调用，不并发安全）。
func (s *Service) UseSwitches(f FeatureSwitches) { s.switches = f }

// errNotReleased 是发布开关关着时建单与报价的回答（503，与路由上的降级开关同码）。
var errNotReleased = errs.Newf(errs.Unavailable, "这项功能暂未开放")

// released 报告一个发布开关对这个买家是否打开；没接开关（测试）按打开。
func (s *Service) released(ctx context.Context, code string, userID uuid.UUID) (bool, error) {
	if s.switches == nil {
		return true, nil
	}
	return s.switches.SwitchEnabledFor(ctx, code, userID)
}

// requireReleased 在发布开关对这个买家关着时回 errNotReleased。
func (s *Service) requireReleased(ctx context.Context, code string, userID uuid.UUID) error {
	on, err := s.released(ctx, code, userID)
	if err != nil {
		return err
	}
	if !on {
		return errNotReleased
	}
	return nil
}
