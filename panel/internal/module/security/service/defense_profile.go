package service

// 来源画像（DEF-303 行为特征、DEF-304 联合画像）：把节点上报的信号、来源归类和面板侧的登录佐证合成「评分 + 证据」。
// 评分只是建议，不直接处置；纯计算在 internal/pkg/defprofile。

import (
	"context"
	"net/netip"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/defprofile"
)

const (
	// DefenseProfileWindowDays 是画像读小时汇总的回看天数：节点今天的行为看 30 天就够，小时汇总本身留得更久（retention.go）。
	DefenseProfileWindowDays = 30
	// defenseInboundWindowDays 是「最近碰过几个入站」的回看天数：窗口短才说明是在横扫，太长会把换过节点的真用户也算进去。
	defenseInboundWindowDays = 3
	// defenseProfileMaxSources 是一次画像最多处理的来源数。
	defenseProfileMaxSources = 200
)

// LoginCorroboration 是面板侧的登录佐证：某个 IP 上最近出现过多少个不同账号（审计里用户身份的操作，不含管理员）。
// 实现在装配处把审计服务适配进来；node 只拿到账号个数，拿不到账号 id。
type LoginCorroboration interface {
	// AccountsByIP 返回 since 以来每个 IP 上的不同账号数；没出现过的 IP 不在结果里。键用 netip 规范写法。
	AccountsByIP(ctx context.Context, ips []string, since time.Time) (map[string]int, error)
}

// UseLoginCorroboration 只在启动装配时调用。没装配时画像里不带面板佐证。
func (s *Service) UseLoginCorroboration(l LoginCorroboration) { s.logins = l }

// ProfileSources 给一批来源（总览里的写法：IPv4 地址，IPv6 带 /64）算画像，返回值的键是传入的原文。
// 读不到的部分按「没有数据」处理，不报错：画像是辅助信息，不该拖垮调用方。
func (s *Service) ProfileSources(ctx context.Context, sources []string) map[string]defprofile.Result {
	out := map[string]defprofile.Result{}
	type target struct {
		raw  string
		addr netip.Addr
	}
	var targets []target
	var texts []string
	for _, raw := range sources {
		if len(targets) >= defenseProfileMaxSources {
			break
		}
		a, err := netip.ParseAddr(strings.TrimSuffix(raw, "/64"))
		if err != nil {
			continue
		}
		a = a.Unmap().WithZone("")
		if a.Is6() {
			a = netip.PrefixFrom(a, 64).Masked().Addr() // 来源键：IPv6 按 /64 前缀
		}
		targets = append(targets, target{raw: raw, addr: a})
		texts = append(texts, sourceQuery(a))
	}
	if len(targets) == 0 {
		return out
	}
	now := s.clock().UTC()
	hourRows, err := s.repo.DefenseSourceHours(ctx, texts, now.AddDate(0, 0, -DefenseProfileWindowDays))
	if err != nil {
		return out
	}
	hoursBy := map[string][]defprofile.Hour{}
	for _, r := range hourRows {
		hoursBy[r.Source] = append(hoursBy[r.Source], defprofile.Hour{
			Start: r.HourStart.UTC(), Server: r.ServerID, Scenario: r.Scenario, Count: r.EventCount, MaxLevel: r.MaxLevel, Authenticated: r.Authenticated,
			PortPairs: r.PortPairs, PortSame: r.PortSame, PortSeq: r.PortSeq, Detail: r.Detail, DistinctCredentials: r.DistinctCredentials,
		})
	}
	inbounds, err := s.repo.DefenseSourceInbounds(ctx, texts, now.AddDate(0, 0, -defenseInboundWindowDays))
	if err != nil {
		inbounds = nil
	}

	// 面板登录佐证：审计按完整 IP 记，IPv6 来源是 /64 前缀，对不上，所以只查 IPv4。
	accounts := map[string]int{}
	asked := false
	if s.logins != nil {
		var v4 []string
		for _, t := range targets {
			if t.addr.Is4() {
				v4 = append(v4, t.addr.String())
			}
		}
		if len(v4) > 0 {
			if m, err := s.logins.AccountsByIP(ctx, v4, now.AddDate(0, 0, -DefenseProfileWindowDays)); err == nil {
				accounts, asked = m, true
			}
		}
	}

	for _, t := range targets {
		key := t.addr.String() // 与库里 host(source) 同写法
		panel := defprofile.NoPanelData
		if asked && t.addr.Is4() {
			panel = accounts[key]
		}
		class := s.classify(ctx, t.addr)
		out[t.raw] = defprofile.Profile(defprofile.Input{Hours: hoursBy[key], Inbounds: inbounds[key], Class: class, PanelAccounts: panel})
	}
	return out
}

// sourceQuery 是来源在库里的写法：IPv4 地址，IPv6 的 /64 前缀。
func sourceQuery(a netip.Addr) string {
	if a.Is6() {
		return netip.PrefixFrom(a, 64).String()
	}
	return a.String()
}
