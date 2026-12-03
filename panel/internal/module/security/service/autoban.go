package service

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"go.uber.org/zap"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/safehttp"
)

// 每日额度与自动临时封禁（2026-11-10 第 2 批，迁移 00127；两个开关缺省都关，用户定「开关不开，不然会误杀很多人」）。
//
// 每日额度：同一订阅令牌一天（北京时间）最多拉 sub_daily_pull_limit 次，超了按处置方式（监控只记、拦截回伪装 404）；
// 计数在 Redis（guard:daily:<日>:<令牌哈希前 32 位>，26 小时过期），Redis 不可用时不计不拦。令牌放行名单整体豁免。
//
// 自动临时封禁：只管订阅范围。同一来源网络（IPv4 原样、IPv6 /64）10 分钟内「坏请求」到了 auto_ban_hits 次，
// 且这个来源 7 天内没有成功拉过订阅、不在放行名单里，就写一条带到期时间的 IP 拦截（来源 auto），auto_ban_minutes 后自动失效。
// 坏请求 = 试了不存在 / 已失效的令牌（NoteDenied），或被判 猜链接、按来源限流、UA 黑名单、扫描器、风险评分拦截线；
// 每日额度超限与机房来源不算（前者是用户自己的客户端，后者常是正常用户的代理）。
// 监控模式下也写名单（名单在监控模式只记「本应拦」），便于先看会封到谁；判定热路径只计数、入队，封禁在后台循环里做。

const (
	autoBanWindow = 10 * time.Minute
	// 进程内最多跟踪这么多个来源；满了先清过期的，还满就整体清空
	autoBanMaxSources = 20000
	// 一次后台处理最多处理这么多个候选（每个要查一次 7 天拉取日志）
	autoBanBatch = 20
	// 查「7 天内有没有成功拉过」最多看这么多行
	autoBanFetchRows = 500
	autoBanLookback  = 7 * 24 * time.Hour
	// 每日额度计数在 Redis 里留 26 小时（跨过北京时间的一整天）
	dailyQuotaTTL = 26 * time.Hour
	// ActionAutoBan 是自动封禁写进审计的动作名
	ActionAutoBan = "guard.rule.auto_ban"
)

// autoBanCounts 是会累计到自动封禁的命中原因。
var autoBanCounts = map[string]bool{
	ReasonTokenEnum: true, ReasonRateIP: true, ReasonUADeny: true, ReasonScannerIP: true, ReasonScoreBlock: true,
}

type banEntry struct {
	start  time.Time
	n      int
	ip     string // 最近一次的完整地址（查拉取日志用）
	reason string
	queued bool
}

type banCandidate struct {
	src, ip, reason string
	n               int
}

// banTracker 数每个来源网络在窗口内的坏请求；到了阈值只入队一次（同一窗口内）。
type banTracker struct {
	mu   sync.Mutex
	m    map[string]*banEntry
	busy sync.Mutex // 后台处理同一时间只跑一趟
}

func newBanTracker() *banTracker { return &banTracker{m: map[string]*banEntry{}} }

// note 记一次坏请求；第一次到阈值时返回 true。
func (t *banTracker) note(src, ip, reason string, threshold int, now time.Time) (banCandidate, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.m[src]
	if e == nil || now.Sub(e.start) > autoBanWindow {
		if e == nil && len(t.m) >= autoBanMaxSources {
			for k, v := range t.m {
				if now.Sub(v.start) > autoBanWindow {
					delete(t.m, k)
				}
			}
			if len(t.m) >= autoBanMaxSources {
				t.m = map[string]*banEntry{}
			}
		}
		e = &banEntry{start: now}
		t.m[src] = e
	}
	e.n++
	e.ip = ip
	if reason != "" {
		e.reason = reason
	}
	if e.queued || e.n < threshold {
		return banCandidate{}, false
	}
	e.queued = true
	return banCandidate{src: src, ip: ip, reason: e.reason, n: e.n}, true
}

// noteBad 在热路径里记一次坏请求（只订阅范围、开关打开时）；到阈值的来源非阻塞入队，队列满了就丢（下个窗口再来）。
func (s *Service) noteBad(snap *snapshot, ip, reason string) {
	if !snap.autoBan || ip == "" {
		return
	}
	if c, ok := s.bans.note(sourceNet(ip), ip, reason, snap.autoBanHits, s.clock()); ok {
		select {
		case s.banQueue <- c:
		default:
		}
	}
}

// dailyPulls 给令牌今天的拉取次数加一并返回；Redis 不可用返回 0（不计不拦）。
func (s *Service) dailyPulls(ctx context.Context, hash string) int {
	if s.redis == nil || len(hash) < 32 {
		return 0
	}
	key := "guard:daily:" + s.clock().In(beijing).Format("20060102") + ":" + hash[:32]
	pipe := s.redis.Pipeline()
	n := pipe.Incr(ctx, key)
	pipe.Expire(ctx, key, dailyQuotaTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0
	}
	return int(n.Val())
}

// processBans 处理入队的封禁候选（后台循环每 10 秒调一次，自己起协程、同一时间只跑一趟）。
func (s *Service) processBans(ctx context.Context) {
	if len(s.banQueue) == 0 || !s.bans.busy.TryLock() {
		return
	}
	go func() {
		defer s.bans.busy.Unlock()
		var cands []banCandidate
		for len(cands) < autoBanBatch {
			select {
			case c := <-s.banQueue:
				cands = append(cands, c)
				continue
			default:
			}
			break
		}
		banned := 0
		for _, c := range cands {
			ok, err := s.autoBan(ctx, c)
			if err != nil {
				plog.From(ctx).Warn("自动封禁失败", zap.String("source", c.src), zap.Error(err))
				continue
			}
			if ok {
				banned++
			}
		}
		if banned == 0 {
			return
		}
		if err := s.Reload(ctx); err != nil {
			plog.From(ctx).Warn("自动封禁后重读名单失败，30 秒内会再读", zap.Error(err))
		}
		s.noteAutoBans(ctx, banned)
	}()
}

// autoBan 判一个候选能不能封、能就写名单与审计；返回是否真的封了（新写或延长）。
func (s *Service) autoBan(ctx context.Context, c banCandidate) (bool, error) {
	snap := s.snap.Load()
	if !snap.autoBan || s.behavior == nil {
		return false, nil
	}
	addr, err := netip.ParseAddr(c.ip)
	if err != nil {
		return false, nil
	}
	if snap.scopes[ScopeSubscription].ipAllow.has(addr) {
		return false, nil
	}
	// 不封自己：不是公网来源的地址（回环、内网、链路本地、运营商级 NAT 与 Tailscale 的 100.64/10 等——反代、容器、本机探活都从这里来，
	// 表与 safehttp 拦出网的同一张），以及登记在册的自家服务器和标成「自己的机器」的网段。读登记出错就这一轮不封，下一轮再判。
	if !safehttp.IsPublicAddr(addr) {
		return false, nil
	}
	own, err := s.IsOwnAddr(ctx, addr)
	if err != nil {
		return false, err
	}
	if own {
		return false, nil
	}
	now := s.clock()
	rows, err := s.behavior.FetchByIP(ctx, addr.Unmap().String(), now.Add(-autoBanLookback), autoBanFetchRows)
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if r.Result == "ok" || r.Result == "expired" {
			return false, nil // 7 天内成功拉过订阅：是正常用户，不封
		}
	}
	until := now.Add(snap.autoBanFor)
	note := fmt.Sprintf("自动封禁：10 分钟内坏请求 %d 次（%s）", c.n, reasonText(c.reason))
	// 封禁与审计同一个事务：审计写不进去就不封（不留下查不到来由的自动封禁），下一轮再判
	var banned bool
	err = s.inTx(ctx, func(ctx context.Context) error {
		ok, err := s.repo.UpsertAutoBan(ctx, model.Rule{Scope: ScopeSubscription, Value: c.src, Note: note, ExpiresAt: &until})
		if err != nil || !ok {
			return err
		}
		banned = true
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionAutoBan, ResourceType: "guard_rule", Data: map[string]any{
			"value": c.src, "hits": c.n, "reason": c.reason, "expires_at": until.UTC().Format(time.RFC3339), "mode": snap.mode,
		}})
	})
	if err != nil {
		return false, err
	}
	return banned, nil
}

// reasonText 是名单备注里的原因中文名（与前端 guard 的原因文案同口径，只列会触发自动封禁的几种）。
func reasonText(r string) string {
	switch r {
	case ReasonTokenEnum:
		return "猜订阅链接"
	case ReasonRateIP:
		return "超过每分钟上限"
	case ReasonUADeny:
		return "客户端黑名单"
	case ReasonScannerIP:
		return "公开扫描器"
	case ReasonScoreBlock:
		return "风险评分到拦截线"
	}
	return "试了不存在的链接"
}

// noteAutoBans 给告警中心记一条「今天自动封了几个来源」（提示级，按北京时间的天一条：同一天再封只刷新次数与正文，
// Telegram 撞去重键只发第一次）。
func (s *Service) noteAutoBans(ctx context.Context, n int) {
	if s.alerter == nil {
		return
	}
	day := s.clock().In(beijing).Format("20060102")
	s.mu.Lock()
	if s.autoBanDay != day {
		s.autoBanDay, s.autoBanToday = day, 0
	}
	s.autoBanToday += n
	total := s.autoBanToday
	s.mu.Unlock()
	s.send(ctx, Alert{
		Key:      "guard-autoban:" + day,
		Title:    "自动临时封禁了来源",
		Detail:   "今天已自动封禁 " + strconv.Itoa(total) + " 个订阅来源（坏请求太多、7 天内没成功拉过订阅）。",
		Advice:   "到「安全 › 名单」看「自动封禁」的条目；封错了直接删掉那一条。",
		Severity: AlertInfo,
	})
}
