package service

import (
	"context"
	"strconv"
	"sync"
	"time"
)

// 名单命中告警：来源 IP 命中手动拦截名单（ip_deny）时提醒管理员。名单里的来源是管理员已经知道并拉黑的，
// 反复出现只需后台留记录，所以同一 IP 在 listHitQuiet（30 天）内只告第一次，之后照拦、只记访问日志。
// 一天最多逐个告 listHitDayMax 个来源，再多只发一条汇总，免得名单里的扫描段把告警中心和管理员群刷屏。
const (
	listHitDayMax = 50
	listHitQuiet  = 30 * 24 * time.Hour
	// listHitMemMax 是内存里最多记多少个告过的来源（没有 Redis 时靠它去重）；满了先丢掉过了静默期的
	listHitMemMax = 20000
)

type listHit struct {
	ip, scope, decision string
	// vendor 只给云厂商来源告警用：阿里云 / 腾讯云 / 华为云
	vendor string
}

// listHitTally 是待发的来源告警（热路径只动内存），零值可用。
// quiet 为 0 时按天去重（同一 IP 同一天只告一次）；大于 0 时同一 IP 在 quiet 内只告一次。
type listHitTally struct {
	mu       sync.Mutex
	quiet    time.Duration
	day      int64
	today    int
	last     map[string]time.Time
	pending  []listHit
	over     int
	overSent bool
}

func (t *listHitTally) rollover(now time.Time) {
	if t.last == nil {
		t.last = map[string]time.Time{}
	}
	day := now.Unix() / 86400
	if t.day == day {
		return
	}
	t.day, t.today, t.pending, t.over, t.overSent = day, 0, nil, 0, false
	for ip, at := range t.last {
		if !t.within(at, now) {
			delete(t.last, ip)
		}
	}
}

// within 报告上次告警时刻 at 是否还在去重窗口里。
func (t *listHitTally) within(at, now time.Time) bool {
	if t.quiet <= 0 {
		return at.Unix()/86400 == now.Unix()/86400
	}
	return now.Sub(at) < t.quiet
}

func (t *listHitTally) note(h listHit, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rollover(now)
	if at, ok := t.last[h.ip]; ok && t.within(at, now) {
		return
	}
	if t.today >= listHitDayMax {
		t.over++
		return
	}
	if len(t.last) >= listHitMemMax {
		return // 内存表满了（极少见）：宁可少告，不让内存无界涨
	}
	t.last[h.ip] = now
	t.today++
	t.pending = append(t.pending, h)
}

// take 取走待发的命中；超出上限且汇总还没发过时 overflow 为真（同时记为已发）。
func (t *listHitTally) take(now time.Time) (day int64, hits []listHit, overflow bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rollover(now)
	hits, t.pending = t.pending, nil
	if t.over > 0 && !t.overSent {
		t.overSent, overflow = true, true
	}
	return t.day, hits, overflow
}

// noteListHit 在热路径里登记一次手动拦截名单的 IP 命中（其他命中原因不算）。
func (s *Service) noteListHit(reason, scope, ip, decision string) {
	if reason != ReasonIPDeny || ip == "" {
		return
	}
	s.listHits.note(listHit{ip: ip, scope: scope, decision: decision}, s.clock())
}

// quietSeen 用 Redis 跨重启去重：键还在（ttl 内告过）为真。没有 Redis 或 Redis 出错时为假（内存表已去过重）。
func (s *Service) quietSeen(ctx context.Context, key string) bool {
	if s.redis == nil {
		return false
	}
	n, err := s.redis.Exists(ctx, key).Result()
	return err == nil && n > 0
}

// markQuiet 在告警发出去之后落下跨重启的去重键；失败只是可能多告一次。
func (s *Service) markQuiet(ctx context.Context, key string, ttl time.Duration) {
	if s.redis != nil {
		_ = s.redis.Set(ctx, key, 1, ttl).Err()
	}
}

// forget 撤销内存表里对 ip 的记录（告警没发出去时调），下次再命中会重新排队。
func (t *listHitTally) forget(ip string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.last[ip]; ok {
		delete(t.last, ip)
		if t.today > 0 {
			t.today--
		}
	}
}

// sendListHits 由 checkAlerts 调：把新命中名单的来源逐个告警（同一来源 30 天一次）。
func (s *Service) sendListHits(ctx context.Context) {
	day, hits, overflow := s.listHits.take(s.clock())
	d := strconv.FormatInt(day, 10)
	for _, h := range hits {
		key := "guard:listhit:" + h.ip
		if s.quietSeen(ctx, key) {
			continue
		}
		where, did := "订阅拉取", "已拦截"
		if h.scope == ScopeSite {
			where = "网站入口"
		}
		if h.decision != DecisionBlock {
			did = "监控模式未拦（本应拦截）"
		}
		if !s.send(ctx, Alert{
			Key:      "guard-listhit:" + h.ip + ":" + d,
			Title:    "拦截名单里的来源出现了",
			Server:   "订阅防御",
			Detail:   "来源 " + h.ip + " 命中拦截名单（" + where + "，" + did + "）。同一来源 30 天内只提醒这一次，之后照拦、只记访问日志。",
			Advice:   "到「安全 › 日志 › 访问日志 › 被拦截」看它拉了什么；要放行就从「安全 › 名单」删掉这条。",
			Severity: AlertWarn,
			Trace:    "ip=" + h.ip,
		}) {
			// 没发出去：不落去重，下次命中再告（否则这个来源 30 天都不会再提醒）
			s.listHits.forget(h.ip)
			continue
		}
		s.markQuiet(ctx, key, listHitQuiet)
	}
	if overflow {
		s.send(ctx, Alert{
			Key:      "guard-listhit-many:" + d,
			Title:    "拦截名单命中来源很多",
			Server:   "订阅防御",
			Detail:   "今天新出现的拦截名单来源已超过 " + strconv.Itoa(listHitDayMax) + " 个，之后不再逐个告警",
			Advice:   "到「安全 › 日志 › 访问日志 › 被拦截」按来源看明细；若是名单里的扫描段在持续扫，属正常拦截。",
			Severity: AlertInfo,
		})
	}
}
