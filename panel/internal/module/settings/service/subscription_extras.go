package service

import (
	"context"
	"encoding/json"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 订阅附加设置这一组的键（信息节点、协议前缀、每小时拉取上限）。
const (
	keySubscriptionInfoNodes      = "subscription.info_nodes"      // bool，缺省 false
	keySubscriptionProtocolPrefix = "subscription.protocol_prefix" // bool，缺省 false
	keySubscriptionClashFakeIP    = "subscription.clash_fake_ip"   // bool，缺省 false
)

const auditSubscriptionExtrasChanged = "subscription.settings_changed"

var subscriptionExtrasKeys = []string{keySubscriptionInfoNodes, keySubscriptionProtocolPrefix, keySubscriptionClashFakeIP, keySubscriptionHostRewrites}

var subscriptionExtrasLockKeys = []string{
	keySubscriptionFetchLimit,
	keySubscriptionInfoNodes,
	keySubscriptionProtocolPrefix,
	keySubscriptionClashFakeIP,
	keySubscriptionHostRewrites,
}

// SubscriptionExtras 是订阅附加设置。
type SubscriptionExtras struct {
	InfoNodes      bool // 订阅开头插「剩余流量 / 距下次重置 / 到期」信息节点
	ProtocolPrefix bool // 节点名前加协议前缀
	ClashFakeIP    bool // Clash Meta 订阅改用 fake-ip 模板（全站一个开关）
	// HostRewrites 是节点地址替换映射（subscription_rewrites.go），永不为 nil
	HostRewrites []HostRewrite
}

// SubscriptionExtrasUpdate 是部分更新：nil 字段保持原值。
type SubscriptionExtrasUpdate struct {
	InfoNodes         *bool
	ProtocolPrefix    *bool
	ClashFakeIP       *bool
	FetchLimitPerHour *int
	// HostRewrites 非 nil 时整张表替换（空切片表示清空）
	HostRewrites *[]HostRewrite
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
	rewrites, err := decodeOr(vals, keySubscriptionHostRewrites, []HostRewrite{})
	if err != nil {
		return SubscriptionExtras{}, err
	}
	if rewrites == nil {
		rewrites = []HostRewrite{}
	}
	return SubscriptionExtras{
		InfoNodes:      info,
		ProtocolPrefix: prefix,
		ClashFakeIP:    fakeIP,
		HostRewrites:   rewrites,
	}, nil
}

func subscriptionExtrasMap(e SubscriptionExtras) map[string]any {
	return map[string]any{
		keySubscriptionInfoNodes:      e.InfoNodes,
		keySubscriptionProtocolPrefix: e.ProtocolPrefix,
		keySubscriptionClashFakeIP:    e.ClashFakeIP,
		keySubscriptionHostRewrites:   e.HostRewrites,
	}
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
		if u.HostRewrites != nil {
			v.HostRewrites = rewrites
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
