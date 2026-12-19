package service

// 内置模板登记表：模板代码是代码里的常量，后台只能改内容，不能新建（建一个没人发送的 code 只会误导人）。
// 默认内容与迁移 00007_notify.sql、00026_notify_inbox.sql 的种子逐字一致，「恢复默认」回到这里；
// 改一处必须同改另一处（PG 测试对照）。

// 渠道：邮件与 Telegram 经投递表派发；站内信写进 notification_inbox 即送达。
const (
	ChannelEmail    = "email"
	ChannelInApp    = "inapp"
	ChannelTelegram = "telegram"
)

// 模板代码。
const (
	TemplateEmailVerify          = "auth.email_verify"
	TemplatePasswordReset        = "auth.password_reset"
	TemplateSubscriptionExpiring = "subscription.expiring"
	TemplateSubscriptionExpired  = "subscription.expired"
	TemplateSubscriptionRecall   = "subscription.recall"
	TemplateQuotaWarning         = "quota.warning"
	TemplateOrderPaid            = "order.paid"
	TemplateTicketReplied        = "ticket.replied"
	TemplateBroadcast            = "admin.broadcast"

	// 发到后台「管理员群组 chat id」的 Telegram 提醒（admin_notice.go）；各有后台开关，缺省关
	TemplateAdminOrderPaid     = "admin.order_paid"
	TemplateAdminTicketOpened  = "admin.ticket_opened"
	TemplateAdminTicketReplied = "admin.ticket_replied"
	// 数据巡检告警（admin_integrity.go）：没有后台开关，配了管理员群组就发
	TemplateAdminIntegrityAlert = "admin.integrity_alert"
	// 节点防御告警（admin_defense.go）：同样没有后台开关
	TemplateAdminDefenseAlert = "admin.defense_alert"
)

// 模板类别：transactional 不可退订；service 是服务提醒，用户可在通知偏好里按渠道关闭；marketing 是营销/群发。
const (
	categoryTransactional = "transactional"
	categoryService       = "service"
	categoryMarketing     = "marketing"
)

// templateLocale 与 templateStatus 是对外 DTO 里的固定值（表里不再存）。
const (
	templateLocale = "zh-CN"
	templateStatus = "active"
)

// templateDef 是一个内置模板的定义。
type templateDef struct {
	Code        string
	Channel     string
	Category    string
	Description string   // 后台显示的「什么时候发、发给谁」
	Allowed     []string // 变量白名单，渲染只认这些名字
	Subject     string   // 默认主题
	Body        string   // 默认正文
}

var templateDefs = []templateDef{
	{
		Code:        TemplateEmailVerify,
		Channel:     ChannelEmail,
		Category:    categoryTransactional,
		Description: "注册第 1 步发给注册邮箱的验证码（开启邮箱验证时；邮箱已注册则不发）",
		Allowed:     []string{"site", "code", "minutes"},
		Subject:     "【{{site}}】注册验证码 {{code}}",
		Body: `你好，

你正在注册 {{site}}，验证码是：

{{code}}

验证码 {{minutes}} 分钟内有效。如果这不是你本人的操作，忽略这封邮件即可。

{{site}}`,
	},
	{
		Code:        TemplatePasswordReset,
		Channel:     ChannelEmail,
		Category:    categoryTransactional,
		Description: "找回密码第 1 步发给账号邮箱的验证码（邮箱不存在或是后台人员时不发）",
		Allowed:     []string{"site", "code", "minutes"},
		Subject:     "【{{site}}】重置密码验证码 {{code}}",
		Body: `你好，

你正在重置 {{site}} 的登录密码，验证码是：

{{code}}

验证码 {{minutes}} 分钟内有效。重置成功后，这个账号在所有设备上的登录都会失效，需要用新密码重新登录。

如果这不是你本人的操作，忽略这封邮件即可，你的密码不会改变。

{{site}}`,
	},

	// ---- 到期提醒（notify:scan）：剩 7、3、1 天各一条 ----
	{
		Code:        TemplateSubscriptionExpiring,
		Channel:     ChannelInApp,
		Category:    categoryService,
		Description: "订阅剩 7、3、1 天到期时各发一条（定时扫描）",
		Allowed:     []string{"plan", "days", "expires_at"},
		Subject:     "套餐即将到期",
		Body:        "你的「{{plan}}」将在 {{days}} 天后（{{expires_at}}）到期。到期后节点会停止服务，记得及时续费。",
	},
	{
		Code:        TemplateSubscriptionExpiring,
		Channel:     ChannelEmail,
		Category:    categoryService,
		Description: "订阅剩 7、3、1 天到期时各发一封（定时扫描；用户可在通知偏好里关闭）",
		Allowed:     []string{"site", "plan", "days", "expires_at"},
		Subject:     "【{{site}}】你的套餐 {{days}} 天后到期",
		Body: `你好，

你的「{{plan}}」将在 {{days}} 天后到期（{{expires_at}}）。
到期后节点将停止服务，请及时续费以免影响使用。

{{site}}`,
	},
	{
		Code:        TemplateSubscriptionExpiring,
		Channel:     ChannelTelegram,
		Category:    categoryService,
		Description: "订阅剩 7、3、1 天到期时各发一条给已绑定 Telegram 的用户（定时扫描）",
		Allowed:     []string{"plan", "days", "expires_at"},
		Subject:     "⏰ 套餐即将到期",
		Body:        "你的「{{plan}}」将在 {{days}} 天后（{{expires_at}}）到期，记得续费。",
	},
	// ---- 到期当时（notify:scan）----
	{
		Code:        TemplateSubscriptionExpired,
		Channel:     ChannelInApp,
		Category:    categoryService,
		Description: "订阅到期后一天内发一条（定时扫描）",
		Allowed:     []string{"plan", "expired_at"},
		Subject:     "套餐已到期",
		Body:        "你的「{{plan}}」已于 {{expired_at}} 到期，节点已停止服务。续费后在客户端里更新订阅即可恢复，订阅链接不变。",
	},
	{
		Code:        TemplateSubscriptionExpired,
		Channel:     ChannelEmail,
		Category:    categoryService,
		Description: "订阅到期后一天内发一封（定时扫描；用户可在通知偏好里关闭）",
		Allowed:     []string{"site", "plan", "expired_at"},
		Subject:     "【{{site}}】你的套餐已到期",
		Body: `你好，

你的「{{plan}}」已于 {{expired_at}} 到期，节点已停止服务。
续费后在客户端里更新一次订阅即可恢复，订阅链接不变，无需重新导入。
过期满 30 天后将不能再原地续费，只能重新购买并更换订阅链接。

{{site}}`,
	},
	{
		Code:        TemplateSubscriptionExpired,
		Channel:     ChannelTelegram,
		Category:    categoryService,
		Description: "订阅到期后一天内发一条给已绑定 Telegram 的用户（定时扫描）",
		Allowed:     []string{"plan", "expired_at"},
		Subject:     "⌛ 套餐已到期",
		Body:        "你的「{{plan}}」已于 {{expired_at}} 到期，续费后更新订阅即可恢复，链接不变。",
	},
	// ---- 过期召回（notify:scan）：过期第 1、7 天，名下没有别的生效订阅才发 ----
	{
		Code:        TemplateSubscriptionRecall,
		Channel:     ChannelInApp,
		Category:    categoryService,
		Description: "订阅过期第 1、7 天各发一条，名下有别的生效订阅时不发（定时扫描）",
		Allowed:     []string{"plan", "expired_at", "days"},
		Subject:     "套餐已过期 {{days}} 天",
		Body:        "你的「{{plan}}」已于 {{expired_at}} 到期。现在续费，原订阅链接自动恢复，无需重新导入；过期满 30 天后只能重新购买。",
	},
	{
		Code:        TemplateSubscriptionRecall,
		Channel:     ChannelEmail,
		Category:    categoryService,
		Description: "订阅过期第 1、7 天各发一封，名下有别的生效订阅时不发（定时扫描；用户可在通知偏好里关闭）",
		Allowed:     []string{"site", "plan", "expired_at", "days"},
		Subject:     "【{{site}}】你的套餐已过期 {{days}} 天",
		Body: `你好，

你的「{{plan}}」已于 {{expired_at}} 到期，至今已 {{days}} 天。
现在续费，原订阅链接自动恢复，无需重新导入；过期满 30 天后只能重新购买，并需要更换订阅链接。

{{site}}`,
	},
	{
		Code:        TemplateSubscriptionRecall,
		Channel:     ChannelTelegram,
		Category:    categoryService,
		Description: "订阅过期第 1、7 天各发一条给已绑定 Telegram 的用户，名下有别的生效订阅时不发（定时扫描）",
		Allowed:     []string{"plan", "expired_at", "days"},
		Subject:     "🔔 套餐已过期 {{days}} 天",
		Body:        "你的「{{plan}}」已于 {{expired_at}} 到期，现在续费原链接自动恢复。",
	},
	// ---- 流量预警（notify:scan）：本期用量到 80%、95% 各一条 ----
	{
		Code:        TemplateQuotaWarning,
		Channel:     ChannelInApp,
		Category:    categoryService,
		Description: "本期流量（含本期赠送的流量）用到 80%、95% 时各发一条（定时扫描）",
		Allowed:     []string{"plan", "percent", "remaining"},
		Subject:     "流量即将用尽",
		Body:        "你的「{{plan}}」已使用 {{percent}}% 流量（剩余 {{remaining}}）。用尽后将无法连接节点。",
	},
	{
		Code:        TemplateQuotaWarning,
		Channel:     ChannelEmail,
		Category:    categoryService,
		Description: "本期流量（含本期赠送的流量）用到 80%、95% 时各发一封（定时扫描；用户可在通知偏好里关闭）",
		Allowed:     []string{"site", "plan", "percent", "remaining"},
		Subject:     "【{{site}}】流量已使用 {{percent}}%",
		Body: `你好，

你的「{{plan}}」已使用 {{percent}}% 流量，剩余 {{remaining}}。
流量用尽后将无法连接节点，可在面板重置流量或更换套餐。

{{site}}`,
	},
	{
		Code:        TemplateQuotaWarning,
		Channel:     ChannelTelegram,
		Category:    categoryService,
		Description: "本期流量用到 80%、95% 时各发一条给已绑定 Telegram 的用户（定时扫描）",
		Allowed:     []string{"plan", "percent", "remaining"},
		Subject:     "📊 流量预警",
		Body:        "你的「{{plan}}」已使用 {{percent}}% 流量，剩余 {{remaining}}。",
	},
	// ---- 支付成功：不进结算事务，由通知扫描按游标读最近履约的订单写 ----
	{
		Code:        TemplateOrderPaid,
		Channel:     ChannelInApp,
		Category:    categoryTransactional,
		Description: "订单支付成功、套餐开通后发一条（支付成功后几分钟内由通知扫描写入）",
		Allowed:     []string{"order_no", "plan", "expires_at"},
		Subject:     "支付成功",
		Body:        "订单 {{order_no}} 已支付成功，「{{plan}}」已开通，有效期至 {{expires_at}}。",
	},
	{
		Code:        TemplateOrderPaid,
		Channel:     ChannelTelegram,
		Category:    categoryTransactional,
		Description: "订单支付成功、套餐开通后发一条给已绑定 Telegram 的用户（支付成功后几分钟内由通知扫描写入）",
		Allowed:     []string{"order_no", "plan", "expires_at"},
		Subject:     "✅ 支付成功",
		Body:        "订单 {{order_no}} 已支付，「{{plan}}」已开通，有效期至 {{expires_at}}。",
	},
	// ---- 工单回复：客服回复工单时由 support 经 NotifyUser 写 ----
	{
		Code:        TemplateTicketReplied,
		Channel:     ChannelInApp,
		Category:    categoryService,
		Description: "客服回复工单后发一条给提交人",
		Allowed:     []string{"subject"},
		Subject:     "工单有新回复",
		Body:        "你的工单「{{subject}}」有新回复，点击查看。",
	},
	{
		Code:        TemplateTicketReplied,
		Channel:     ChannelTelegram,
		Category:    categoryService,
		Description: "客服回复工单后发一条给已绑定 Telegram 的提交人",
		Allowed:     []string{"subject"},
		Subject:     "💬 工单有新回复",
		Body:        "你的工单「{{subject}}」有新回复。",
	},
	// ---- 后台群发（admin.broadcast）----
	{
		Code:        TemplateBroadcast,
		Channel:     ChannelEmail,
		Category:    categoryMarketing,
		Description: "后台「批量运营 → 群发邮件」：主题与正文由管理员每次填写，经变量 subject、body 传入；关掉营销邮件的用户不发",
		Allowed:     []string{"subject", "body"},
		Subject:     "{{subject}}",
		Body:        "{{body}}",
	},
	// ---- 管理员群组提醒：发到后台「管理员群组 chat id」，不进用户偏好，只看后台开关（admin_notice.go）；
	// 默认内容与迁移种子逐字一致（00044 建，00173、00176 与收款提醒补来源等四项的迁移改正文） ----
	{
		Code:        TemplateAdminOrderPaid,
		Channel:     ChannelTelegram,
		Category:    categoryTransactional,
		Description: "订单支付成功后发一条到管理员群组（后台「Telegram · 机器人与群组」的收款提醒开着时；随支付成功通知的扫描写入）",
		Allowed: []string{"order_no", "amount", "plan", "email", "kind", "cycle", "channel", "channel_no",
			"paid_at", "breakdown", "expires_at", "traffic", "balance", "registered_at",
			"source", "coupon", "inviter", "today_revenue"},
		Subject: "💰 收款通知",
		Body: `💵 收款 {{amount}}
🧾 订单：{{order_no}}
🏷️ 类型：{{kind}} · {{cycle}}
📦 套餐：{{plan}}
🧭 来源：{{source}}
💳 渠道：{{channel}}
🔖 渠道单号：{{channel_no}}
🕒 支付时间：{{paid_at}}
📋 明细：{{breakdown}}
🎟️ 优惠券：{{coupon}}

👤 用户：{{email}}
🤝 邀请人：{{inviter}}
⏰ 到期：{{expires_at}}
📊 流量：{{traffic}}
👛 余额：{{balance}}
📅 注册：{{registered_at}}

📈 今日：{{today_revenue}}`,
	},
	{
		Code:        TemplateAdminTicketOpened,
		Channel:     ChannelTelegram,
		Category:    categoryTransactional,
		Description: "用户新建工单后发一条到管理员群组（后台「Telegram · 机器人与群组」的工单提醒开着时）；绑定了 Telegram 的管理员回复这条消息即回复工单",
		Allowed:     []string{"ticket_no", "subject", "body", "email", "plan", "traffic", "expires_at", "balance", "registered_at", "ip"},
		Subject:     "🎫 新工单 {{ticket_no}}",
		Body:        adminTicketBody,
	},
	{
		Code:        TemplateAdminTicketReplied,
		Channel:     ChannelTelegram,
		Category:    categoryTransactional,
		Description: "用户回复工单后发一条到管理员群组（后台「Telegram · 机器人与群组」的工单提醒开着时）；绑定了 Telegram 的管理员回复这条消息即回复工单",
		Allowed:     []string{"ticket_no", "subject", "body", "email", "plan", "traffic", "expires_at", "balance", "registered_at", "ip"},
		Subject:     "💬 工单 {{ticket_no}} 有新回复",
		Body:        adminTicketBody,
	},
	// 默认内容与迁移 00059_report_integrity.sql 的种子逐字一致
	{
		Code:        TemplateAdminIntegrityAlert,
		Channel:     ChannelTelegram,
		Category:    categoryTransactional,
		Description: "数据巡检（每 30 分钟）发现某项检查的违例从 0 变成非 0、或比上次告警时多时发一条到管理员群组（配了管理员群组就发，没有开关）；回到 0 不发",
		Allowed:     []string{"check", "code", "count"},
		Subject:     "🚨 数据巡检告警",
		Body: `❗ 数据巡检发现异常
🔍 检查：{{check}}（{{code}}）
📉 违例：{{count}} 条

📖 处理办法见运维手册「数据巡检告警」一章，修完下一轮巡检回到 0。`,
	},
	// 默认内容与迁移 00079_node_defense_alert_template.sql 的种子逐字一致
	{
		Code:        TemplateAdminDefenseAlert,
		Channel:     ChannelTelegram,
		Category:    categoryTransactional,
		Description: "节点拒收规则包、断路器触发、防御层熄火、来源事件激增时发一条到管理员群组（配了管理员群组就发，没有开关）；同一次事件只发一次",
		Allowed:     []string{"title", "server", "detail", "advice"},
		Subject:     "🛡️ 节点防御告警",
		Body: `⚠️ 节点防御告警：{{title}}
🖥️ 节点：{{server}}
{{detail}}

💡 建议：{{advice}}
📖 处理办法见运维手册「节点防御告警」一章。`,
	},
}

// adminTicketBody 是两种工单提醒共用的默认正文（迁移 00172 的种子逐字相同）。
const adminTicketBody = `👤 邮箱：{{email}}
📦 套餐：{{plan}}
📊 流量：{{traffic}}
⏰ 到期：{{expires_at}}
👛 余额：{{balance}}
📅 注册：{{registered_at}}
🌐 来源：{{ip}}

📝 主题：{{subject}}
{{body}}

↩️ 直接回复这条消息即可回复工单。`

// lookupDef 按 code 与渠道找内置模板定义。
func lookupDef(code, channel string) (templateDef, bool) {
	for _, d := range templateDefs {
		if d.Code == code && d.Channel == channel {
			return d, true
		}
	}
	return templateDef{}, false
}
