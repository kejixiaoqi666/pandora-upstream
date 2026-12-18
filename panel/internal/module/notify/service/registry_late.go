package service

// 本文件登记迟到付款自动转入余额的通知模板（用户 2026-11-10 定：订单取消或超时后才收到的钱自动转入余额，用户和管理员都要知道）。
// 默认内容必须与迁移 00129 的种子逐字一致（TestSeedTemplatesMatchRegistry 对照）。

// TemplateLateApplied 是订单已取消或超时、付款才到账，钱已自动转入用户余额后发给用户的通知。
const TemplateLateApplied = "order.late_applied"

// TemplateAdminLateApplied 是同一件事发到管理员群组的提醒（没有后台开关，配了管理员群组就发）。
const TemplateAdminLateApplied = "admin.late_applied"

// TemplateAdminLateHeld 是钱收到了、却超过 5 分钟还留在「待处理到账」（没开通、也没自动转入余额）时发到管理员群组的提醒
// （学 GVBoard「付款超 5 分钟未开通」，12-18；没有后台开关，配了管理员群组就发；默认内容与迁移 00239 逐字一致）。
const TemplateAdminLateHeld = "admin.late_held"

func init() {
	templateDefs = append(templateDefs,
		templateDef{
			Code:        TemplateLateApplied,
			Channel:     ChannelInApp,
			Category:    categoryTransactional,
			Description: "订单已取消或超时后才收到付款时，钱已自动转入账户余额，发一条给用户（转入后几分钟内由通知扫描写入）",
			Allowed:     []string{"order_no", "amount"},
			Subject:     "付款已转入余额",
			Body:        "订单 {{order_no}} 已取消或已超时，但你的付款（{{amount}}）之后才到账。这笔钱已自动转入你的账户余额，可在「订单」页用余额重新购买或续费。",
		},
		templateDef{
			Code:        TemplateLateApplied,
			Channel:     ChannelEmail,
			Category:    categoryTransactional,
			Description: "订单已取消或超时后才收到付款时，钱已自动转入账户余额，发一封到账号邮箱（不可退订）",
			Allowed:     []string{"site", "order_no", "amount"},
			Subject:     "【{{site}}】你的付款 {{amount}} 已转入余额",
			Body: `你好，

订单 {{order_no}} 已取消或已超时，但你的付款（{{amount}}）之后才到账。
这笔钱已自动转入你的账户余额，登录后可在「订单」页用余额重新购买或续费。

{{site}}`,
		},
		templateDef{
			Code:        TemplateLateApplied,
			Channel:     ChannelTelegram,
			Category:    categoryTransactional,
			Description: "订单已取消或超时后才收到付款时，钱已自动转入账户余额，发一条给已绑定 Telegram 的用户",
			Allowed:     []string{"order_no", "amount"},
			Subject:     "💰 付款已转入余额",
			Body:        "订单 {{order_no}} 已取消或已超时，但你的付款（{{amount}}）之后才到账，已自动转入你的账户余额，可用余额重新购买或续费。",
		},
		templateDef{
			Code:        TemplateAdminLateApplied,
			Channel:     ChannelTelegram,
			Category:    categoryTransactional,
			Description: "订单已取消或超时后才收到付款、已自动转入用户余额时发一条到管理员群组（没有开关，配了管理员群组就发；随通知扫描写入）",
			Allowed:     []string{"order_no", "amount", "email"},
			Subject:     "💰 迟到付款已转入余额",
			Body: `🧾 订单号：{{order_no}}
💵 金额：{{amount}}
👤 用户：{{email}}
ℹ️ 订单已取消或超时后才收到付款，已自动转入用户余额。`,
		},
		templateDef{
			Code:        TemplateAdminLateHeld,
			Channel:     ChannelTelegram,
			Category:    categoryTransactional,
			Description: "钱收到了却超过 5 分钟还留在「待处理到账」（没开通、也没自动转入余额）时发一条到管理员群组（没有开关，配了管理员群组就发；随通知扫描写入）",
			Allowed:     []string{"order_no", "amount", "email", "kind"},
			Subject:     "⚠️ 到账待处理，请检查",
			Body: `🧾 订单号：{{order_no}}
💵 金额：{{amount}}
👤 用户：{{email}}
❓ 原因：{{kind}}
ℹ️ 钱已收到，但超过 5 分钟没有自动开通或转入余额，请到「订单 › 待处理到账」处理。`,
		},
	)
}
