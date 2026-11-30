package service

import (
	"context"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
)

// defaultSiteName 与 settings 的缺省站点名同值（settings 里未导出）；没改过的站点名清单里算没做。
const defaultSiteName = "Pandora"

// 上线清单（后台「上线清单」页）：把「还没配好」的事列出来，点一下跳到对应页。
// 数据全部经属主模块 service 的只读读取，本模块不读别人的表；某一项读不到只把这一项标成 unknown，不让整份清单失败。

// 清单项的重要程度。
const (
	SetupRequired    = "required"    // 必做：不配就没法运营
	SetupRecommended = "recommended" // 建议：不配能跑，但有风险或体验差
	SetupOptional    = "optional"    // 可选：按需要开
)

// 清单项的状态。
const (
	SetupDone    = "done"    // 已配好
	SetupTodo    = "todo"    // 还没配
	SetupWarn    = "warn"    // 配了但有问题
	SetupUnknown = "unknown" // 读不到（属主模块出错）
)

// SetupItem 是清单里的一项；Module / Tab 是后台页面地址（前端用 modulePath 拼，与 frontend/src/admin/modules.ts 的登记表同口径，11-10 起服务器、订阅下发、支付是独立模块，注册防护在 用户 › 注册与邀请）。
type SetupItem struct {
	Key    string
	Level  string
	Title  string
	State  string
	Hint   string
	Module string
	Tab    string
}

// SetupChecklist 是上线清单；Done 与 Total 只数必做与建议两类（可选项不算「没做完」）。
type SetupChecklist struct {
	Items []SetupItem
	Done  int
	Total int
}

// SetupChecklist 逐项检查配置状态。
func (s *Service) SetupChecklist(ctx context.Context) (SetupChecklist, error) {
	now := s.now()
	items := make([]SetupItem, 0, 10)
	add := func(it SetupItem) { items = append(items, it) }
	unknown := func(it SetupItem) SetupItem {
		it.State, it.Hint = SetupUnknown, "暂时读不到，稍后刷新再看"
		return it
	}

	// 必做 -----------------------------------------------------------------
	siteName := SetupItem{Key: "site_name", Level: SetupOptional, Title: "站点名", Module: "system", Tab: "site"}
	site, siteErr := s.deps.Settings.Site(ctx)
	switch {
	case siteErr != nil:
		add(unknown(siteName))
	case site.Name == "" || site.Name == defaultSiteName:
		siteName.State, siteName.Hint = SetupTodo, "现在是默认的「"+defaultSiteName+"」，用户端标题和邮件里会显示它；想用自己的品牌名就在这里改，留着也能运营"
		add(siteName)
	default:
		siteName.State = SetupDone
		add(siteName)
	}

	payment := SetupItem{Key: "payment", Level: SetupRequired, Title: "支付渠道", Module: "payment", Tab: "providers"}
	providers, err := s.deps.Payments.ListProviders(ctx)
	switch {
	case err != nil:
		add(unknown(payment))
	default:
		usable, enabled := 0, 0
		for _, p := range providers {
			// 线下收款是系统自带的人工记账渠道（后台「标记已支付」用），不是给用户付款的渠道，不算
			if p.Adapter == paymentsvc.AdapterOffline {
				continue
			}
			if p.Enabled {
				enabled++
				if p.AcceptingNew && p.HasCredentials {
					usable++
				}
			}
		}
		switch {
		case usable > 0:
			payment.State = SetupDone
		case enabled > 0:
			payment.State, payment.Hint = SetupWarn, "有渠道启用了，但没有一个能收新订单（缺密钥，或没开「接受新订单」）"
		default:
			payment.State, payment.Hint = SetupTodo, "还没有在线支付渠道（易支付、BTCPay、CoinPayments），用户没法自己付款；线下收款只能管理员手工标记已支付"
		}
		add(payment)
	}

	plan := SetupItem{Key: "plan", Level: SetupRequired, Title: "在售套餐", Module: "plans"}
	plans, err := s.deps.Plans.ListPlans(ctx, catalogsvc.PlanFilter{Status: "active"})
	switch {
	case err != nil:
		add(unknown(plan))
	case len(plans) == 0:
		plan.State, plan.Hint = SetupTodo, "还没有在售套餐，用户端没有东西可买"
		add(plan)
	default:
		plan.State = SetupDone
		add(plan)
	}

	node := SetupItem{Key: "node", Level: SetupRequired, Title: "节点", Module: "servers"}
	counts, err := s.deps.Nodes.ReportNodeCounts(ctx, now)
	switch {
	case err != nil:
		add(unknown(node))
	case counts.Total == 0:
		node.State, node.Hint = SetupTodo, "还没有节点，先添加服务器，装上节点端再建节点"
		add(node)
	case counts.Online == 0:
		node.State, node.Hint = SetupWarn, "有节点但全部离线，用户连不上"
		add(node)
	default:
		node.State = SetupDone
		add(node)
	}

	// 建议 -----------------------------------------------------------------
	mail := SetupItem{Key: "mail", Level: SetupRecommended, Title: "邮件发信", Module: "system", Tab: "notify"}
	if ok, err := s.deps.Settings.MailConfigured(ctx); err != nil {
		add(unknown(mail))
	} else if !ok {
		mail.State, mail.Hint = SetupTodo, "没配 SMTP：注册验证、找回密码、到期提醒的邮件都发不出去"
		add(mail)
	} else {
		mail.State = SetupDone
		add(mail)
	}

	domain := SetupItem{Key: "sub_domain", Level: SetupRecommended, Title: "订阅域名", Module: "subscription"}
	if cfg, err := s.deps.Subscriptions.AdminDomainConfig(ctx); err != nil {
		add(unknown(domain))
	} else {
		n := 0
		for _, g := range cfg.Groups {
			n += len(g.Domains)
		}
		if n == 0 {
			domain.State, domain.Hint = SetupTodo, "没配：订阅链接直接用主域名，被封了就整站订阅一起失效"
			add(domain)
		} else {
			domain.State = SetupDone
			add(domain)
		}
	}

	backup := SetupItem{Key: "backup", Level: SetupRecommended, Title: "数据库备份", Module: "dash"}
	b := s.probeBackup(now)
	switch {
	case b.Dir == "":
		backup.State, backup.Hint = SetupTodo, "没有配置备份目录（backup.dir）"
	case !b.Readable:
		// 面板进程读不到目录不代表备份没在跑（权限或 systemd 沙箱），不能报成没做
		backup.State, backup.Hint = SetupUnknown, "面板读不到备份目录，用 systemctl status pandora-backup.service 确认"
	case b.Latest == nil:
		backup.State, backup.Hint = SetupTodo, "还没有备份"
	case b.Stale:
		backup.State, backup.Hint = SetupWarn, "最近一份备份已经过期"
	case b.OffsiteProblem != "":
		// 异地是可选的：没配不提示；配了却出了问题才提示
		backup.State, backup.Hint = SetupWarn, b.OffsiteProblem
	default:
		backup.State = SetupDone
	}
	add(backup)

	// 可选 -----------------------------------------------------------------
	siteURL := SetupItem{Key: "site_url", Level: SetupOptional, Title: "主域名", Module: "system", Tab: "site"}
	if siteErr != nil {
		add(unknown(siteURL))
	} else if site.URL == "" {
		siteURL.State, siteURL.Hint = SetupTodo, "没在后台填：现在用配置文件里的 public_base_url，不影响使用；以后换域名时在这里填，旧域名 30 天内仍认"
		add(siteURL)
	} else {
		siteURL.State = SetupDone
		add(siteURL)
	}

	tg := SetupItem{Key: "telegram", Level: SetupOptional, Title: "Telegram 通知", Module: "system", Tab: "notify"}
	if t, err := s.deps.Settings.Telegram(ctx); err != nil {
		add(unknown(tg))
	} else if !t.Enabled || !t.HasToken {
		tg.State, tg.Hint = SetupTodo, "没开：管理员告警和用户绑定通知不会走 Telegram"
		add(tg)
	} else {
		tg.State = SetupDone
		add(tg)
	}

	captcha := SetupItem{Key: "captcha", Level: SetupOptional, Title: "注册人机验证", Module: "users", Tab: "signup"}
	if p, err := s.deps.Settings.SignupCaptchaProvider(ctx); err != nil {
		add(unknown(captcha))
	} else if p == "" {
		captcha.State, captcha.Hint = SetupTodo, "没开：开放注册时机器人可以批量注册"
		add(captcha)
	} else {
		captcha.State = SetupDone
		add(captcha)
	}

	out := SetupChecklist{Items: items}
	for _, it := range items {
		if it.Level == SetupOptional {
			continue
		}
		out.Total++
		if it.State == SetupDone {
			out.Done++
		}
	}
	return out, nil
}
