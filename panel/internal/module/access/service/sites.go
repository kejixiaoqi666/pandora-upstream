package service

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/aegispanel/aegis/internal/module/access/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// siteDayMax 是每天最多存的网站数：长尾里几乎都是只有一份订阅去过的域名，排行用不上。
const siteDayMax = 500

// sniffedMark 隔开真实地址与嗅探出的域名（节点端 pdnd/kernel 的 sniffedAccessHost）。
const sniffedMark = " sniffed:"

// SiteReader 给站点时区（settings 实现）。
type SiteReader interface {
	Site(ctx context.Context) (settingssvc.Site, error)
}

// UseSite 接上站点时区的读取端（启动装配时调用，不并发安全）。
func (s *Service) UseSite(r SiteReader) { s.site = r }

// SiteVisits 是一段时间的网站排行。Users 按天去重后相加：一份订阅一天去过同一个网站算一次。
type SiteVisits struct {
	Users int64 // 每天有访问记录的订阅数之和
	Items []SiteVisit
}

// SiteVisit 是一个网站。
type SiteVisit struct {
	Site  string
	Users int64
}

// RefreshSites 从逐行留证重算站点时区今天与昨天的网站汇总。只算这两天：更早的行已经或即将打包，数字也不再变。
func (s *Service) RefreshSites(ctx context.Context, now time.Time) error {
	if s.site == nil {
		return errors.New("access: 没接站点时区")
	}
	site, err := s.site.Site(ctx)
	if err != nil {
		return err
	}
	loc, err := time.LoadLocation(site.Timezone)
	if err != nil {
		return fmt.Errorf("access: 站点时区 %q 无法解析: %w", site.Timezone, err)
	}
	y, m, d := now.In(loc).Date()
	for back := 1; back >= 0; back-- {
		day := time.Date(y, m, d-back, 0, 0, 0, 0, time.UTC) // 只当日期用
		if err := s.refreshSiteDay(ctx, day.Format(time.DateOnly), dayStart(day, loc), dayStart(day.AddDate(0, 0, 1), loc)); err != nil {
			return fmt.Errorf("网站汇总 %s: %w", day.Format(time.DateOnly), err)
		}
	}
	return nil
}

// dayStart 是 day 这个日期在 loc 里的第一个时刻。夏令时跳过零点的那天（如 America/Santiago）
// time.Date 会退回前一天 23 点，这时取时区切换的那一刻。
func dayStart(day time.Time, loc *time.Location) time.Time {
	t := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc)
	if t.Day() != day.Day() {
		_, t = t.ZoneBounds()
	}
	return t
}

func (s *Service) refreshSiteDay(ctx context.Context, day string, from, to time.Time) error {
	return s.tx.Do(ctx, func(ctx context.Context) error {
		var dayUsers, current int64
		users := map[string]int64{}
		seen := map[string]bool{} // 当前这份订阅去过的网站
		err := s.repo.EachVisit(ctx, from, to, func(uid int64, dst string) {
			if uid != current {
				current = uid
				dayUsers++
				clear(seen)
			}
			if site := siteOf(dst); site != "" && !seen[site] {
				seen[site] = true
				users[site]++
			}
		})
		if err != nil {
			return err
		}
		rows := make([]repo.SiteRow, 0, len(users))
		for site, n := range users {
			rows = append(rows, repo.SiteRow{Site: site, Users: n})
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].Users != rows[j].Users {
				return rows[i].Users > rows[j].Users
			}
			return rows[i].Site < rows[j].Site
		})
		return s.repo.ReplaceSiteDay(ctx, day, dayUsers, rows[:min(len(rows), siteDayMax)])
	})
}

// TopSites 读 [from, to]（站点时区的日期，含两端）里访问的订阅最多的网站。
func (s *Service) TopSites(ctx context.Context, from, to string, limit int) (SiteVisits, error) {
	rows, err := s.repo.TopSites(ctx, from, to, limit)
	if err != nil {
		return SiteVisits{}, err
	}
	out := SiteVisits{Items: make([]SiteVisit, 0, len(rows))}
	for _, r := range rows {
		out.Items = append(out.Items, SiteVisit(r))
	}
	out.Users, err = s.repo.SiteDayUsers(ctx, from, to)
	return out, err
}

// OldestSiteDay 是有网站汇总的最早一天（站点时区的日期），没有为空串。
func (s *Service) OldestSiteDay(ctx context.Context) (string, error) {
	return s.repo.OldestSiteDay(ctx)
}

// siteOf 把留证里的目标归到网站（可注册域名）：www.a.example.co.uk → example.co.uk。
// 只看 ICANN 后缀，托管商自己登记的私有后缀不算：x1.cloudfront.net 与 x2.cloudfront.net 是同一个网站。
// 目标是 IP、单段主机名、内网域名（后缀不在公共后缀表里）时没有网站，返回空串。
func siteOf(dst string) string {
	if _, domain, ok := strings.Cut(dst, sniffedMark); ok {
		dst = domain
	}
	dst = strings.TrimSuffix(dst, ".")
	if _, err := netip.ParseAddr(dst); err == nil {
		return ""
	}
	suffix, _ := publicsuffix.PublicSuffix(dst)
	for {
		// 对后缀本身再查一次：私有后缀的中间层（us-east-1.amazonaws.com）第一次会误报成 ICANN 的
		if s, icann := publicsuffix.PublicSuffix(suffix); icann && s == suffix {
			break
		}
		_, parent, ok := strings.Cut(suffix, ".")
		if !ok {
			return ""
		}
		suffix, _ = publicsuffix.PublicSuffix(parent)
	}
	rest, ok := strings.CutSuffix(dst, "."+suffix)
	if !ok || rest == "" {
		return ""
	}
	return rest[strings.LastIndexByte(rest, '.')+1:] + "." + suffix
}
