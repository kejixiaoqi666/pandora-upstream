package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 本文件登记订阅不活跃暂停的两个通知（用户 2026-12-08 定）：暂停前预告一次、暂停时通知一次。
// 默认内容必须与迁移 00222 的种子逐字一致（TestSeedTemplatesMatchRegistry 对照）。分销订阅不发（分销商在分销中心看）。

// TemplateInactiveWarning 是「再不用就要暂停」的预告：判定窗口结束前几天，用量仍低于门槛时发一次。
const TemplateInactiveWarning = "subscription.inactive_warning"

// TemplateInactivePaused 是不活跃巡检把订阅暂停后发的通知（后台、分销商手动暂停不发）。
const TemplateInactivePaused = "subscription.inactive_paused"

func init() {
	templateDefs = append(templateDefs,
		templateDef{
			Code: TemplateInactiveWarning, Channel: ChannelInApp, Category: categoryService,
			Description: "订阅长时间几乎没用流量、即将被暂停前发一次预告",
			Allowed:     []string{"plan", "days"},
			Subject:     "订阅即将暂停",
			Body:        "你的「{{plan}}」近期几乎没有使用，{{days}} 天后订阅链接将暂停更新。正常使用节点即可避免；暂停后也可在「我的套餐」一键恢复。",
		},
		templateDef{
			Code: TemplateInactiveWarning, Channel: ChannelEmail, Category: categoryService,
			Description: "订阅长时间几乎没用流量、即将被暂停前发一封预告邮件（用户可在通知偏好里关闭）",
			Allowed:     []string{"site", "plan", "days", "subs_url"},
			Subject:     "【{{site}}】你的订阅即将暂停",
			Body: `你好，

你的「{{plan}}」近期几乎没有使用，{{days}} 天后订阅链接将暂停更新。
正常使用节点即可避免；暂停后也可登录到「我的套餐」一键恢复，到期日不受影响。

{{subs_url}}

{{site}}`,
		},
		templateDef{
			Code: TemplateInactiveWarning, Channel: ChannelTelegram, Category: categoryService,
			Description: "订阅长时间几乎没用流量、即将被暂停前发一条给已绑定 Telegram 的用户",
			Allowed:     []string{"plan", "days", "subs_url"},
			Subject:     "⏸ 订阅即将暂停",
			Body:        "你的「{{plan}}」近期几乎没有使用，{{days}} 天后订阅链接将暂停更新。暂停后可在「我的套餐」一键恢复：{{subs_url}}",
		},
		templateDef{
			Code: TemplateInactivePaused, Channel: ChannelInApp, Category: categoryTransactional,
			Description: "订阅因长时间几乎没用流量被暂停后发一条",
			Allowed:     []string{"plan"},
			Subject:     "订阅已暂停",
			Body:        "你的「{{plan}}」因长时间几乎没有使用，订阅链接已暂停更新，到期日不变。到「我的套餐」点「恢复」即可继续使用。",
		},
		templateDef{
			Code: TemplateInactivePaused, Channel: ChannelEmail, Category: categoryTransactional,
			Description: "订阅因长时间几乎没用流量被暂停后发一封邮件（不可退订）",
			Allowed:     []string{"site", "plan", "subs_url"},
			Subject:     "【{{site}}】你的订阅已暂停",
			Body: `你好，

你的「{{plan}}」因长时间几乎没有使用，订阅链接已暂停更新，到期日不变。
登录后到「我的套餐」点「恢复」，再在 App 里更新订阅即可继续使用。

{{subs_url}}

{{site}}`,
		},
		templateDef{
			Code: TemplateInactivePaused, Channel: ChannelTelegram, Category: categoryTransactional,
			Description: "订阅因长时间几乎没用流量被暂停后发一条给已绑定 Telegram 的用户",
			Allowed:     []string{"plan", "subs_url"},
			Subject:     "⏸ 订阅已暂停",
			Body:        "你的「{{plan}}」因长时间几乎没有使用，订阅链接已暂停更新。到「我的套餐」点「恢复」即可继续使用：{{subs_url}}",
		},
	)
}

// InactivityNotice 是一次不活跃预告或暂停通知的内容（app 适配器从 subscription 的端口转过来）。
type InactivityNotice struct {
	UserID         uuid.UUID
	SubscriptionID uuid.UUID
	PlanID         uuid.UUID
	Label          string // 备注名，空 = 没起名
	// Paused 为真是「已暂停」，否则是预告；DaysLeft 只对预告有意义
	Paused   bool
	DaysLeft int
	// Round 区分同一份订阅的不同轮（恢复后重新计时），进去重键
	Round int64
}

// NotifyInactivity 在调用方事务里给属主写不活跃预告或暂停通知；写失败时调用方整笔回滚。
func (s *Service) NotifyInactivity(ctx context.Context, n InactivityNotice) error {
	if s.plans == nil {
		return errs.Wrap(errs.Internal, fmt.Errorf("notify: Plans 未装配"))
	}
	plans, err := s.plans.PlansByIDs(ctx, []uuid.UUID{n.PlanID})
	if err != nil {
		return err
	}
	name := planName(plans, n.PlanID)
	if label := strings.TrimSpace(n.Label); label != "" {
		name = label + " · " + name
	}
	vars := map[string]string{"plan": name, "subs_url": s.customerURL(ctx, "subs")}
	code, kind := TemplateInactiveWarning, "warn"
	if n.Paused {
		code, kind = TemplateInactivePaused, "paused"
	} else {
		vars["days"] = strconv.Itoa(n.DaysLeft)
	}
	key := "inactive-" + kind + ":" + n.SubscriptionID.String() + ":" + strconv.FormatInt(n.Round, 10)
	return s.NotifyUser(ctx, n.UserID, code, vars, key)
}
