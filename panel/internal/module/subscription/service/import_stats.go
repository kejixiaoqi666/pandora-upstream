package service

// 导入页统计：打开次数（按设备）、点「复制链接」、点哪个 App 的「一键导入」。
// 只是运营参考，不是账：存 Redis 的按天哈希（键 sub:import:<站点时区日期>，保留 40 天），没接 Redis 就不统计。
// 事件由页面脚本用 sendBeacon 报上来，只认前缀（不是秘密）和固定的事件名，名额外的一律丢弃。

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	importStatsTTL     = 40 * 24 * time.Hour
	importStatsMaxDays = 30
	importKeyPrefix    = "sub:import:"
)

// ImportDevices 与 ImportApps 是统计里认的取值（导入页脚本与后台展示用同一份）。
var (
	ImportDevices = []string{"ios", "android", "mac", "windows"}
	ImportApps    = []string{"clash-verge", "clash-meta-android", "clash-mi", "shadowrocket", "stash", "nextin", "hiddify", "sing-box"}
)

// UseImportStats 接上 Redis；不接则导入页照常工作、只是不统计。可选端口，不进 MissingPorts。
func (s *Service) UseImportStats(r redis.Cmdable) { s.importRDB = r }

func inList(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// importField 把事件规整成哈希字段；不认识的返回 ""。
func importField(kind, arg string) string {
	switch kind {
	case "view":
		if inList(ImportDevices, arg) {
			return "view:" + arg
		}
		return "view:other"
	case "copy":
		return "copy"
	case "open":
		if inList(ImportApps, arg) {
			return "open:" + arg
		}
	}
	return ""
}

func (s *Service) importDay(ctx context.Context, t time.Time) string {
	loc := time.UTC
	if s.settings == nil {
		return t.In(loc).Format("2006-01-02")
	}
	if site, err := s.settings.Site(ctx); err == nil {
		loc = siteLocation(site.Timezone)
	}
	return t.In(loc).Format("2006-01-02")
}

// NoteImportView 记一次导入页打开（device 由 UA 判出）。
func (s *Service) NoteImportView(ctx context.Context, device string) {
	s.noteImport(ctx, "view", device)
}

// NoteImportEvent 记页面脚本报上来的事件；前缀不对的丢弃。事件串是「copy」或「open:<app>」。
func (s *Service) NoteImportEvent(ctx context.Context, prefix, token, event string) {
	d, err := s.needDelivery()
	if err != nil || len(token) < minTokenLen {
		return
	}
	if ok, err := s.matchPrefix(ctx, d, prefix); err != nil || !ok {
		return
	}
	kind, arg, _ := strings.Cut(event, ":")
	s.noteImport(ctx, kind, arg)
}

func (s *Service) noteImport(ctx context.Context, kind, arg string) {
	field := importField(kind, arg)
	if s.importRDB == nil || field == "" {
		return
	}
	key := importKeyPrefix + s.importDay(ctx, s.clock())
	pipe := s.importRDB.Pipeline()
	pipe.HIncrBy(ctx, key, field, 1)
	pipe.Expire(ctx, key, importStatsTTL)
	_, _ = pipe.Exec(ctx) // 统计失败不影响页面
}

// ImportDay 是某一天的导入页统计。
type ImportDay struct {
	Date   string
	Views  map[string]int64 // 设备 → 次数（含 other）
	Copies int64
	Opens  map[string]int64 // App → 次数
}

// ImportStats 返回最近 days 天（含今天）的统计，日期从新到旧；没接 Redis 返回空。
func (s *Service) ImportStats(ctx context.Context, days int) ([]ImportDay, error) {
	if days < 1 {
		days = 1
	}
	if days > importStatsMaxDays {
		days = importStatsMaxDays
	}
	if s.importRDB == nil {
		return nil, nil
	}
	now := s.clock()
	out := make([]ImportDay, 0, days)
	cmds := make([]*redis.MapStringStringCmd, days)
	pipe := s.importRDB.Pipeline()
	dates := make([]string, days)
	for i := 0; i < days; i++ {
		dates[i] = s.importDay(ctx, now.AddDate(0, 0, -i))
		cmds[i] = pipe.HGetAll(ctx, importKeyPrefix+dates[i])
	}
	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		return nil, subErr(err)
	}
	for i, c := range cmds {
		day := ImportDay{Date: dates[i], Views: map[string]int64{}, Opens: map[string]int64{}}
		for f, v := range c.Val() {
			n := parseCount(v)
			switch {
			case strings.HasPrefix(f, "view:"):
				day.Views[f[5:]] = n
			case f == "copy":
				day.Copies = n
			case strings.HasPrefix(f, "open:"):
				day.Opens[f[5:]] = n
			}
		}
		out = append(out, day)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date > out[j].Date })
	return out, nil
}

func parseCount(s string) int64 {
	var n int64
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int64(r-'0')
	}
	return n
}
