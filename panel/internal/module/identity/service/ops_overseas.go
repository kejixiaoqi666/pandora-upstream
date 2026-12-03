package service

import (
	"context"
	"sort"
	"strings"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/geoip"
	"github.com/google/uuid"
)

// 境外注册观察（2026-11-10 第 3 批，对照订阅网关的「海外注册」）：时间窗内注册 IP 在境外的账号名单与汇总。
// 只是观察：开 VPN 注册很常见，不改风险等级、不自动处置（与画像里的「境外注册」同一条规则，见 registeredPlace）。
// 同一注册 IP 上注册过 SharedEgressRegistrations 个以上账号的是共用出口，不判境外，只计数。
// 「已转正」= 当前订阅主流量行已用 ≥ 1 GiB（真的在用，不只是领了试用）。

const (
	OverseasWindow7d  = "7d"
	OverseasWindow30d = "30d"
	OverseasWindow90d = "90d"
	// OverseasListMax 是名单最多列出的账号数（汇总不受限）
	OverseasListMax = 500
	// OverseasConvertedBytes 是「已转正」的已用流量门槛
	OverseasConvertedBytes int64 = 1 << 30
)

// OverseasSignup 是名单里的一个境外注册账号。
type OverseasSignup struct {
	UserID       uuid.UUID
	Email        string
	Status       string
	RegisteredAt time.Time
	IP           string
	Geo          string
	Kind         string
	// SameIP 是同一注册 IP 上的注册账号数（含本人）
	SameIP int
	// TrafficUsed 是当前订阅主流量行的已用字节；没有订阅为 nil
	TrafficUsed *int64
	Converted   bool
}

// OverseasCountry 是按注册国家 / 地区的汇总。
type OverseasCountry struct {
	Country   string
	Accounts  int
	Converted int
}

// OverseasReport 是境外注册观察的结果。
type OverseasReport struct {
	Window string
	Since  time.Time
	// Registered 是窗口内读到的注册数；Capped 为真表示超过 auditsvc.RegistrationScanMax，只看了最新的这些
	Registered int
	Capped     bool
	// Overseas 是判为境外的账号数（不含共用出口）；SharedSkipped 是境外但落在共用出口上、没算进去的；Unknown 是查不到归属地的
	Overseas      int
	SharedSkipped int
	Unknown       int
	Converted     int
	Countries     []OverseasCountry
	Items         []OverseasSignup
	// ItemsCapped 为真表示名单只列了最新的 OverseasListMax 个
	ItemsCapped bool
}

// overseasPick 是纯函数部分：按归属地与共用出口把注册记录分拣成境外名单（新的在前）与计数。
func overseasPick(regs []auditsvc.Registration, locate func(string) geoip.Location) (picked []OverseasSignup, shared, unknown int) {
	seen := make(map[uuid.UUID]bool, len(regs))
	for _, r := range regs {
		if seen[r.UserID] {
			continue
		}
		seen[r.UserID] = true
		if r.IP == "" {
			unknown++
			continue
		}
		loc := locate(r.IP)
		switch loc.Country {
		case "":
			unknown++
			continue
		case "中国", "香港", "澳门":
			continue
		}
		if r.SameIP >= auditsvc.SharedEgressRegistrations {
			shared++
			continue
		}
		picked = append(picked, OverseasSignup{
			UserID: r.UserID, RegisteredAt: r.At, IP: r.IP, Geo: loc.Display, Kind: string(loc.Kind), SameIP: r.SameIP,
		})
	}
	return picked, shared, unknown
}

// overseasCountries 按国家汇总（账号多的在前，同数按国家名）。
func overseasCountries(items []OverseasSignup) []OverseasCountry {
	by := map[string]*OverseasCountry{}
	for _, it := range items {
		c := strings.SplitN(it.Geo, " ", 2)[0]
		if by[c] == nil {
			by[c] = &OverseasCountry{Country: c}
		}
		by[c].Accounts++
		if it.Converted {
			by[c].Converted++
		}
	}
	out := make([]OverseasCountry, 0, len(by))
	for _, c := range by {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Accounts != out[j].Accounts {
			return out[i].Accounts > out[j].Accounts
		}
		return out[i].Country < out[j].Country
	})
	return out
}

func (s *Service) overseasWindow(window string) (string, time.Time, error) {
	window = strings.TrimSpace(window)
	if window == "" {
		window = OverseasWindow30d
	}
	days := map[string]int{OverseasWindow7d: 7, OverseasWindow30d: 30, OverseasWindow90d: 90}[window]
	if days == 0 {
		return "", time.Time{}, errs.Invalid(map[string]string{"window": "只支持 7d、30d 或 90d"})
	}
	return window, s.now().Add(-time.Duration(days) * 24 * time.Hour), nil
}

// OverseasSignups 返回时间窗内注册 IP 在境外的账号（只读，不写审计：与访问日志、画像同口径，用户 10-21 定读取不记）。
func (s *Service) OverseasSignups(ctx context.Context, window string) (OverseasReport, error) {
	if _, err := principal(ctx); err != nil {
		return OverseasReport{}, err
	}
	win, since, err := s.overseasWindow(window)
	if err != nil {
		return OverseasReport{}, err
	}
	regs, err := s.ops.Registrations(ctx, since)
	if err != nil {
		return OverseasReport{}, err
	}
	picked, shared, unknown := overseasPick(regs, s.geo.Lookup)
	rep := OverseasReport{
		Window: win, Since: since, Registered: len(regs), Capped: len(regs) >= auditsvc.RegistrationScanMax,
		Overseas: len(picked), SharedSkipped: shared, Unknown: unknown, Items: []OverseasSignup{}, Countries: []OverseasCountry{},
	}
	if len(picked) == 0 {
		return rep, nil
	}
	if err := s.fillOverseas(ctx, picked); err != nil {
		return OverseasReport{}, err
	}
	for _, it := range picked {
		if it.Converted {
			rep.Converted++
		}
	}
	rep.Countries = overseasCountries(picked)
	if len(picked) > OverseasListMax {
		picked, rep.ItemsCapped = picked[:OverseasListMax], true
	}
	rep.Items = picked
	return rep, nil
}

// fillOverseas 批量补邮箱、状态与当前订阅的已用流量（各一条 SQL，与人数无关）。
func (s *Service) fillOverseas(ctx context.Context, items []OverseasSignup) error {
	ids := make([]uuid.UUID, len(items))
	for i, it := range items {
		ids[i] = it.UserID
	}
	users, err := s.repo.UsersByIDs(ctx, ids)
	if err != nil {
		return err
	}
	type who struct{ email, status string }
	byID := make(map[uuid.UUID]who, len(users))
	for _, u := range users {
		byID[u.ID] = who{u.Email, u.Status}
	}
	subs, err := s.needSubs()
	if err != nil {
		return err
	}
	used, err := subs.TrafficUsed(ctx, ids)
	if err != nil {
		return err
	}
	for i := range items {
		w := byID[items[i].UserID]
		items[i].Email, items[i].Status = w.email, w.status
		if v, ok := used[items[i].UserID]; ok {
			items[i].TrafficUsed = &v
			items[i].Converted = v >= OverseasConvertedBytes
		}
	}
	return nil
}
