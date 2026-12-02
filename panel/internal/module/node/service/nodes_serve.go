package service

// 新建即上线：照 Xboard，后台一张表单填完保存就显示，不必先存草稿再到详情页点「上线」（用户 2026-11-28 定）。

import (
	"context"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// nodeSavedHiddenPrefix 是「已保存但没能上线」的提示开头，后面接上线被拒的原因。
const nodeSavedHiddenPrefix = "已保存为隐藏，暂未上线："

// CreateNodeServing 建节点；activate 为真且绑了服务器时紧接着上线。建与上线是两个事务：
// 上线条件不满足（服务器还没接入、协议没配齐等）不撤销已建好的节点，节点留在草稿（隐藏），原因放进 Warnings。
func (s *Service) CreateNodeServing(ctx context.Context, activate bool, in NodeInput) (AdminNode, error) {
	out, err := s.createNode(ctx, in, nil)
	if err != nil || !activate {
		return out, err
	}
	if out.ServerID == nil {
		out.Warnings = append(out.Warnings, nodeSavedHiddenPrefix+nodeUnboundActivateMsg)
		return out, nil
	}
	served, err := s.ActivateNode(ctx, out.ID, out.RowVersion)
	if err != nil {
		e := errs.As(err)
		if e.Code != errs.Conflict && e.Code != errs.ValidationFailed {
			return AdminNode{}, err
		}
		out.Warnings = append(out.Warnings, nodeSavedHiddenPrefix+e.Message)
		return out, nil
	}
	served.Warnings = append(out.Warnings, served.Warnings...)
	return served, nil
}
