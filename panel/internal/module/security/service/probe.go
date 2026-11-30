package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 探测路径统计（G8）：nginx 给面板域名写的访问日志特意不记路径，看不到扫描器在撞什么。
// 这里由面板自己记「没有匹配任何路由」的请求，只留净化后的路径和客户端类别，不留来源 IP、令牌、查询串。
//
// 净化规则：令牌形状的路径段（16 位以上的字母数字下划线连字符、8 位以上的十六进制、UUID）换成 ***，
// 后台路径前缀也是这个形状，所以不会落库；每段最多 40 个字符，最多 6 段，整条最多 128 个字符；非 ASCII 与控制字符换成 ?。
// 不同来源数用 Redis HyperLogLog 估算（只存哈希，取不回 IP）。
// 防撑表：缓冲里最多 probeBufferCap 个键；每天最多 probeMaxPathsPerDay 个新键，超出的丢弃（扫描器造随机路径时表不会涨）。

const (
	probeBufferCap      = 2000
	probeMaxPathsPerDay = 500
	probeSegMax         = 40
	probeSegCount       = 6
	probePathMax        = 128
	probeKeyTTL         = 72 * time.Hour
	probeReportLimit    = 100
)

type probeKey struct{ path, ua string }

type probeAgg struct {
	hits        int
	first, last time.Time
}

// probeTools 是常见的扫描与抓取工具关键词，按顺序命中第一个；类别名就是关键词，数量固定，不随客户端传来的内容膨胀。
var probeTools = []string{
	"zgrab", "masscan", "nmap", "nuclei", "sqlmap", "nikto", "gobuster", "dirb", "wfuzz", "censys", "shodan", "leakix", "l9explore",
	"netcraft", "expanse", "internet-measurement", "python-requests", "python-urllib", "aiohttp", "go-http-client", "fasthttp",
	"curl", "wget", "okhttp", "apache-httpclient", "java", "libwww", "scrapy", "node-fetch", "axios", "httpx", "postman", "headless",
}

// probeUAClass 把用户代理归成固定的几类：工具名、browser、empty、other。
func probeUAClass(ua string) string {
	u := strings.ToLower(strings.TrimSpace(ua))
	if u == "" || u == "-" {
		return "empty"
	}
	for _, t := range probeTools {
		if strings.Contains(u, t) {
			return t
		}
	}
	if strings.Contains(u, "mozilla/") {
		return "browser"
	}
	return "other"
}

// looksSecret 判断一个路径段是不是令牌 / 前缀 / 后台路径前缀的形状。
func looksSecret(seg string) bool {
	if len(seg) >= 8 && isHex(seg) {
		return true
	}
	if len(seg) < 16 {
		return false
	}
	for _, c := range seg {
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// sanitizeProbePath 净化请求路径（只取路径部分，查询串与片段在调用前就不在 URL.Path 里；这里保险再截一次）。
func sanitizeProbePath(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	var b strings.Builder
	for _, r := range raw {
		if r < 0x20 || r > 0x7e {
			b.WriteByte('?')
			continue
		}
		b.WriteRune(r)
	}
	var segs []string
	for _, seg := range strings.Split(b.String(), "/") {
		if seg == "" {
			continue
		}
		if len(segs) == probeSegCount {
			segs = append(segs, "…")
			break
		}
		switch {
		case looksSecret(seg):
			seg = "***"
		case len(seg) > probeSegMax:
			seg = seg[:probeSegMax] + "…"
		}
		segs = append(segs, seg)
	}
	out := "/" + strings.Join(segs, "/")
	if len(out) > probePathMax {
		out = out[:probePathMax-3] + "..."
	}
	return out
}

func probeRedisKey(day, path, ua string) string {
	h := sha256.Sum256([]byte(path + "\x00" + ua))
	return "guard:probe:" + day + ":" + hex.EncodeToString(h[:8])
}

// NoteProbe 记一次没匹配任何路由的请求。热路径上只动进程内缓冲和一次 HyperLogLog 追加，不碰库。
func (s *Service) NoteProbe(ctx context.Context, ip, ua, rawPath string) {
	if reqmeta.From(ctx).Ops {
		return
	}
	path, cls := sanitizeProbePath(rawPath), probeUAClass(ua)
	now := s.clock()
	s.pmu.Lock()
	k := probeKey{path, cls}
	a := s.probes[k]
	if a == nil {
		if len(s.probes) >= probeBufferCap {
			s.pdropped++
			s.pmu.Unlock()
			return
		}
		a = &probeAgg{first: now}
		s.probes[k] = a
	}
	a.hits++
	a.last = now
	s.pmu.Unlock()
	if s.redis != nil && ip != "" {
		// 建键的同时就给期限：这条路径不要登录，谁都能用随便写的路径造出新键；期限只等落库时再补的话，
		// 当天超过上限被丢掉的路径（见 flushProbes）就成了永不过期的键
		pipe := s.redis.Pipeline()
		key := probeRedisKey(now.In(beijing).Format("20060102"), path, cls)
		pipe.PFAdd(ctx, key, ip)
		pipe.Expire(ctx, key, probeKeyTTL)
		_, _ = pipe.Exec(ctx)
	}
}

// flushProbes 把缓冲里的探测汇总落库。每天新增的键超过上限就丢弃多出来的。
func (s *Service) flushProbes(ctx context.Context) {
	s.pmu.Lock()
	pending, dropped := s.probes, s.pdropped
	s.probes, s.pdropped = map[probeKey]*probeAgg{}, 0
	s.pmu.Unlock()
	if len(pending) == 0 {
		return
	}
	now := s.clock().In(beijing)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, beijing)
	existing, err := s.repo.ProbeKeysOfDay(ctx, day)
	if err != nil {
		plog.From(ctx).Warn("读取探测路径当日键失败，这批丢弃", zap.Error(err))
		return
	}
	rows := make([]repo.ProbeRow, 0, len(pending))
	var overflow []string // 超过当天上限、不落库的路径在 Redis 里的键：留着没用，这一趟就删掉
	for k, a := range pending {
		if _, ok := existing[[2]string{k.path, k.ua}]; !ok {
			if len(existing) >= probeMaxPathsPerDay {
				dropped += a.hits
				overflow = append(overflow, probeRedisKey(day.Format("20060102"), k.path, k.ua))
				continue
			}
			existing[[2]string{k.path, k.ua}] = struct{}{}
		}
		rows = append(rows, repo.ProbeRow{Day: day, Path: k.path, UAClass: k.ua, Hits: a.hits, FirstAt: a.first, LastAt: a.last})
	}
	s.probeSources(ctx, day, rows, overflow)
	if err := s.repo.UpsertProbes(ctx, rows); err != nil {
		plog.From(ctx).Warn("探测路径落库失败", zap.Int("n", len(rows)), zap.Error(err))
	}
	if dropped > 0 {
		plog.From(ctx).Warn("探测路径超过上限，丢弃了一部分", zap.Int("dropped", dropped))
	}
}

// probeSources 给要落库的行补上不同来源数（HyperLogLog 估算），并删掉不落库的那些键；一趟往返，读不到就留 0。
func (s *Service) probeSources(ctx context.Context, day time.Time, rows []repo.ProbeRow, overflow []string) {
	if s.redis == nil || len(rows)+len(overflow) == 0 {
		return
	}
	pipe := s.redis.Pipeline()
	counts := make([]*redis.IntCmd, len(rows))
	for i, r := range rows {
		counts[i] = pipe.PFCount(ctx, probeRedisKey(day.Format("20060102"), r.Path, r.UAClass))
	}
	if len(overflow) > 0 {
		pipe.Unlink(ctx, overflow...)
	}
	_, _ = pipe.Exec(ctx)
	for i, c := range counts {
		if n, err := c.Result(); err == nil {
			rows[i].Sources = int(n)
		}
	}
}

// ProbePath 是报告里的一行：一个净化后路径在窗口内的合计。
type ProbePath struct {
	Path    string
	Hits    int64
	Sources int
	Classes []Count // 客户端类别，次数从多到少
	LastAt  time.Time
}

// ProbeReport 是探测路径报告。
type ProbeReport struct {
	Days    int
	Hits    int64
	Paths   int // 窗口内不同路径数（最多 probeReportLimit 条明细，这里是明细条数）
	Classes []Count
	Rows    []ProbePath
}

// ProbeReportOf 取近 days 天（1–30）的探测路径报告。
func (s *Service) ProbeReportOf(ctx context.Context, days int) (ProbeReport, error) {
	if days < 1 || days > 30 {
		return ProbeReport{}, errs.Invalid(map[string]string{"days": "填 1 到 30"})
	}
	now := s.clock().In(beijing)
	since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, beijing).AddDate(0, 0, -(days - 1))
	sums, err := s.repo.ProbeSums(ctx, since, probeReportLimit)
	if err != nil {
		return ProbeReport{}, err
	}
	classes, err := s.repo.ProbeClassSums(ctx, since)
	if err != nil {
		return ProbeReport{}, err
	}
	out := ProbeReport{Days: days, Classes: make([]Count, 0, len(classes)), Rows: make([]ProbePath, 0, len(sums))}
	for _, c := range classes {
		out.Classes = append(out.Classes, Count{Name: c.UAClass, N: int(c.Hits)})
		out.Hits += c.Hits
	}
	for _, x := range sums {
		out.Rows = append(out.Rows, ProbePath{Path: x.Path, Hits: x.Hits, Sources: x.Sources, Classes: parseClasses(x.Classes), LastAt: x.LastAt})
	}
	out.Paths = len(out.Rows)
	return out, nil
}

// parseClasses 解析 "curl:12,browser:3"。
func parseClasses(s string) []Count {
	var out []Count
	for _, part := range strings.Split(s, ",") {
		name, n, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		v, err := strconv.Atoi(n)
		if err != nil {
			continue
		}
		out = append(out, Count{Name: name, N: v})
	}
	return out
}

// purgeProbes 删保留期外的探测行。
func (s *Service) purgeProbes(ctx context.Context) {
	r, err := settingssvc.ReadRetention(ctx, s.retention)
	if err != nil {
		plog.From(ctx).Warn("读数据保留设置失败，这一轮不清理探测路径", zap.Error(err))
		return
	}
	if _, err := s.repo.PurgeProbes(ctx, s.clock().AddDate(0, 0, -r.Get(settingssvc.RetentionGuardEvents))); err != nil {
		plog.From(ctx).Warn("清理探测路径失败", zap.Error(err))
	}
}
