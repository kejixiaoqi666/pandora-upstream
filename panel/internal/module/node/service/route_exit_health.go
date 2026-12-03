package service

// 链式组路由的解锁出口自动兜底（2026-12-01 用户定「按出口切」）：
//   - worker 每分钟经每个出口真连一次（shadowsocks 握手后取 generate_204，route_exit_probe.go）；
//     连续 routeExitDownAfter 次失败判故障，连续 routeExitUpAfter 次成功恢复；状态变了推配置纪元。
//   - 状态存 Redis 哈希 routeExitHealthKey（出站 id → JSON），web 与 worker 共用；读不到当全部正常（照旧注入）。
//   - 注入（chain_route.go 的 chainRouteSections）跳过故障出口：出站不接、指向它的规则不注入（命中流量照旧去落地），
//     出站组剔除故障成员，成员全故障的组按故障处理。
//   - 只探测 shadowsocks；别的类型不探测，照旧注入。

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"

	"github.com/aegispanel/aegis/internal/module/node/model"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

const (
	routeExitHealthKey  = "node:route_exit_health"
	routeExitDownAfter  = 3
	routeExitUpAfter    = 2
	routeExitErrMaxRune = 120
	// routeExitProbeParallel 是同时探测的出口数上限
	routeExitProbeParallel = 16
)

// routeExitHealth 是一个出口的探测状态。
type routeExitHealth struct {
	Down    bool      `json:"down"`
	Fails   int       `json:"fails"`
	Oks     int       `json:"oks"`
	Since   time.Time `json:"since,omitzero"`
	Checked time.Time `json:"checked"`
	Err     string    `json:"err,omitempty"`
}

// routeExitProbed 报这个出站类型会不会被探测。
func routeExitProbed(o model.NodeOutbound) bool { return o.Type == "shadowsocks" }

// step 记一次探测结果，返回状态是否翻转（正常 ↔ 故障）。
func (h *routeExitHealth) step(err error, now time.Time) bool {
	h.Checked = now
	if err == nil {
		h.Fails, h.Err = 0, ""
		h.Oks++
		if h.Down && h.Oks >= routeExitUpAfter {
			h.Down, h.Since = false, now
			return true
		}
		return false
	}
	h.Oks = 0
	h.Fails++
	h.Err = truncRunes(err.Error(), routeExitErrMaxRune)
	if !h.Down && h.Fails >= routeExitDownAfter {
		h.Down, h.Since = true, now
		return true
	}
	return false
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// routeExitStates 读全部出口状态；Redis 没装配或读失败返回空表（当全部正常）。
func (s *Service) routeExitStates(ctx context.Context) map[uuid.UUID]routeExitHealth {
	out := map[uuid.UUID]routeExitHealth{}
	if s.rdb == nil {
		return out
	}
	raw, err := s.rdb.HGetAll(ctx, routeExitHealthKey).Result()
	if err != nil {
		plog.From(ctx).Warn("读解锁出口状态失败，按全部正常注入", zap.Error(err))
		return out
	}
	for k, v := range raw {
		id, err := uuid.Parse(k)
		if err != nil {
			continue
		}
		var h routeExitHealth
		if json.Unmarshal([]byte(v), &h) == nil {
			out[id] = h
		}
	}
	return out
}

// ProbeRouteExits 探测开着路由的链式组所用路由组的出口，更新状态；有出口翻转时推配置纪元。
// Redis 没装配时不探测（状态无处可存）。
func (s *Service) ProbeRouteExits(ctx context.Context) error {
	if s.rdb == nil {
		return nil
	}
	ids, err := s.repo.RoutedChainRouteGroupIDs(ctx)
	if err != nil {
		return err
	}
	outs, _, err := s.repo.RouteGroupsEnabledRouting(ctx, ids)
	if err != nil {
		return err
	}
	var targets []model.NodeOutbound
	for _, o := range outs {
		if routeExitProbed(o) {
			targets = append(targets, o)
		}
	}
	results := make([]error, len(targets))
	probe := s.probeExit
	if probe == nil {
		probe = probeShadowsocksExit
	}
	var g errgroup.Group
	g.SetLimit(routeExitProbeParallel) // 出口多时不一次开几百条连接
	for i, o := range targets {
		g.Go(func() error { results[i] = probe(ctx, o); return nil })
	}
	_ = g.Wait()
	if ctx.Err() != nil {
		return ctx.Err() // 任务被取消：结果不可信，不记
	}

	prev := s.routeExitStates(ctx)
	now := s.now()
	next := make(map[string]any, len(targets))
	flipped := false
	for i, o := range targets {
		h := prev[o.ID]
		if h.step(results[i], now) {
			flipped = true
			if h.Down {
				plog.From(ctx).Warn("解锁出口故障，停注入指向它的规则", zap.String("outbound", o.Tag),
					zap.String("id", o.ID.String()), zap.String("err", h.Err))
			} else {
				plog.From(ctx).Info("解锁出口恢复，重新注入", zap.String("outbound", o.Tag), zap.String("id", o.ID.String()))
			}
		}
		b, err := json.Marshal(h)
		if err != nil {
			return err
		}
		next[o.ID.String()] = string(b)
	}
	// 整份替换：已删的出口不留状态
	pipe := s.rdb.TxPipeline()
	pipe.Del(ctx, routeExitHealthKey)
	if len(next) > 0 {
		pipe.HSet(ctx, routeExitHealthKey, next)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return err
	}
	if flipped {
		s.MarkConfigChanged(ctx)
	}
	return nil
}

// RouteExitStatus 是后台看到的一个解锁出口状态。State：ok 正常、down 故障（规则暂停、走落地）、pending 还没探测出结论、unprobed 不探测。
type RouteExitStatus struct {
	Tag   string
	State string
	Since *time.Time
	Error string
}

// routeExitView 把出口与状态翻成后台口径。
func routeExitView(outs []model.NodeOutbound, states map[uuid.UUID]routeExitHealth) []RouteExitStatus {
	list := make([]RouteExitStatus, 0, len(outs))
	for _, o := range outs {
		st := RouteExitStatus{Tag: o.Tag, State: "unprobed"}
		if routeExitProbed(o) {
			h, ok := states[o.ID]
			switch {
			case !ok:
				st.State = "pending"
			case h.Down:
				st.State = "down"
				st.Error = h.Err
			default:
				st.State = "ok"
			}
			if ok && !h.Since.IsZero() {
				since := h.Since
				st.Since = &since
			}
		}
		list = append(list, st)
	}
	return list
}
