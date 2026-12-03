package service

import (
	"context"
	"slices"

	"github.com/aegispanel/aegis/internal/module/order/model"
)

// 订单状态机（批 5.1）：一张转换表加一个纯函数，状态只经 moveOrder 写；
// repo.UpdateOrder 带 WHERE status = 旧状态，影响 0 行就是并发冲突。

// orderTransitions 是订单状态的转换表：待付只会走到付款、取消或超时；paid 只在结算事务内出现，同一事务随后转 fulfilled；
// 三个终态（fulfilled、cancelled、expired）没有出边。
var orderTransitions = map[string][]string{
	StatusPending: {StatusPaid, StatusCancelled, StatusExpired},
	StatusPaid:    {StatusFulfilled},
}

// CanTransition 报告订单能否从 from 转到 to。
func CanTransition(from, to string) bool {
	return slices.Contains(orderTransitions[from], to)
}

// moveOrder 把订单 o 从它当前的状态转到 to，同一条 UPDATE 写上 cols 里的其余列。
// 表里没有这条转换、或库里的状态已不是 o.Status（被并发改走），都回 ErrStateChanged，什么也不写。
func (s *Service) moveOrder(ctx context.Context, o model.Order, to string, cols map[string]any) error {
	if !CanTransition(o.Status, to) {
		return ErrStateChanged
	}
	cols["status"] = to
	ok, err := s.repo.UpdateOrder(ctx, o.ID, o.Status, cols)
	if err != nil {
		return err
	}
	if !ok {
		return ErrStateChanged
	}
	return nil
}
