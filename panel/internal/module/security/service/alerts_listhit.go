package service

import (
	"context"
	"strconv"
	"sync"
	"time"
)

// 名单命中告警：来源 IP 命中手动拦截名单（ip_deny）就提醒管理员。同一 IP 同一天（UTC）只告一次；
// 一天最多逐个告 listHitDayMax 个来源，再多只发一条汇总，免得名单里的扫描段把告警中心和管理员群刷屏。
const listHitDayMax = 50

type listHit struct {
	ip, scope, decision string
}

// listHitTally 是今天命中名单的来源与还没发出的告警（热路径只动内存），零值可用。
type listHitTally struct {
	mu       sync.Mutex
	day      int64
	seen     map[string]struct{}
	pending  []listHit
	over     int
	overSent bool
}

func (t *listHitTally) rollover(now time.Time) {
	if day := now.Unix() / 86400; t.day != day || t.seen == nil {
		t.day, t.seen, t.pending, t.over, t.overSent = day, map[string]struct{}{}, nil, 0, false
	}
}

func (t *listHitTally) note(h listHit, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rollover(now)
	if _, ok := t.seen[h.ip]; ok {
		return
	}
	if len(t.seen) >= listHitDayMax {
		t.over++
		return
	}
	t.seen[h.ip] = struct{}{}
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

// sendListHits 由 checkAlerts 调：把今天新命中名单的来源逐个告警。
func (s *Service) sendListHits(ctx context.Context) {
	day, hits, overflow := s.listHits.take(s.clock())
	d := strconv.FormatInt(day, 10)
	for _, h := range hits {
		where, did := "订阅拉取", "已拦截"
		if h.scope == ScopeSite {
			where = "网站入口"
		}
		if h.decision != DecisionBlock {
			did = "监控模式未拦（本应拦截）"
		}
		s.send(ctx, Alert{
			Key:      "guard-listhit:" + h.ip + ":" + d,
			Title:    "拦截名单里的来源出现了",
			Server:   "订阅防御",
			Detail:   "来源 " + h.ip + " 命中拦截名单（" + where + "，" + did + "）",
			Advice:   "到「安全 › 日志 › 访问日志 › 被拦截」看它拉了什么；要放行就从「安全 › 名单」删掉这条。",
			Severity: AlertWarn,
			Trace:    "ip=" + h.ip,
		})
	}
	if overflow {
		s.send(ctx, Alert{
			Key:      "guard-listhit-many:" + d,
			Title:    "拦截名单命中来源很多",
			Server:   "订阅防御",
			Detail:   "今天命中拦截名单的来源已超过 " + strconv.Itoa(listHitDayMax) + " 个，之后不再逐个告警",
			Advice:   "到「安全 › 日志 › 访问日志 › 被拦截」按来源看明细；若是名单里的扫描段在持续扫，属正常拦截。",
			Severity: AlertInfo,
		})
	}
}
