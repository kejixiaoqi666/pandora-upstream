package app

// 删节点时收尾单独卖的这个节点（C2）：node 经 NodeSales 交给 order（商品下架、授权作废与退款），
// order 退了款经 NodeRefundNotifier 让 notify 在同一事务里给用户写站内信。

import (
	"context"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
)

// nodeSales 把 order 的 PreviewNodeSales / WindDownNodeSales 换成 node 的端口类型。
type nodeSales struct{ o *ordersvc.Service }

func nodeSalesImpact(n ordersvc.NodeSales) nodesvc.NodeSalesImpact {
	return nodesvc.NodeSalesImpact{
		ActiveProducts: n.ActiveProducts, RefundUsers: len(n.Refunds), RefundTotal: n.RefundTotal, VoidOnlyUsers: n.VoidOnly,
		PaidGrants: n.PaidGrants,
	}
}

// PreviewNodeSales 是删节点预检里的商品与退款部分。
func (a nodeSales) PreviewNodeSales(ctx context.Context, nodeID uuid.UUID) (nodesvc.NodeSalesImpact, error) {
	n, err := a.o.PreviewNodeSales(ctx, nodeID)
	return nodeSalesImpact(n), err
}

// WindDownNodeSales 加入删节点的事务。
func (a nodeSales) WindDownNodeSales(ctx context.Context, nodeID uuid.UUID, nodeName string, expectedRefund decimal.Decimal) (nodesvc.NodeSalesImpact, error) {
	n, err := a.o.WindDownNodeSales(ctx, nodeID, nodeName, expectedRefund)
	return nodeSalesImpact(n), err
}

// orderNodeRefundNotifier 在删节点的事务里经 notify 给被退款的用户写站内信（模板 node.grant_refunded）。
type orderNodeRefundNotifier struct{ n *notifysvc.Service }

// NodeGrantRefunded 在调用方事务里写通知。
func (a orderNodeRefundNotifier) NodeGrantRefunded(ctx context.Context, n ordersvc.NodeRefundNotice) error {
	return a.n.NotifyNodeGrantRefunded(ctx, notifysvc.NodeGrantRefundNotice{
		UserID: n.UserID, GrantID: n.GrantID, NodeName: n.NodeName, Amount: n.Amount,
	})
}

var (
	_ nodesvc.NodeSales           = nodeSales{}
	_ ordersvc.NodeRefundNotifier = orderNodeRefundNotifier{}
)
