package service

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/tglink"
)

// 订阅附加设置这一组的键（信息节点、协议前缀、每小时拉取上限）。
const (
	keySubscriptionInfoNodes      = "subscription.info_nodes"      // bool，缺省 false
	keySubscriptionProtocolPrefix = "subscription.protocol_prefix" // bool，缺省 false
	keySubscriptionClashFakeIP    = "subscription.clash_fake_ip"   // bool，缺省 false
	// string，缺省空：导入页「一键导入失败」提示里给的短链转换网站（只收 https）
	keySubscriptionImportShortlink = "subscription.import_shortlink_url"
	// string，缺省空：导入页「一键加入 TG 群」的群链接（只收 https://t.me/…，internal/pkg/tglink）
	keySubscriptionImportTelegram = "subscription.import_telegram_url"
	// string，缺省 "off"：订阅导入限时（防泄露）的模式，见 ImportGuard* 常量。只关「导入」，不换链接、不动节点身份
	keySubscriptionImportGuard = "subscription.import_guard"
	// int，缺省 5，1–60：导入窗口的分钟数
	keySubscriptionImportGuardMinutes = "subscription.import_guard_minutes"
)

// 导入限时的三种模式：用户在用户端点「添加到 App / 复制链接」才开一次导入窗口。
const (
	// ImportGuardOff 不限
	ImportGuardOff = "off"
	// ImportGuardFirst 窗口内第一次成功导入后就关（没人导入时 N 分钟后也关）
	ImportGuardFirst = "first"
	// ImportGuardWindow 窗口内可多次导入，N 分钟后关
	ImportGuardWindow = "window"
	// DefaultImportGuardMinutes 是导入窗口的缺省分钟数
	DefaultImportGuardMinutes = 5
	// ImportGuardMinutesMax 是导入窗口分钟数的上限
	ImportGuardMinutesMax = 60
)

const auditSubscriptionExtrasChanged = "subscription.settings_changed"

var subscriptionExtrasKeys = []string{keySubscriptionInfoNodes, keySubscriptionProtocolPrefix, keySubscriptionClashFakeIP, keySubscriptionClashMetaDNS, keySubscriptionHostRewrites, keySubscriptionImportShortlink, keySubscriptionImportTelegram, keySubscriptionImportGuard, keySubscriptionImportGuardMinutes}

var subscriptionExtrasLockKeys = []string{
	keySubscriptionFetchLimit,
	keySubscriptionInfoNodes,
	keySubscriptionProtocolPrefix,
	keySubscriptionClashFakeIP,
	keySubscriptionClashMetaDNS,
	keySubscriptionHostRewrites,
	keySubscriptionImportShortlink,
	keySubscriptionImportTelegram,
	keySubscriptionImportGuard,
	keySubscriptionImportGuardMinutes,
}

// SubscriptionExtras 是订阅附加设置。
type SubscriptionExtras struct {
	InfoNodes      bool // 订阅开头插「剩余流量 / 距下次重置 / 到期」信息节点
	ProtocolPrefix bool // 节点名前加协议前缀
	ClashFakeIP    bool // Clash Meta 订阅改用 fake-ip 模板（全站一个开关）
	// ClashMetaDNS 是 Clash Meta 自定义 dns 段的规范写法（subscription_clash_dns.go），空 = 用内置模板
	ClashMetaDNS string
	// HostRewrites 是节点地址替换映射（subscription_rewrites.go），永不为 nil
	HostRewrites []HostRewrite
	// ImportShortlinkURL 是导入页失败提示里的短链转换网站，空表示不显示
	ImportShortlinkURL string
	// ImportTelegramURL 是导入页「一键加入 TG 群」的群链接，空表示不显示（分销订阅的导入页不用它，用分销商自己填的）
	ImportTelegramURL string
	// ImportGuard 是导入限时模式（ImportGuardOff / First / Window），ImportGuardMinutes 是窗口分钟数
	ImportGuard        string
	ImportGuardMinutes int
}

// SubscriptionExtrasUpdate 是部分更新：nil 字段保持原值。
type SubscriptionExtrasUpdate struct {
	InfoNodes      *bool
	ProtocolPrefix *bool
	ClashFakeIP    *bool
	// ClashMetaDNS 非 nil 时替换（空白表示恢复内置模板）
	ClashMetaDNS      *string
	FetchLimitPerHour *int
	// HostRewrites 非 nil 时整张表替换（空切片表示清空）
	HostRewrites *[]HostRewrite
	// ImportShortlinkURL 非 nil 时替换（空串表示清空）
	ImportShortlinkURL *string
	// ImportTelegramURL 非 nil 时替换（空串表示清空）
	ImportTelegramURL *string
	// ImportGuard / ImportGuardMinutes 非 nil 时替换
	ImportGuard        *string
	ImportGuardMinutes *int
}

func decodeSubscriptionExtras(vals map[string]json.RawMessage) (SubscriptionExtras, error) {
	info, err := decodeOr(vals, keySubscriptionInfoNodes, false)
	if err != nil {
		return SubscriptionExtras{}, err
	}
	prefix, err := decodeOr(vals, keySubscriptionProtocolPrefix, false)
	if err != nil {
		return SubscriptionExtras{}, err
	}
	fakeIP, err := decodeOr(vals, keySubscriptionClashFakeIP, false)
	if err != nil {
		return SubscriptionExtras{}, err
	}
	metaDNS, err := decodeOr(vals, keySubscriptionClashMetaDNS, "")
	if err != nil {
		return SubscriptionExtras{}, err
	}
	rewrites, err := decodeOr(vals, keySubscriptionHostRewrites, []HostRewrite{})
	if err != nil {
		return SubscriptionExtras{}, err
	}
	if rewrites == nil {
		rewrites = []HostRewrite{}
	}
	shortlink, err := decodeOr(vals, keySubscriptionImportShortlink, "")
	if err != nil {
		return SubscriptionExtras{}, err
	}
	telegram, err := decodeOr(vals, keySubscriptionImportTelegram, "")
	if err != nil {
		return SubscriptionExtras{}, err
	}
	guard, minutes, err := decodeImportGuard(vals)
	if err != nil {
		return SubscriptionExtras{}, err
	}
	return SubscriptionExtras{
		ImportGuard:        guard,
		ImportGuardMinutes: minutes,
		ImportTelegramURL:  telegram,
		InfoNodes:          info,
		ProtocolPrefix:     prefix,
		ClashFakeIP:        fakeIP,
		ClashMetaDNS:       metaDNS,
		HostRewrites:       rewrites,
		ImportShortlinkURL: shortlink,
	}, nil
}

func subscriptionExtrasMap(e SubscriptionExtras) map[string]any {
	return map[string]any{
		keySubscriptionInfoNodes:          e.InfoNodes,
		keySubscriptionProtocolPrefix:     e.ProtocolPrefix,
		keySubscriptionClashFakeIP:        e.ClashFakeIP,
		keySubscriptionClashMetaDNS:       e.ClashMetaDNS,
		keySubscriptionHostRewrites:       e.HostRewrites,
		keySubscriptionImportShortlink:    e.ImportShortlinkURL,
		keySubscriptionImportTelegram:     e.ImportTelegramURL,
		keySubscriptionImportGuard:        e.ImportGuard,
		keySubscriptionImportGuardMinutes: e.ImportGuardMinutes,
	}
}

func validImportGuard(v string) bool {
	return v == ImportGuardOff || v == ImportGuardFirst || v == ImportGuardWindow
}

// decodeImportGuard 读导入限时的两项；库里的值不合法时当内部错误（与每小时拉取上限同一口径）。
func decodeImportGuard(vals map[string]json.RawMessage) (string, int, error) {
	guard, err := decodeOr(vals, keySubscriptionImportGuard, ImportGuardOff)
	if err != nil {
		return "", 0, err
	}
	minutes, err := decodeOr(vals, keySubscriptionImportGuardMinutes, DefaultImportGuardMinutes)
	if err != nil {
		return "", 0, err
	}
	if !validImportGuard(guard) || minutes < 1 || minutes > ImportGuardMinutesMax {
		return "", 0, errs.Wrap(errs.Internal, fmt.Errorf("settings: 导入限时设置不合法：%q / %d", guard, minutes))
	}
	return guard, minutes, nil
}

func subscriptionExtrasWithFetchMap(e SubscriptionExtras, fetchLimit int) map[string]any {
	m := subscriptionExtrasMap(e)
	m[keySubscriptionFetchLimit] = fetchLimit
	return m
}

// SubscriptionExtras 读取订阅附加设置。
func (s *Service) SubscriptionExtras(ctx context.Context) (SubscriptionExtras, error) {
	vals, err := s.store.Values(ctx, subscriptionExtrasKeys)
	if err != nil {
		return SubscriptionExtras{}, err
	}
	return decodeSubscriptionExtras(vals)
}

// SetSubscriptionExtras 在锁住本组各行的事务里合并、写入订阅附加设置；有改动才写审计。
func (s *Service) SetSubscriptionExtras(ctx context.Context, u SubscriptionExtrasUpdate) error {
	if u.FetchLimitPerHour != nil {
		lim := *u.FetchLimitPerHour
		if lim < 1 || lim > SubscriptionFetchLimitMax {
			return errs.Invalid(map[string]string{
				"fetch_limit_per_hour": "每小时拉取上限要在 1 到 10000 之间",
			})
		}
	}
	var shortlink string
	if u.ImportShortlinkURL != nil {
		var err error
		if shortlink, err = normalizeImportShortlink(*u.ImportShortlinkURL); err != nil {
			return err
		}
	}
	var telegram string
	if u.ImportTelegramURL != nil {
		var ok bool
		if telegram, ok = tglink.Normalize(*u.ImportTelegramURL); !ok {
			return errs.Invalid(map[string]string{"import_telegram_url": tglink.Message})
		}
	}
	if u.ImportGuard != nil && !validImportGuard(*u.ImportGuard) {
		return errs.Invalid(map[string]string{"import_guard": "导入限时只能选不限、导入一次后失效或限时导入"})
	}
	if u.ImportGuardMinutes != nil && (*u.ImportGuardMinutes < 1 || *u.ImportGuardMinutes > ImportGuardMinutesMax) {
		return errs.Invalid(map[string]string{"import_guard_minutes": "导入时限要在 1 到 60 分钟之间"})
	}
	var metaDNS string
	if u.ClashMetaDNS != nil {
		var err error
		if metaDNS, err = normalizeClashMetaDNS(*u.ClashMetaDNS); err != nil {
			return err
		}
	}
	var rewrites []HostRewrite
	if u.HostRewrites != nil {
		var err error
		if rewrites, err = normalizeHostRewrites(*u.HostRewrites); err != nil {
			return err
		}
	}

	return s.tx.Do(ctx, func(ctx context.Context) error {
		vals, err := s.store.LockValues(ctx, subscriptionExtrasLockKeys)
		if err != nil {
			return err
		}
		old, err := decodeSubscriptionExtras(vals)
		if err != nil {
			return err
		}
		oldFetch, err := decodeFetchLimit(vals)
		if err != nil {
			return err
		}

		v := old
		if u.InfoNodes != nil {
			v.InfoNodes = *u.InfoNodes
		}
		if u.ProtocolPrefix != nil {
			v.ProtocolPrefix = *u.ProtocolPrefix
		}
		if u.ClashFakeIP != nil {
			v.ClashFakeIP = *u.ClashFakeIP
		}
		if u.ClashMetaDNS != nil {
			v.ClashMetaDNS = metaDNS
		}
		if u.HostRewrites != nil {
			v.HostRewrites = rewrites
		}
		if u.ImportShortlinkURL != nil {
			v.ImportShortlinkURL = shortlink
		}
		if u.ImportTelegramURL != nil {
			v.ImportTelegramURL = telegram
		}
		if u.ImportGuard != nil {
			v.ImportGuard = *u.ImportGuard
		}
		if u.ImportGuardMinutes != nil {
			v.ImportGuardMinutes = *u.ImportGuardMinutes
		}
		newFetch := oldFetch
		if u.FetchLimitPerHour != nil {
			newFetch = *u.FetchLimitPerHour
		}

		changes, b, a := diff(subscriptionExtrasWithFetchMap(old, oldFetch), subscriptionExtrasWithFetchMap(v, newFetch))
		if len(changes) == 0 {
			return nil
		}
		if err := s.writeChanges(ctx, changes); err != nil {
			return err
		}
		if _, ok := a[keySubscriptionHostRewrites]; ok {
			// 替换映射最多 100 条，整张原样进审计会超过审计 data 的 16KB 上限：记条数、按字节截断的「原地址→新地址」清单
			// （截掉的条数另记）与整张的摘要（同 downloads 的做法）
			delete(b, keySubscriptionHostRewrites)
			delete(a, keySubscriptionHostRewrites)
			for _, side := range []struct {
				m  map[string]any
				rs []HostRewrite
			}{{b, old.HostRewrites}, {a, v.HostRewrites}} {
				labels, cut := hostRewriteLabels(side.rs, hostRewriteAuditBudget)
				side.m[keySubscriptionHostRewrites+"_count"] = len(side.rs)
				side.m[keySubscriptionHostRewrites+"_list"] = labels
				if cut > 0 {
					side.m[keySubscriptionHostRewrites+"_list_truncated"] = cut
				}
				side.m[keySubscriptionHostRewrites+"_sha256"] = hostRewritesDigest(side.rs)
			}
		}
		if _, ok := a[keySubscriptionClashMetaDNS]; ok {
			// 自定义 dns 段最长 16KB，前后两份原文会超过审计 data 的上限：只记长度与摘要
			for _, side := range []struct {
				m    map[string]any
				text string
			}{{b, old.ClashMetaDNS}, {a, v.ClashMetaDNS}} {
				delete(side.m, keySubscriptionClashMetaDNS)
				side.m[keySubscriptionClashMetaDNS+"_bytes"] = len(side.text)
				side.m[keySubscriptionClashMetaDNS+"_sha256"] = clashMetaDNSDigest(side.text)
			}
		}
		if err := s.writeAudit(ctx, auditSubscriptionExtrasChanged, auditResourceSettings, map[string]any{
			"group":  "subscription",
			"before": b,
			"after":  a,
		}); err != nil {
			return err
		}
		s.subscriptionExtrasChanged(ctx)
		return nil
	})
}
