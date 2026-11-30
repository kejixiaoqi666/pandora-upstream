package service

// 单买节点付款成功但履约为空（用户 2026-11-30 定，待拍板第 65 项；P3.5 补审 S1）：非零应付的节点单下单后、付款前，
// 买家在这个节点上的授权被后台改成了长期有效（或后台另给了一条长期有效的），ApplyNodePurchase 对长期有效的授权什么也不做，
// 钱照收、什么也没得到。这时在履约的同一事务里先把这单的总额退回用户余额，再给管理员记一条告警。
//
//	退多少   订单总额（paid_amount：渠道实收 + 余额抵扣；节点单不收券）。向用户加收的支付手续费（surcharge）照记手续费收入、
//	         不退，与商品停售后才到账转余额同口径（用户 2026-10-16 定「手续费不退」）。
//	怎么记   node_purchase_refund：借 平台收入 main / 贷 用户余额，来源是订单；库里按 (kind, source) 唯一，同一单只退一次。
//	         履约只在 paid → fulfilled 那一次跑（订单行锁 + 带旧状态的 UPDATE），回调重放、并发结算都走不到第二次；唯一索引兜底。
//	佣金     结算时 PaidHook 已按这单计了佣金（在履约之前、同一事务），退款分录之后经 CommissionRefunds 把这单冻结中的条目
//	         转人工复核（原因「订单已退款，请作废」，只能作废），不再自动解冻；告警里提醒管理员到「佣金提现 › 待复核」作废。
//	         锁序：退款分录已锁平台收入与买家余额，再锁条目行；条目是本事务刚计提的，解冻、注销作废都还看不到，不成环。
//
// 判断「什么也没做」：履约后在同一事务里读这个节点上的有效授权。ApplyNodePurchase 只会新建或顺延出一条有到期日的授权，
// 唯一什么也不做的情况是锁住的那条是长期有效的；它锁着那一行到提交，读到的就是它看到的。

import (
	"context"
	"strconv"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	"github.com/aegispanel/aegis/internal/module/order/model"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
)

// ActionNodePurchaseRefunded 是单买节点履约为空、退回余额的审计动作。
const ActionNodePurchaseRefunded = "order.node_purchase_refunded"

// UseAlerts 注入告警中心（notify 实现 paymentsvc.Alerter）；只在启动装配时调用（不并发安全）。
func (s *Service) UseAlerts(a paymentsvc.Alerter) { s.alerts = a }

// UseCommissionRefunds 注入佣金复核（commission 实现 CommissionRefunds）；只在启动装配时调用（不并发安全）。
func (s *Service) UseCommissionRefunds(c CommissionRefunds) { s.refunds = c }

// refundEmptyNodePurchase 在 fulfilNode 调完 ApplyNodePurchase 之后调：买家在这个节点上持有的是长期有效的授权（这单什么也没开），
// 就把这单总额退回余额、写审计、记告警。返回是否退了。
func (s *Service) refundEmptyNodePurchase(ctx context.Context, o model.Order, nodeID uuid.UUID, nodeName string) (bool, error) {
	g, held, err := s.subs.NodeGrantHolding(ctx, nodeID, o.UserID)
	if err != nil {
		return false, err
	}
	if !held || g.ExpiresAt != nil {
		return false, nil
	}
	amount := o.TotalAmount
	if amount.IsPositive() {
		if _, err := s.ledger.Post(ctx, ledgersvc.Posting{
			Kind:       ledgersvc.KindNodePurchaseRefund,
			SourceType: ledgersvc.SourceOrder,
			SourceID:   o.ID,
			Memo:       "单买节点没有开通（已持有长期有效的授权），订单金额退回余额",
			Legs: []ledgersvc.Leg{
				{Account: ledgersvc.PlatformAccount(ledgersvc.PlatformRevenue, ledgersvc.RefMain), Direction: ledgersvc.Debit, Amount: amount},
				{Account: ledgersvc.UserAccount(ledgersvc.UserBalance, o.UserID), Direction: ledgersvc.Credit, Amount: amount},
			},
		}); err != nil {
			return false, err
		}
	}
	flagged := 0
	if s.refunds != nil {
		if flagged, err = s.refunds.FlagRefundedOrder(ctx, o.ID); err != nil {
			return false, err
		}
	}
	id := o.ID
	if err := s.audit.Write(ctx, auditsvc.Event{
		Action:       ActionNodePurchaseRefunded,
		ResourceType: ResourceOrder,
		ResourceID:   &id,
		Data: map[string]any{
			"order_no": o.OrderNo,
			"user_id":  o.UserID.String(),
			"node_id":  nodeID.String(),
			"refund":   amount.StringFixed(2),
			// 转人工复核的佣金条数
			"commission_flagged": flagged,
		},
	}); err != nil {
		return false, err
	}
	if s.alerts != nil {
		advice := "核对是谁在买家下单后把授权改成了长期有效。"
		if flagged > 0 {
			advice += "这单给邀请人计的 " + strconv.Itoa(flagged) + " 条佣金已转到「佣金提现 › 待复核」（原因「订单已退款，请作废」），到那里作废。"
		}
		if err := s.alerts.RaisePaymentAlert(ctx, paymentsvc.Alert{
			Key:   "node_purchase_refund:" + o.ID.String(),
			Title: "单买节点付了款但没开通，已退回余额",
			Detail: "订单 " + o.OrderNo + "（" + o.ID.String() + "）买的节点「" + nodeName + "」，买家付款时已持有这个节点长期有效的授权，" +
				"这单没有开通任何东西；订单金额 " + amount.StringFixed(2) + " 元已自动退回买家余额（支付手续费不退）。",
			Advice: advice,
		}); err != nil {
			return false, err
		}
	}
	return true, nil
}
