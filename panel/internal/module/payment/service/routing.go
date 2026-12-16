package service

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/aegispanel/aegis/internal/module/payment/model"
	"github.com/aegispanel/aegis/internal/module/payment/repo"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

type routeKey struct{ code, method string }
type routeMap map[routeKey]RouteHealth

type routeTracker struct {
	mu          sync.Mutex
	nextRefresh time.Time
	refreshing  bool
	evidence    []repo.RouteEvidence
	failures    map[routeKey]*routeFailures
}

type routeFailures struct {
	last   time.Time
	user   uuid.UUID
	paused bool
}

const (
	failureWindow = 2 * time.Minute
	pauseDuration = 2 * time.Minute
	recoveryEnd   = 10 * time.Minute
)

// 只接明确的技术错误。仅记最近一人，单人反复重试不能触发或延长暂停。
func (s *Service) noteRouteFailure(providerCode, method string, userID uuid.UUID) {
	if userID == uuid.Nil {
		return
	}
	r := &s.routing
	r.mu.Lock()
	defer r.mu.Unlock()
	now := s.now()
	if r.failures == nil {
		r.failures = make(map[routeKey]*routeFailures)
	}
	k := routeKey{providerCode, method}
	f := r.failures[k]
	if f == nil || now.Sub(f.last) >= recoveryEnd || (!f.paused && now.Sub(f.last) >= failureWindow) {
		r.failures[k] = &routeFailures{last: now, user: userID}
		return
	}
	if userID != f.user && (!f.paused || now.Sub(f.last) >= pauseDuration) {
		f.last, f.user, f.paused = now, userID, true
	}
}

// 聚合不是支付前提。每 30 秒至多一个请求刷新，其余用上次快照；查询失败退回中性权重。
func (s *Service) routeSnapshot(ctx context.Context) routeMap {
	r := &s.routing
	r.mu.Lock()
	now := s.now()
	if !r.refreshing && !now.Before(r.nextRefresh) {
		r.refreshing = true
		r.mu.Unlock()
		readCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		rows, err := s.repo.RecentRouteEvidence(readCtx, now.Add(-time.Hour))
		cancel()
		r.mu.Lock()
		r.refreshing = false
		r.nextRefresh = now.Add(30 * time.Second)
		r.evidence = rows
		if err != nil {
			r.evidence = nil
		}
	}
	defer r.mu.Unlock()
	return r.snapshot(s.now())
}

func (r *routeTracker) snapshot(now time.Time) routeMap {
	out := make(routeMap, len(r.evidence)+len(r.failures))
	for _, e := range r.evidence {
		k := routeKey{e.Code, e.Method}
		h := out.health(k)
		h.Samples, h.Successes = e.Samples, e.Successes
		// 平滑成功率：冷启动 50，实收越多越接近 100；不足三位用户的切换不扣分。
		misses := e.Samples - e.Successes
		if misses < 3 {
			misses = 0
		}
		h.Weight = max(5, 100*(e.Successes+2)/(e.Successes+misses+4))
		if e.Successes > 0 {
			h.Reason = "近期有实际到账"
		}
		if misses > 0 {
			h.State, h.Reason = "degraded", "多位用户改用其他渠道以同一方式付成，降低推荐权重"
			h.LastIssueAt = e.LastSwitch
		}
		out[k] = h
	}
	for k, f := range r.failures {
		age := now.Sub(f.last)
		h := out.health(k)
		switch {
		case age >= recoveryEnd || (!f.paused && age >= failureWindow):
			delete(r.failures, k)
			continue
		case !f.paused:
			h.State, h.Reason, h.Weight = "degraded", "近期发起支付出现技术错误", max(1, h.Weight/2)
		case age < pauseDuration:
			h.State, h.Reason, h.Weight = "paused", "多位用户发起支付遇到技术错误，暂时停用", 0
		default:
			h.State, h.Reason, h.Weight = "recovering", "暂停结束，少量试用", 2
		}
		last := f.last
		if h.LastIssueAt == nil || last.After(*h.LastIssueAt) {
			h.LastIssueAt = &last
		}
		out[k] = h
	}
	return out
}

func (m routeMap) health(k routeKey) RouteHealth {
	if h, ok := m[k]; ok {
		return h
	}
	return RouteHealth{Method: k.method, State: "healthy", Reason: "近期未发现异常", Weight: 50}
}

func (m routeMap) providerRoutes(p model.Provider) []RouteHealth {
	methods := providerMethods(providerRecord{Methods: p.Methods, DefaultMethod: p.DefaultMethod}, true)
	if len(methods) == 0 && p.Adapter != AdapterEpay && p.Adapter != AdapterOffline {
		methods = []string{""}
	}
	out := make([]RouteHealth, 0, len(methods))
	for _, method := range methods {
		out = append(out, m.health(routeKey{p.Code, method}))
	}
	return out
}

func (s *Service) routeMethods(ctx context.Context, methods []PaymentMethod, amount *decimal.Decimal) []PaymentMethod {
	groups := map[string][]int{}
	for i, p := range methods {
		if p.Method != "" {
			groups[p.Method] = append(groups[p.Method], i)
		}
	}
	var health routeMap
	for _, slots := range groups {
		if len(slots) < 2 {
			continue
		}
		if health == nil {
			health = s.routeSnapshot(ctx)
		}
		health.rank(methods, slots, amount, rand.IntN)
	}
	out := methods[:0]
	for _, p := range methods {
		if p.Provider != "" {
			out = append(out, p)
		}
	}
	return out
}

// 只回填本方式原有的位置；首选之外保持后台顺序。若停用会让这笔金额无路可付，保留兜底。
func (m routeMap) rank(methods []PaymentMethod, slots []int, amount *decimal.Decimal, draw func(int) int) {
	// 先看这笔钱能走哪些渠道。主收未达最低额时仍可比价，备用只在没有可付的常规渠道时出现。
	eligible := func(p PaymentMethod) bool {
		return amount == nil || !amount.IsPositive() || !amount.LessThan(p.MinAmount)
	}
	useBackup := true
	for _, i := range slots {
		p := methods[i]
		if p.routingRole != "backup" && eligible(p) && m.health(routeKey{p.Provider, p.Method}).Weight > 0 {
			useBackup = false
			break
		}
	}
	var candidates []PaymentMethod
	var weights []int
	primary := -1
	total := 0
	for _, i := range slots {
		p := methods[i]
		h := m.health(routeKey{p.Provider, p.Method})
		if h.Weight == 0 || (!useBackup && p.routingRole == "backup") {
			continue
		}
		w := h.Weight
		if !eligible(p) {
			w = 0
		} else if p.routingRole == "primary" && h.State == "healthy" {
			primary = len(candidates)
		}
		candidates = append(candidates, p)
		weights = append(weights, w)
		total += w
	}
	if total == 0 {
		return
	}
	if primary < 0 {
		ticket := draw(total)
		for i, w := range weights {
			ticket -= w
			if ticket < 0 {
				primary = i
				break
			}
		}
	}
	first := candidates[primary]
	copy(candidates[1:], candidates[:primary])
	candidates[0] = first
	for j, i := range slots {
		methods[i] = PaymentMethod{}
		if j < len(candidates) {
			methods[i] = candidates[j]
		}
	}
}
