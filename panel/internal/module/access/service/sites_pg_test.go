package service

// 网站汇总（sites.go）的用例：域名归网站的口径，与从逐行留证重算一天的 PostgreSQL 集成测试。

import (
	"context"
	"testing"
	"time"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

func TestSiteOf(t *testing.T) {
	for dst, want := range map[string]string{
		"www.youtube.com":                       "youtube.com",
		"youtube.com":                           "youtube.com",
		"rr1.sn-a.googlevideo.com.":             "googlevideo.com",
		"a.b.example.co.uk":                     "example.co.uk",
		"d1.cloudfront.net":                     "cloudfront.net", // 私有后缀不算，否则每个分发都是一个网站
		"s3.dualstack.us-east-1.amazonaws.com":  "amazonaws.com",
		"alice.github.io":                       "github.io",
		"203.0.113.7 sniffed:api.telegram.org":  "telegram.org",
		"2001:db8::1 sniffed:cdn.example.co.jp": "example.co.jp",
		"203.0.113.7":                           "",
		"2001:db8::1":                           "",
		"router.lan":                            "",
		"localhost":                             "",
		"co.uk":                                 "",
		"com":                                   "",
		".":                                     "",
	} {
		if got := siteOf(dst); got != want {
			t.Errorf("siteOf(%q) = %q，应为 %q", dst, got, want)
		}
	}
}

type fixedSite string

func (f fixedSite) Site(context.Context) (settingssvc.Site, error) {
	return settingssvc.Site{Timezone: string(f)}, nil
}

// 按站点时区切天；一份订阅一天里去同一网站的多个子域名、多个来源只算一次；全失败的不算；重跑结果不变。
func TestRefreshSitesPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	e.svc.UseSite(fixedSite("Asia/Shanghai"))
	// 上海 03-10 06:30，UTC 还在 03-09：昨天是 03-09（UTC 03-08 16:00 起），前天的行不该算进来
	now := time.Date(2026, 3, 9, 22, 30, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return now }
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 3, day, hour, minute, 0, 0, time.UTC) }
	ingest := func(end time.Time, bs ...Bucket) {
		t.Helper()
		if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{window(end, bs...)}}); err != nil {
			t.Fatal(err)
		}
	}
	ingest(at(8, 15, 0), bucket(1, "203.0.113.1", "old.example.com", 1, 0, at(8, 15, 0))) // 上海 03-08
	ingest(at(8, 17, 0),                                                                  // 上海 03-09
		bucket(1, "203.0.113.1", "www.example.com", 5, 0, at(8, 17, 0)),
		bucket(1, "203.0.113.2", "api.example.com", 5, 1, at(8, 17, 0)),
		bucket(2, "203.0.113.3", "example.com", 1, 0, at(8, 17, 0)),
		bucket(2, "203.0.113.3", "example.org", 9, 0, at(8, 17, 0)),
		bucket(3, "203.0.113.4", "dead.example.net", 4, 4, at(8, 17, 0)),
		bucket(4, "203.0.113.5", "198.51.100.7", 4, 0, at(8, 17, 0)))
	// 同一 UTC 日、同一目标，上海跨了两天：并成一行后两天都要算到
	ingest(at(9, 1, 0), bucket(5, "203.0.113.6", "both.example.org", 1, 0, at(9, 1, 0)))
	ingest(at(9, 20, 0), bucket(5, "203.0.113.6", "both.example.org", 1, 0, at(9, 20, 0)))

	for range 2 {
		if err := e.svc.RefreshSites(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	check := func(from, to string, users int64, want ...SiteVisit) {
		t.Helper()
		got, err := e.svc.TopSites(ctx, from, to, 10)
		if err != nil {
			t.Fatal(err)
		}
		if got.Users != users || len(got.Items) != len(want) {
			t.Fatalf("%s–%s：%+v", from, to, got)
		}
		for i := range want {
			if got.Items[i] != want[i] {
				t.Fatalf("%s–%s 第 %d 名 %+v，应为 %+v", from, to, i+1, got.Items[i], want[i])
			}
		}
	}
	check("2026-03-08", "2026-03-08", 0)
	check("2026-03-09", "2026-03-09", 4, SiteVisit{"example.com", 2}, SiteVisit{"example.org", 2}) // 1、2、4、5 四份；4 只连过 IP
	check("2026-03-10", "2026-03-10", 1, SiteVisit{"example.org", 1})
	check("2026-03-09", "2026-03-10", 5, SiteVisit{"example.org", 3}, SiteVisit{"example.com", 2})
	if day, err := e.svc.OldestSiteDay(ctx); err != nil || day != "2026-03-09" {
		t.Fatalf("最早一天 %q %v", day, err)
	}

	// 跟访问留证同一个保留期（缺省 90 天）
	if n, err := e.svc.PurgeRetention(ctx, "access_site_daily", now.AddDate(0, 0, 91), 100); err != nil || n != 2 {
		t.Fatalf("应清掉 03-09 的 2 行，留下 03-10：%d %v", n, err)
	}
}

// 夏令时从零点跳到一点的那天没有零点：两天仍各记各的，不互相覆盖。
func TestRefreshSitesSkippedMidnightPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	e.svc.UseSite(fixedSite("America/Santiago")) // 2026-09-06 从 01:00 开始（UTC 04:00）
	now := time.Date(2026, 9, 6, 18, 0, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return now }
	before, after := now.Add(-14*time.Hour-30*time.Minute), now.Add(-13*time.Hour-30*time.Minute)
	for end, b := range map[time.Time]Bucket{
		before: bucket(1, "203.0.113.1", "example.com", 1, 0, before), // 当地 09-05 23:30
		after:  bucket(2, "203.0.113.2", "example.org", 1, 0, after),  // 当地 09-06 01:30
	} {
		if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{window(end, b)}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.svc.RefreshSites(ctx, now); err != nil {
		t.Fatal(err)
	}
	for day, site := range map[string]string{"2026-09-05": "example.com", "2026-09-06": "example.org"} {
		got, err := e.svc.TopSites(ctx, day, day, 10)
		if err != nil || len(got.Items) != 1 || got.Items[0] != (SiteVisit{site, 1}) {
			t.Errorf("%s 应只有 %s：%+v %v", day, site, got, err)
		}
	}
}
