package service

import (
	"context"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"go.uber.org/zap"
)

// FormNotice 返回用户端新建工单表单顶部的自查提示（后台「工单设置」里填，空串不显示）。
// 读不到设置时按空串处理：提示只是辅助，不能因此让用户打不开建单页。
func (s *Service) FormNotice(ctx context.Context) string {
	r, err := s.rules(ctx)
	if err != nil {
		plog.From(ctx).Warn("读工单页提示失败，按不显示", zap.Error(err))
		return ""
	}
	return r.FormNotice
}
