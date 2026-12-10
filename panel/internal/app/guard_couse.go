package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	authsvc "github.com/aegispanel/aegis/internal/module/auth/service"
	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

var systemCoUseActorID = uuid.MustParse("00000000-0000-7000-8000-00000000c005")

func withCoUseAdminPrincipal(ctx context.Context) context.Context {
	if p, ok := authn.From(ctx); ok && p.UserID != uuid.Nil && p.Audience == authn.AudienceAdmin {
		return ctx
	}
	return authn.With(ctx, authn.Principal{
		UserID:    systemCoUseActorID,
		SessionID: "guard:couse_enforce",
		Audience:  authn.AudienceAdmin,
	})
}

// guardCoUse 把 subscription、node、usage、settings、catalog 与 auth 适配为 security 的家庭合用超额短时断连控制器。
type guardCoUse struct {
	sub      *subsvc.Service
	node     *nodesvc.Service
	usage    *usagesvc.Service
	settings *settingssvc.Service
	catalog  *catalogsvc.Service
	auth     *authsvc.Service
}

var _ securitysvc.CoUseController = guardCoUse{}

func (a guardCoUse) OnlineWindow(ctx context.Context) time.Duration {
	if a.settings == nil {
		return settingssvc.DefaultDevicePolicy().Window()
	}
	p, err := a.settings.DevicePolicy(ctx)
	if err != nil {
		return settingssvc.DefaultDevicePolicy().Window()
	}
	return p.Window()
}

func (a guardCoUse) CleanExitCounts(ctx context.Context, since time.Time) ([]securitysvc.CoUseExitCount, error) {
	rows, err := a.usage.CleanOnlineExitCounts(ctx, since)
	if err != nil {
		return nil, err
	}
	out := make([]securitysvc.CoUseExitCount, len(rows))
	for i, r := range rows {
		out[i] = securitysvc.CoUseExitCount{
			SubscriptionID: r.SubscriptionID,
			CleanExits:     r.Online,
		}
	}
	return out, nil
}

func (a guardCoUse) SubDeviceLimits(ctx context.Context, subIDs []uuid.UUID) (map[uuid.UUID]securitysvc.CoUseSubMeta, error) {
	out := make(map[uuid.UUID]securitysvc.CoUseSubMeta, len(subIDs))
	if len(subIDs) == 0 {
		return out, nil
	}
	policy := settingssvc.DefaultDevicePolicy()
	if a.settings != nil {
		if p, err := a.settings.DevicePolicy(ctx); err == nil {
			policy = p
		}
	}
	subs, err := a.sub.SubscriptionsByIDs(ctx, subIDs)
	if err != nil {
		return nil, err
	}
	seenVer := map[uuid.UUID]bool{}
	versionIDs := make([]uuid.UUID, 0, len(subs))
	for _, sub := range subs {
		if sub.Status != subsvc.StatusActive {
			continue
		}
		if !seenVer[sub.PlanVersionID] {
			seenVer[sub.PlanVersionID] = true
			versionIDs = append(versionIDs, sub.PlanVersionID)
		}
	}
	versions := map[uuid.UUID]catalogsvc.Version{}
	if len(versionIDs) > 0 && a.catalog != nil {
		if versions, err = a.catalog.VersionsByIDs(ctx, versionIDs); err != nil {
			return nil, err
		}
	}
	adminSet := map[uuid.UUID]bool{}
	if a.auth != nil {
		if admins, aerr := a.auth.AdminIDs(ctx); aerr == nil {
			for _, id := range admins {
				adminSet[id] = true
			}
		}
	}
	for id, sub := range subs {
		if sub.Status != subsvc.StatusActive {
			continue
		}
		limit := 0
		switch {
		case sub.DeviceLimit != nil:
			if *sub.DeviceLimit > 0 {
				limit = *sub.DeviceLimit
			}
		case versions[sub.PlanVersionID].MaxDevices != nil:
			if *versions[sub.PlanVersionID].MaxDevices > 0 {
				limit = *versions[sub.PlanVersionID].MaxDevices
			}
		}
		out[id] = securitysvc.CoUseSubMeta{
			SubscriptionID:   sub.ID,
			UserID:           sub.UserID,
			DeviceLimit:      limit,
			IsAdmin:          adminSet[sub.UserID],
			ThrottleOverride: sub.Overrides.Throttle,
			PolicyStrict:     policy.Strict(),
		}
	}
	return out, nil
}

// SubThrottleStates 不按订阅状态过滤，返回指定订阅仍存在的当前限速覆盖（paused / 过期待续订阅亦能正常还原）。
func (a guardCoUse) SubThrottleStates(ctx context.Context, subIDs []uuid.UUID) (map[uuid.UUID]securitysvc.CoUseThrottleState, error) {
	out := make(map[uuid.UUID]securitysvc.CoUseThrottleState, len(subIDs))
	if len(subIDs) == 0 {
		return out, nil
	}
	subs, err := a.sub.SubscriptionsByIDs(ctx, subIDs)
	if err != nil {
		return nil, err
	}
	for id, sub := range subs {
		out[id] = securitysvc.CoUseThrottleState{ThrottleOverride: sub.Overrides.Throttle}
	}
	return out, nil
}

func (a guardCoUse) ApplyThrottleKick(ctx context.Context, subID uuid.UUID, expect *int, kbps int) (bool, error) {
	k := kbps
	return a.sub.CompareAndSetSpeedOverride(withCoUseAdminPrincipal(ctx), subID, expect, &k)
}

func (a guardCoUse) RestoreThrottle(ctx context.Context, subID uuid.UUID, prevKbps *int) (bool, error) {
	kick := securitysvc.CoUseThrottleKickKbps
	restored, err := a.sub.CompareAndSetSpeedOverride(withCoUseAdminPrincipal(ctx), subID, &kick, prevKbps)
	if err == nil {
		return restored, nil
	}
	var he *errs.Error
	switch {
	case errors.Is(err, subsvc.ErrNotFound) || (errors.As(err, &he) && he.Code == errs.NotFound):
		return false, fmt.Errorf("%w: %w", securitysvc.ErrCoUseSubNotFound, err)
	case errors.Is(err, subsvc.ErrAdminPlanEnded) || (errors.As(err, &he) && he.Code == errs.Conflict && !errors.Is(err, subsvc.ErrStateChanged)):
		return false, fmt.Errorf("%w: %w", securitysvc.ErrCoUseSubEnded, err)
	default:
		return false, err
	}
}

func (a guardCoUse) TriggerStrictRecheck(ctx context.Context) error {
	return a.node.RecheckStrictDevices(ctx)
}

// guardSharedExits 为 security.ScannerSources 查询扫描来源近 days 天关联的活跃订阅数（共用出口抑制用）。
type guardSharedExits struct {
	u *usagesvc.Service
}

var _ securitysvc.SharedExitChecker = guardSharedExits{}

const maxSharedScannerLookups = 200

func (a guardSharedExits) SharedSourceHolders(ctx context.Context, ips []string, days int) (map[string][]uuid.UUID, error) {
	out := make(map[string][]uuid.UUID)
	if a.u == nil || len(ips) == 0 {
		return out, nil
	}
	if len(ips) > maxSharedScannerLookups {
		ips = ips[:maxSharedScannerLookups]
	}
	for _, ip := range ips {
		holders, err := a.u.DeviceHolders(ctx, ip, days)
		if err != nil {
			return nil, err
		}
		if len(holders) == 0 {
			continue
		}
		seen := make(map[uuid.UUID]bool, len(holders))
		subs := make([]uuid.UUID, 0, len(holders))
		for _, h := range holders {
			if !seen[h.SubscriptionID] {
				seen[h.SubscriptionID] = true
				subs = append(subs, h.SubscriptionID)
			}
		}
		out[ip] = subs
	}
	return out, nil
}

// guardCanarySubs 为 security 唯一诱饵人工批准提供账号活跃订阅查找与诱饵域名/IP 兜底配置。
type guardCanarySubs struct {
	sub      *subsvc.Service
	settings *settingssvc.Service
	node     *nodesvc.Service
}

var _ securitysvc.CanarySubLookup = guardCanarySubs{}

func (a guardCanarySubs) UserActiveSubscription(ctx context.Context, userID uuid.UUID) (securitysvc.CanarySubInfo, bool, error) {
	us, err := a.sub.ByUser(ctx, userID)
	if err != nil {
		return securitysvc.CanarySubInfo{}, false, err
	}
	if us.Current != nil && us.Current.Status == subsvc.StatusActive && !us.Current.Reseller {
		return securitysvc.CanarySubInfo{
			SubscriptionID: us.Current.ID,
			UserID:         us.Current.UserID,
			Active:         true,
			Reseller:       us.Current.Reseller,
		}, true, nil
	}
	for _, s := range us.Subscriptions {
		if s.Status == subsvc.StatusActive && !s.Reseller {
			return securitysvc.CanarySubInfo{
				SubscriptionID: s.ID,
				UserID:         s.UserID,
				Active:         true,
				Reseller:       s.Reseller,
			}, true, nil
		}
	}
	if us.Current != nil {
		return securitysvc.CanarySubInfo{
			SubscriptionID: us.Current.ID,
			UserID:         us.Current.UserID,
			Active:         us.Current.Status == subsvc.StatusActive,
			Reseller:       us.Current.Reseller,
		}, true, nil
	}
	return securitysvc.CanarySubInfo{}, false, nil
}

func (a guardCanarySubs) CanaryBaitDefaults(ctx context.Context) (hostZone, sniZone string, baitIPs []string) {
	if a.settings != nil {
		if raw := strings.TrimSpace(a.settings.SiteURL(ctx)); raw != "" {
			if u, err := url.Parse(raw); err == nil {
				if h := strings.TrimSpace(u.Hostname()); h != "" && net.ParseIP(h) == nil {
					hostZone = "canary." + h
					sniZone = "sni." + h
				}
			}
		}
	}
	if a.node != nil {
		if addrs, err := a.node.DefenseInfraAddrs(ctx); err == nil {
			for _, ip := range addrs {
				if parsed := net.ParseIP(strings.TrimSpace(ip)); parsed != nil {
					baitIPs = append(baitIPs, parsed.String())
				}
			}
		}
	}
	return hostZone, sniZone, baitIPs
}
