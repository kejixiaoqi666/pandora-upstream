package service

import (
	"context"
	"errors"

	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/payment/model"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// repurchaseSavepoint 是迟到款自动重买的保存点：重买不成（条件不满足或出错）只撤回重买这一段，转入余额的那一段留着。
const repurchaseSavepoint = "payment_late_repurchase"

// repurchaseLate 在已转入余额的 released_order 案上试着按原单重买（用户 2026-11-10 定：关单 1 分钟内到的款「新开一张、自动付」）。
// 条件由 Settler 判；不成立或出错都回滚保存点，钱留在余额、照旧发「已转入余额」通知，这笔入账照常提交。
// 成了就把新单记到案上（通知扫描据此不发「已转入余额」，用户只收到开通通知）。只有保存点本身操作失败才返回错误。
func (s *Service) repurchaseLate(ctx context.Context, late model.LateCase) error {
	if err := s.repo.SavePoint(ctx, repurchaseSavepoint); err != nil {
		return err
	}
	log := plog.From(ctx).With(zap.String("order_id", late.OrderID.String()), zap.String("late_case", late.ID.String()))
	res, err := s.settler.RepurchaseLate(ctx, LateRepurchase{OrderID: late.OrderID, UserID: late.UserID, Amount: late.Amount})
	if err == nil && res.Skipped == "" {
		var marked bool
		marked, err = s.repo.MarkLateRepurchased(ctx, late.ID, res.OrderID)
		if err == nil && !marked {
			err = errors.New("payment: 挂账案记不上重买的订单")
		}
		if err == nil {
			log.Info("迟到款已按原单自动重买", zap.String("new_order_no", res.OrderNo))
			return nil
		}
	}
	if rbErr := s.repo.RollbackToSavePoint(ctx, repurchaseSavepoint); rbErr != nil {
		return errors.Join(err, rbErr)
	}
	if err != nil {
		log.Warn("迟到款自动重买失败，钱留在余额", zap.Error(err))
	} else {
		log.Info("迟到款不重买，钱留在余额", zap.String("reason", res.Skipped))
	}
	return nil
}
