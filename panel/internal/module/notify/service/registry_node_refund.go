package service

// 本文件登记删节点退款的通知模板（用户 2026-11-30 定，待拍板清单第 33 项：管理员删节点时，没到期的独立节点授权
// 按剩余天数退到余额，被退款的用户收到一条站内通知，写明节点名与退款金额）。只发站内信。
// 默认内容必须与迁移 00191 的种子逐字一致（TestSeedTemplatesMatchRegistry 对照）。

import (
	"context"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// TemplateNodeGrantRefunded 是删节点时一条独立节点授权被作废并退款后发给它的主人的站内信。
const TemplateNodeGrantRefunded = "node.grant_refunded"

func init() {
	templateDefs = append(templateDefs,
		templateDef{
			Code:        TemplateNodeGrantRefunded,
			Channel:     ChannelInApp,
			Category:    categoryTransactional,
			Description: "管理员删除节点时，用户单独买的这个节点还没到期，没用完的部分按剩余天数退回余额，发一条给这个用户",
			Allowed:     []string{"node", "amount"},
			Subject:     "单买的线路已下线，费用已退回",
			Body:        "你单独购买的线路「{{node}}」已被管理员下线，没用完的 {{amount}} 已按剩余天数退回你的余额，可以在「钱包」里查看。",
		},
	)
}

// NodeGrantRefundNotice 是一条被退款的独立节点授权的通知内容。
type NodeGrantRefundNotice struct {
	UserID   uuid.UUID
	GrantID  uuid.UUID
	NodeName string
	Amount   decimal.Decimal
}

// NotifyNodeGrantRefunded 在调用方（删节点）的事务里给授权的主人排一条站内信；写失败时调用方整笔回滚。
// 去重键按授权：同一条授权只退一次，也只通知一次。
func (s *Service) NotifyNodeGrantRefunded(ctx context.Context, n NodeGrantRefundNotice) error {
	vars := map[string]string{
		"node":   n.NodeName,
		"amount": n.Amount.StringFixed(2) + " 元",
	}
	return s.NotifyUser(ctx, n.UserID, TemplateNodeGrantRefunded, vars, "node-grant-refunded:"+n.GrantID.String())
}
