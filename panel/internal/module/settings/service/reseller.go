// 分销设置（批 9，2026-11-13）：分销中心的总开关、统一折扣、每个分销商每天最多新开几份。
// reseller 模块在申请、开通、续费时每次现查库，改了下一次操作即生效（低频，不做快照）。
package service

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	keyResellerEnabled    = "reseller.enabled"     // bool，缺省 false：关着时用户端不显示分销中心入口、不收申请，已通过的分销商也不能开、续
	keyResellerDiscountBP = "reseller.discount_bp" // int，缺省 0（不打折），0–ResellerDiscountBPMax，万分比：2000 = 打八折
	keyResellerDailyLimit = "reseller.daily_limit" // int，缺省 200，1–ResellerDailyLimitMax：每个分销商每天（站点时区）最多新开几份
	// string，缺省空：分销礼品卡卡密前面的前缀（只是显示，兑换时不看它，改了旧卡照常能兑），0–8 位大写字母与数字
	keyResellerGiftCardPrefix = "reseller.gift_card_prefix"

	auditResellerChanged = "settings.reseller_updated"

	// ResellerDiscountBPMax 是统一折扣的上限（万分比）：9000 = 最低一折，不让设成白送。
	ResellerDiscountBPMax = 9000
	// ResellerDailyLimitMax 是每日新开上限的可选上界。
	ResellerDailyLimitMax = 2000
	// DefaultResellerDailyLimit 是每日新开上限的缺省值（用户 11-13 定「每天最多开两百份」）。
	DefaultResellerDailyLimit = 200
)

var resellerKeys = []string{keyResellerEnabled, keyResellerDiscountBP, keyResellerDailyLimit, keyResellerGiftCardPrefix}

// ResellerSettings 是分销设置。
type ResellerSettings struct {
	Enabled    bool
	DiscountBP int
	DailyLimit int
	// GiftCardPrefix 是分销礼品卡卡密的前缀（已规整成大写，可以为空）
	GiftCardPrefix string
}

// GiftCardPrefixMax 是卡密前缀的最多位数。
const GiftCardPrefixMax = 8

// validGiftCardPrefix 报告前缀是不是 0–GiftCardPrefixMax 位大写字母与数字。
func validGiftCardPrefix(p string) bool {
	if len(p) > GiftCardPrefixMax {
		return false
	}
	for _, r := range p {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// ResellerSettings 读分销设置。库里的值解不开按缺省值并 Warn（开通、续费路径上不能因为它失败）。
func (s *Service) ResellerSettings(ctx context.Context) (ResellerSettings, error) {
	vals, err := s.store.Values(ctx, resellerKeys)
	if err != nil {
		return ResellerSettings{}, err
	}
	return decodeResellerSettings(ctx, vals), nil
}

// ValidateResellerSettings 校验折扣与每日上限的范围。
func ValidateResellerSettings(v ResellerSettings) error {
	fields := map[string]string{}
	if v.DiscountBP < 0 || v.DiscountBP > ResellerDiscountBPMax {
		fields["discount_bp"] = "折扣要在 0 到 " + strconv.Itoa(ResellerDiscountBPMax/100) + "% 之间"
	}
	if v.DailyLimit < 1 || v.DailyLimit > ResellerDailyLimitMax {
		fields["daily_limit"] = "每天上限要在 1 到 " + strconv.Itoa(ResellerDailyLimitMax) + " 份之间"
	}
	if !validGiftCardPrefix(v.GiftCardPrefix) {
		fields["gift_card_prefix"] = "卡密前缀最多 " + strconv.Itoa(GiftCardPrefixMax) + " 位，只能是字母和数字"
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	return nil
}

// SetResellerSettings 在锁住本组各行的事务里整份写入分销设置；有改动才写 settings.reseller_updated 审计。
func (s *Service) SetResellerSettings(ctx context.Context, v ResellerSettings) error {
	v.GiftCardPrefix = strings.ToUpper(strings.TrimSpace(v.GiftCardPrefix))
	if err := ValidateResellerSettings(v); err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		vals, err := s.store.LockValues(ctx, resellerKeys)
		if err != nil {
			return err
		}
		old := decodeResellerSettings(ctx, vals)
		changes, b, a := diff(resellerMap(old), resellerMap(v))
		if len(changes) == 0 {
			return nil
		}
		if err := s.writeChanges(ctx, changes); err != nil {
			return err
		}
		return s.writeAudit(ctx, auditResellerChanged, auditResourceSettings, map[string]any{
			"group":  "reseller",
			"before": b,
			"after":  a,
		})
	})
}

func decodeResellerSettings(ctx context.Context, vals map[string]json.RawMessage) ResellerSettings {
	return ResellerSettings{
		Enabled: decodePurchaseItem(ctx, vals, keyResellerEnabled, false, func(bool) bool { return true }),
		DiscountBP: decodePurchaseItem(ctx, vals, keyResellerDiscountBP, 0, func(n int) bool {
			return n >= 0 && n <= ResellerDiscountBPMax
		}),
		DailyLimit: decodePurchaseItem(ctx, vals, keyResellerDailyLimit, DefaultResellerDailyLimit, func(n int) bool {
			return n >= 1 && n <= ResellerDailyLimitMax
		}),
		GiftCardPrefix: decodePurchaseItem(ctx, vals, keyResellerGiftCardPrefix, "", validGiftCardPrefix),
	}
}

func resellerMap(v ResellerSettings) map[string]any {
	return map[string]any{
		keyResellerEnabled:        v.Enabled,
		keyResellerDiscountBP:     v.DiscountBP,
		keyResellerDailyLimit:     v.DailyLimit,
		keyResellerGiftCardPrefix: v.GiftCardPrefix,
	}
}
