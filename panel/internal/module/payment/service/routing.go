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

// routeMap 是一次快照：routes 按渠道 × 方式；unreachable 是定时连通测试连续没连通、整个渠道暂停的（渠道代号 → 最近一次没连通的时刻）。
type routeMap struct {
	routes      map[routeKey]RouteHealth
	unreachable map[string]time.Time
}

type routeTracker struct {
	mu          sync.Mutex
	nextRefresh time.Time
	refreshing  bool
	evidence    []repo.RouteEvidence
	failures    map[routeKey]*routeFailures
	pings       []repo.PingStreak // 定时连通测试连续没连通的记录，库里 payment_provider_pings 的副本：跨重启以库为准
	pingGen     int               // notePings 每记一轮加一，免得刷新时读到的旧记录盖掉刚记的
	pingsLoaded bool              // 读到过一次库里的暂停记录；之前（刚重启）别的请求要等正在进行的那次刷新
	refreshDone chan struct{}     // 正在进行的刷新做完时关闭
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
	// PingDownAfter 是定时连通测试连续没连通几次算连不通：选渠道里暂停这个渠道，系统状态判不可用、进告警。一次可能只是网络抖动。
	PingDownAfter = 2
	// pingStale 之前最后一次没连通的记录不再算数：没连通的渠道 5 分钟复测一次、平常每小时一次，隔这么久没测说明测试停了很久
	// （如面板长时间停机），旧的暂停不再作数，旧的一次没连通也不和新的一次连成两次。
	pingStale = 2 * time.Hour
)

// notePings 把一轮定时连通测试的结果记进库：没连通的次数累加，连通的清零；这一轮没列出的渠道（停收新单、删了、改成线下）也清掉。
// 各渠道连续没连通的次数写回 res 的 Fails。记在库里，面板重启后已确认的暂停照样生效。
func (s *Service) notePings(ctx context.Context, res []ProviderPing) error {
	now := s.now()
	var failed []string
	for _, p := range res {
		if !p.OK {
			failed = append(failed, p.Code)
		}
	}
	rows, err := s.repo.RecordPings(ctx, failed, now, now.Add(-pingStale))
	if err != nil {
		return err
	}
	fails := make(map[string]int, len(rows))
	for _, r := range rows {
		fails[r.Code] = r.Failures
	}
	for i := range res {
		res[i].Fails = fails[res[i].Code]
	}
	r := &s.routing
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pings = rows
	r.pingGen++
	r.pingsLoaded = true
	return nil
}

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
	if r.refreshing && !r.pingsLoaded {
		// 刚重启、第一次读库还没回来：拿空快照会把已暂停的渠道当成健康，等它读完（最多两次 500 毫秒）
		done := r.refreshDone
		r.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		r.mu.Lock()
	} else if !r.refreshing && !now.Before(r.nextRefresh) {
		r.refreshing = true
		r.refreshDone = make(chan struct{})
		gen := r.pingGen
		r.mu.Unlock()
		readCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		rows, err := s.repo.RecentRouteEvidence(readCtx, now.Add(-time.Hour))
		cancel()
		// 连通测试的暂停读库（重启后接着算）；别的请求可能在等这次，发起的请求被取消也读完
		readCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 500*time.Millisecond)
		pings, perr := s.repo.PingStreaks(readCtx, now.Add(-pingStale))
		cancel()
		r.mu.Lock()
		r.refreshing = false
		r.nextRefresh = now.Add(30 * time.Second)
		r.evidence = rows
		if err != nil {
			r.evidence = nil
		}
		// 读失败沿用上一次的，不当成全都连通；读的期间刚记过一轮的，以刚记的为准
		if perr == nil && gen == r.pingGen {
			r.pings = pings
		}
		r.pingsLoaded = r.pingsLoaded || perr == nil
		if !r.pingsLoaded {
			r.nextRefresh = now.Add(2 * time.Second) // 一次都没读到暂停记录时早点重试
		}
		close(r.refreshDone)
	}
	defer r.mu.Unlock()
	return r.snapshot(s.now())
}

func (r *routeTracker) snapshot(now time.Time) routeMap {
	out := routeMap{routes: make(map[routeKey]RouteHealth, len(r.evidence)+len(r.failures))}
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
		out.routes[k] = h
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
		out.routes[k] = h
	}
	// 连通测试的暂停最后叠上去（health 读到时才盖住），routes 里留的是按到账与报错算的权重
	for _, st := range r.pings {
		if st.Failures >= PingDownAfter && now.Sub(st.LastFailedAt) <= pingStale {
			if out.unreachable == nil {
				out.unreachable = map[string]time.Time{}
			}
			out.unreachable[st.Code] = st.LastFailedAt
		}
	}
	return out
}

// health 是一条路线的权重；整个渠道定时连通测试连续没连通时一律暂停，复测连通后回到按到账与报错算的权重。
func (m routeMap) health(k routeKey) RouteHealth {
	h, ok := m.routes[k]
	if !ok {
		h = RouteHealth{Method: k.method, State: "healthy", Reason: "近期未发现异常", Weight: 50}
	}
	if last, down := m.unreachable[k.code]; down {
		h.State, h.Reason, h.Weight = "paused", "定时连通测试连续没连通，暂停使用，复测连通后恢复", 0
		if h.LastIssueAt == nil || last.After(*h.LastIssueAt) {
			h.LastIssueAt = &last
		}
	}
	return h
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
	var health *routeMap
	for _, slots := range groups {
		if len(slots) < 2 {
			continue
		}
		if health == nil {
			m := s.routeSnapshot(ctx)
			health = &m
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
