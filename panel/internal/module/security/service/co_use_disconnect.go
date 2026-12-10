package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/security/model"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

var (
	// ErrCoUseSubNotFound 表示订阅已不存在，无法再还原其限速覆盖。
	ErrCoUseSubNotFound = errors.New("订阅已不存在")
	// ErrCoUseSubEnded 表示订阅已停用（终态不可修改），无法再还原其限速覆盖。
	ErrCoUseSubEnded = errors.New("订阅已停用")
)

const (
	// CoUseThrottleKickKbps 是合用超限短时断连下发的限速（kbps）；恢复时只在订阅仍是这个值才还原。
	CoUseThrottleKickKbps     = 1
	coUseStrictFloorPad       = 1000
	coUseReasonDisabled       = "开关关闭"
	coUseReasonExpired        = "到期自动恢复"
	coUseReasonManualOverride = "限速已被人工修改，未还原"
	coUseReasonSubMissing     = "订阅已不存在，未还原"
	coUseReasonSubEnded       = "订阅已停用，未还原"
	coUseReasonKickFailed     = "下发限速失败回滚"
	coUseReasonKickSkipped    = "限速已被人工修改，未下发"
	coUsePendingMaxAge        = 5 * time.Minute
	coUsePendingRedisKey      = "guard:couse:pending"
)

// CoUseExitSample 是单个在线出口观测：Own 表示自家服务器或登记的自建中转，Relay 表示高共现共用中转出口。
type CoUseExitSample struct {
	ExitIP string
	Own    bool
	Relay  bool
}

// CoUseSubSnapshot 是一份订阅当前的家庭合用评估输入快照。
type CoUseSubSnapshot struct {
	SubscriptionID   uuid.UUID
	UserID           uuid.UUID
	DeviceLimit      int
	IsAdmin          bool
	PolicyStrict     bool
	ThrottleOverride *int
	// CleanExitCount 在未传明文 Exits（如从 usage 去重设备键摘要直接汇总）时作为干净出口数；若 Exits 非空则按 Exits 归并计算。
	CleanExitCount int
	Exits          []CoUseExitSample
}

// CoUseDisconnectAction 是一条待写入并执行的短时断连指令（绝不封号、绝不加内鬼组）。
type CoUseDisconnectAction struct {
	SubscriptionID   uuid.UUID
	UserID           uuid.UUID
	PeakDevices      int
	DeviceLimit      int
	DisconnectedAt   time.Time
	BlockedUntil     time.Time
	PolicyStrict     bool
	PrevThrottleKbps *int
}

// CoUseRestoreAction 是一条待执行的到期或关开关放行恢复指令。
type CoUseRestoreAction struct {
	LeaseID          uuid.UUID
	SubscriptionID   uuid.UUID
	UserID           uuid.UUID
	RestoredAt       time.Time
	Reason           string
	ThrottleApplied  bool
	PrevThrottleKbps *int
}

// CoUsePlan 是 DecideCoUseDisconnects 的纯决策输出。
type CoUsePlan struct {
	Disconnects []CoUseDisconnectAction
	Restores    []CoUseRestoreAction
	// Pending 保存本轮处于「第 1 次超限待确认」的订阅及其首次超限时刻，供下一轮连续命中判定使用。
	Pending map[uuid.UUID]time.Time
}

// CleanCoUseExitKey 将出口地址规范化为「单出口设备键」：
//   - IPv4（含 ip:port）：同一家庭 NAT 路由器公网 IP 下多台手机/电脑归并为 1；
//   - IPv6（含 ip:port）：折叠到 /64，同一家庭宽带 SLAAC 隐私扩展多终端归并为 1。
func CleanCoUseExitKey(rawIP string) string {
	s := strings.TrimSpace(rawIP)
	if s == "" {
		return ""
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return cleanAddrKey(ap.Addr())
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return cleanAddrKey(a)
	}
	if p, err := netip.ParsePrefix(s); err == nil {
		a := p.Addr().Unmap().WithZone("")
		if a.Is6() && p.Bits() >= 64 {
			return netip.PrefixFrom(a, 64).Masked().String()
		}
		return p.Masked().String()
	}
	return s
}

func cleanAddrKey(a netip.Addr) string {
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	return netip.PrefixFrom(a, 64).Masked().String()
}

// CleanCoUseExitCount 计算剔除 Own / Relay 并合并同出口 NAT / IPv6 /64 后的并发干净出口数。
func CleanCoUseExitCount(snap CoUseSubSnapshot) int {
	if len(snap.Exits) == 0 {
		return max(0, snap.CleanExitCount)
	}
	seen := make(map[string]struct{}, len(snap.Exits))
	for _, ex := range snap.Exits {
		if ex.Own || ex.Relay {
			continue
		}
		k := CleanCoUseExitKey(ex.ExitIP)
		if k != "" {
			seen[k] = struct{}{}
		}
	}
	return len(seen)
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// DecideCoUseDisconnects 执行家庭合用超限短时断连纯决策（无副作用，可确定性重放）：
//   - !enabled：全部未恢复活跃租约进 Restores（Reason="开关关闭"），不产生任何新断连并清空待观察集合；
//   - enabled：已到期租约（BlockedUntil <= now）进 Restores；仍在有效期内的活跃租约保持不动（防重复建租约污染原限速）；
//     对 CleanExitCount > DeviceLimit（且 !IsAdmin && DeviceLimit > 0），首次仅记录进 Pending，连续第 2 轮且间隔不超过 coUsePendingMaxAge 仍超限才生成断连租约（消除单次切换网络尖峰）。
func DecideCoUseDisconnects(now time.Time, snaps []CoUseSubSnapshot, active []model.CoUseDisconnectRow, pending map[uuid.UUID]time.Time, enabled bool, duration time.Duration) CoUsePlan {
	u := now.UTC()
	if duration <= 0 {
		duration = time.Duration(defaultCouseDisconnectMinutes) * time.Minute
	}
	plan := CoUsePlan{
		Disconnects: []CoUseDisconnectAction{},
		Restores:    []CoUseRestoreAction{},
		Pending:     map[uuid.UUID]time.Time{},
	}
	if !enabled {
		for _, row := range active {
			if row.RestoredAt != nil {
				continue
			}
			plan.Restores = append(plan.Restores, CoUseRestoreAction{
				LeaseID:          row.ID,
				SubscriptionID:   row.SubscriptionID,
				UserID:           row.UserID,
				RestoredAt:       u,
				Reason:           coUseReasonDisabled,
				ThrottleApplied:  row.ThrottleApplied,
				PrevThrottleKbps: cloneIntPtr(row.PrevThrottleKbps),
			})
		}
		return plan
	}

	stillBlocked := make(map[uuid.UUID]bool, len(active))
	justRestored := make(map[uuid.UUID]bool)
	for _, row := range active {
		if row.RestoredAt != nil {
			continue
		}
		if !u.Before(row.BlockedUntil) {
			plan.Restores = append(plan.Restores, CoUseRestoreAction{
				LeaseID:          row.ID,
				SubscriptionID:   row.SubscriptionID,
				UserID:           row.UserID,
				RestoredAt:       u,
				Reason:           coUseReasonExpired,
				ThrottleApplied:  row.ThrottleApplied,
				PrevThrottleKbps: cloneIntPtr(row.PrevThrottleKbps),
			})
			justRestored[row.SubscriptionID] = true
			continue
		}
		stillBlocked[row.SubscriptionID] = true
	}

	seenSnap := make(map[uuid.UUID]bool, len(snaps))
	for _, snap := range snaps {
		if snap.IsAdmin || snap.DeviceLimit <= 0 || seenSnap[snap.SubscriptionID] {
			continue
		}
		seenSnap[snap.SubscriptionID] = true
		if stillBlocked[snap.SubscriptionID] || justRestored[snap.SubscriptionID] {
			continue
		}
		cleanExits := CleanCoUseExitCount(snap)
		if cleanExits <= snap.DeviceLimit {
			continue
		}
		firstSeen, wasPending := pending[snap.SubscriptionID]
		if !wasPending || firstSeen.IsZero() || u.Before(firstSeen) || u.Sub(firstSeen) > coUsePendingMaxAge {
			plan.Pending[snap.SubscriptionID] = u
			continue
		}
		plan.Disconnects = append(plan.Disconnects, CoUseDisconnectAction{
			SubscriptionID:   snap.SubscriptionID,
			UserID:           snap.UserID,
			PeakDevices:      cleanExits,
			DeviceLimit:      snap.DeviceLimit,
			DisconnectedAt:   u,
			BlockedUntil:     u.Add(duration),
			PolicyStrict:     snap.PolicyStrict,
			PrevThrottleKbps: cloneIntPtr(snap.ThrottleOverride),
		})
	}
	return plan
}

// resolveCoUseRestore 在恢复前核对不按状态过滤读到的当前限速覆盖：
//   - 订阅不存在（current == nil）：标记 coUseReasonSubMissing 并释放租约；
//   - 仍处于本功能下发的 1 kbps：调用 RestoreThrottle 还原回 PrevThrottleKbps；
//   - 管理员期间人工改过（其他值或清空为 nil）：保留现值不还原，并标注 coUseReasonManualOverride。
func resolveCoUseRestore(r CoUseRestoreAction, current *CoUseThrottleState) (shouldRestoreThrottle bool, reason string) {
	if !r.ThrottleApplied {
		return false, r.Reason
	}
	if current == nil {
		return false, coUseReasonSubMissing
	}
	if current.ThrottleOverride != nil && *current.ThrottleOverride == CoUseThrottleKickKbps {
		return true, r.Reason
	}
	return false, coUseReasonManualOverride
}

// CoUseThrottleState 是不按订阅状态过滤读到的当前限速覆盖快照；用于恢复前核对（暂停/过期待续订阅亦须还原）。
type CoUseThrottleState struct {
	ThrottleOverride *int
}

// CoUseSubMeta 是订阅侧返回的设备上限、管理员身份与当前限速策略元数据。
type CoUseSubMeta struct {
	SubscriptionID   uuid.UUID
	UserID           uuid.UUID
	DeviceLimit      int
	IsAdmin          bool
	ThrottleOverride *int
	PolicyStrict     bool
}

// CoUseExitCount 是单份订阅在时间窗内的干净在线出口计数。
type CoUseExitCount struct {
	SubscriptionID uuid.UUID
	CleanExits     int
}

// CoUsePort 是家庭合用超额短时断连的执行端口（由 app 层桥接 subscription、node、usage 与 settings）。
type CoUsePort interface {
	OnlineWindow(ctx context.Context) time.Duration
	SubDeviceLimits(ctx context.Context, subIDs []uuid.UUID) (map[uuid.UUID]CoUseSubMeta, error)
	SubThrottleStates(ctx context.Context, subIDs []uuid.UUID) (map[uuid.UUID]CoUseThrottleState, error)
	CleanExitCounts(ctx context.Context, since time.Time) ([]CoUseExitCount, error)
	// ApplyThrottleKick 只在订阅当前限速覆盖仍等于 expect（决策时读到的原值）时改成 kbps，返回是否改了。
	ApplyThrottleKick(ctx context.Context, subID uuid.UUID, expect *int, kbps int) (bool, error)
	// RestoreThrottle 只在订阅当前限速覆盖仍是断连下发的 1 kbps 时还原成 prevKbps，返回是否还原了。
	RestoreThrottle(ctx context.Context, subID uuid.UUID, prevKbps *int) (bool, error)
	TriggerStrictRecheck(ctx context.Context) error
}

// CoUseController 是 CoUsePort 的同义别名（供 app 接线使用）。
type CoUseController = CoUsePort

// UseCoUseController 装配家庭合用超额短时断连执行器。
func (s *Service) UseCoUseController(p CoUsePort) { s.couse = p }

// ActiveDisconnectFloors 返回当前生效中的短时断连租约水位（满足 usage.DisconnectFloorProvider）：
// 在 strict 设备策略下，usage.DeviceCountsAbove 合并该水位使 node.RecheckStrictDevices 在 5 分钟租约期内维持摘除，到期后自动恢复。
func (s *Service) ActiveDisconnectFloors(ctx context.Context, now time.Time) (map[uuid.UUID]int, error) {
	out := map[uuid.UUID]int{}
	if s.repo == nil {
		return out, nil
	}
	st, err := s.repo.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	if !st.CouseDisconnect {
		return out, nil
	}
	rows, err := s.repo.ActiveCoUseDisconnects(ctx)
	if err != nil {
		return nil, err
	}
	u := now.UTC()
	for _, r := range rows {
		if r.RestoredAt != nil || !r.BlockedUntil.After(u) {
			continue
		}
		floor := max(r.PeakDevices, r.DeviceLimit+coUseStrictFloorPad)
		if floor > out[r.SubscriptionID] {
			out[r.SubscriptionID] = floor
		}
	}
	return out, nil
}

// CoUseEnforceResult 是一轮家庭合用短时断连巡检的执行统计。
type CoUseEnforceResult struct {
	Disconnected int
	Restored     int
}

func (s *Service) loadCoUsePending(ctx context.Context) map[uuid.UUID]time.Time {
	s.coUseMu.Lock()
	loaded := s.coUsePendingLoaded
	out := make(map[uuid.UUID]time.Time, len(s.coUsePending))
	for k, v := range s.coUsePending {
		out[k] = v
	}
	s.coUseMu.Unlock()

	if loaded || s.redis == nil {
		return out
	}

	raw, err := s.redis.Get(ctx, coUsePendingRedisKey).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			plog.From(ctx).Warn("读取合用待观察防抖状态失败", zap.Error(err))
		}
		return out
	}
	var cached map[uuid.UUID]time.Time
	if jerr := json.Unmarshal(raw, &cached); jerr != nil {
		plog.From(ctx).Warn("反序列化合用待观察防抖状态失败", zap.Error(jerr))
		return out
	}
	s.coUseMu.Lock()
	if !s.coUsePendingLoaded {
		s.coUsePending = cached
		s.coUsePendingLoaded = true
	}
	out = make(map[uuid.UUID]time.Time, len(s.coUsePending))
	for k, v := range s.coUsePending {
		out[k] = v
	}
	s.coUseMu.Unlock()
	return out
}

func (s *Service) saveCoUsePending(ctx context.Context, next map[uuid.UUID]time.Time) {
	cp := make(map[uuid.UUID]time.Time, len(next))
	for k, v := range next {
		cp[k] = v
	}
	s.coUseMu.Lock()
	s.coUsePending = cp
	s.coUsePendingLoaded = true
	s.coUseMu.Unlock()

	if s.redis == nil {
		return
	}
	if len(cp) == 0 {
		if err := s.redis.Del(ctx, coUsePendingRedisKey).Err(); err != nil && !errors.Is(err, redis.Nil) {
			plog.From(ctx).Warn("清空合用待观察防抖缓存失败", zap.Error(err))
		}
		return
	}
	raw, err := json.Marshal(cp)
	if err != nil {
		return
	}
	if err := s.redis.Set(ctx, coUsePendingRedisKey, raw, coUsePendingMaxAge+time.Minute).Err(); err != nil {
		plog.From(ctx).Warn("写入合用待观察防抖缓存失败", zap.Error(err))
	}
}

// EnforceCoUseDisconnects 执行一轮家庭合用超额短时断连与到期/关开关恢复（每分钟由 guard:couse_enforce 调度，关开关时亦同步调用）。
//
// 整轮持有跨进程咨询锁（repo.WithCoUseLock），开关在锁内现读：worker 写完租约、还没下发 1 kbps 时 serve 关了开关，
// serve 这一轮会等 worker 下发完再读租约恢复，不会出现「先标已恢复、后写 1 kbps」留下永久限速。
func (s *Service) EnforceCoUseDisconnects(ctx context.Context) (CoUseEnforceResult, error) {
	var res CoUseEnforceResult
	if s.repo == nil {
		return res, nil
	}
	var runErr error
	if err := s.repo.WithCoUseLock(ctx, func(ctx context.Context) error {
		res, runErr = s.enforceCoUseLocked(ctx)
		return nil
	}); err != nil {
		return res, err
	}
	return res, runErr
}

func (s *Service) enforceCoUseLocked(ctx context.Context) (CoUseEnforceResult, error) {
	var res CoUseEnforceResult
	st, err := s.repo.GetSettings(ctx)
	if err != nil {
		return res, err
	}
	active, err := s.repo.ActiveCoUseDisconnects(ctx)
	if err != nil {
		return res, err
	}
	now := s.clock().UTC()
	mins := st.CouseDisconnectMinutes
	if mins <= 0 {
		mins = defaultCouseDisconnectMinutes
	}
	dur := time.Duration(mins) * time.Minute

	var snaps []CoUseSubSnapshot
	if st.CouseDisconnect && s.couse != nil {
		win := s.couse.OnlineWindow(ctx)
		if win <= 0 {
			win = 5 * time.Minute
		}
		counts, err := s.couse.CleanExitCounts(ctx, now.Add(-win))
		if err != nil {
			return res, err
		}
		var candIDs []uuid.UUID
		countBySub := make(map[uuid.UUID]int, len(counts))
		for _, c := range counts {
			if c.CleanExits > 1 {
				candIDs = append(candIDs, c.SubscriptionID)
				countBySub[c.SubscriptionID] = c.CleanExits
			}
		}
		if len(candIDs) > 0 {
			metas, err := s.couse.SubDeviceLimits(ctx, candIDs)
			if err != nil {
				return res, err
			}
			snaps = make([]CoUseSubSnapshot, 0, len(metas))
			for _, id := range candIDs {
				m, ok := metas[id]
				if !ok {
					continue
				}
				snaps = append(snaps, CoUseSubSnapshot{
					SubscriptionID:   m.SubscriptionID,
					UserID:           m.UserID,
					DeviceLimit:      m.DeviceLimit,
					IsAdmin:          m.IsAdmin,
					PolicyStrict:     m.PolicyStrict,
					ThrottleOverride: m.ThrottleOverride,
					CleanExitCount:   countBySub[id],
				})
			}
		}
	}

	pending := s.loadCoUsePending(ctx)
	plan := DecideCoUseDisconnects(now, snaps, active, pending, st.CouseDisconnect, dur)
	s.saveCoUsePending(ctx, plan.Pending)

	var errsList []error
	needStrictRecheck := false

	var restoreStates map[uuid.UUID]CoUseThrottleState
	var restoreStateErr error
	if s.couse != nil {
		seenRestore := make(map[uuid.UUID]bool)
		var restoreSubIDs []uuid.UUID
		for _, r := range plan.Restores {
			if r.ThrottleApplied && !seenRestore[r.SubscriptionID] {
				seenRestore[r.SubscriptionID] = true
				restoreSubIDs = append(restoreSubIDs, r.SubscriptionID)
			}
		}
		if len(restoreSubIDs) > 0 {
			restoreStates, restoreStateErr = s.couse.SubThrottleStates(ctx, restoreSubIDs)
			if restoreStateErr != nil {
				errsList = append(errsList, fmt.Errorf("恢复前查询订阅当前限速: %w", restoreStateErr))
			}
		}
	}

	for _, r := range plan.Restores {
		reason := r.Reason
		if r.ThrottleApplied {
			if s.couse != nil {
				if restoreStateErr != nil {
					continue
				}
				var curState *CoUseThrottleState
				if stVal, ok := restoreStates[r.SubscriptionID]; ok {
					curState = &stVal
				}
				shouldRestore, resolvedReason := resolveCoUseRestore(r, curState)
				reason = resolvedReason
				if shouldRestore {
					if restored, err := s.couse.RestoreThrottle(ctx, r.SubscriptionID, r.PrevThrottleKbps); err == nil && !restored {
						// 读完当前值到还原之间管理员改了限速：保留管理员的值
						reason = coUseReasonManualOverride
					} else if err != nil {
						switch {
						case errors.Is(err, ErrCoUseSubNotFound):
							reason = coUseReasonSubMissing
						case errors.Is(err, ErrCoUseSubEnded):
							reason = coUseReasonSubEnded
						default:
							errsList = append(errsList, fmt.Errorf("恢复订阅 %s 限速: %w", r.SubscriptionID, err))
							continue
						}
					}
				}
			}
		} else {
			needStrictRecheck = true
		}
		ok, err := s.repo.RestoreCoUseDisconnect(ctx, r.LeaseID, r.RestoredAt, reason)
		if err != nil {
			errsList = append(errsList, fmt.Errorf("标记租约 %s 已恢复: %w", r.LeaseID, err))
			continue
		}
		if ok {
			res.Restored++
		}
	}

	for _, d := range plan.Disconnects {
		throttleApplied := !d.PolicyStrict
		row := model.CoUseDisconnectRow{
			ID:               uuid.New(),
			SubscriptionID:   d.SubscriptionID,
			UserID:           d.UserID,
			PeakDevices:      d.PeakDevices,
			DeviceLimit:      d.DeviceLimit,
			DisconnectedAt:   d.DisconnectedAt,
			BlockedUntil:     d.BlockedUntil,
			ThrottleApplied:  throttleApplied,
			PrevThrottleKbps: d.PrevThrottleKbps,
		}
		if err := s.repo.InsertCoUseDisconnect(ctx, &row); err != nil {
			errsList = append(errsList, fmt.Errorf("写入订阅 %s 断连租约: %w", d.SubscriptionID, err))
			continue
		}
		if throttleApplied && s.couse != nil {
			applied, err := s.couse.ApplyThrottleKick(ctx, d.SubscriptionID, d.PrevThrottleKbps, CoUseThrottleKickKbps)
			if err == nil && !applied {
				// 决策后管理员改了限速：不下发 1 kbps，租约当场结束
				if _, rerr := s.repo.RestoreCoUseDisconnect(ctx, row.ID, now, coUseReasonKickSkipped); rerr != nil {
					errsList = append(errsList, fmt.Errorf("订阅 %s 限速已被人工修改、结束租约失败: %w", d.SubscriptionID, rerr))
				}
				continue
			}
			if err != nil {
				if _, rerr := s.repo.RestoreCoUseDisconnect(ctx, row.ID, now, coUseReasonKickFailed); rerr != nil {
					errsList = append(errsList, fmt.Errorf("应用订阅 %s 合用限速断连失败且回滚租约失败: kick=%w, rollback=%v", d.SubscriptionID, err, rerr))
					continue
				}
				errsList = append(errsList, fmt.Errorf("应用订阅 %s 合用限速断连: %w", d.SubscriptionID, err))
				continue
			}
		} else if d.PolicyStrict {
			needStrictRecheck = true
		}
		res.Disconnected++
	}

	if needStrictRecheck && s.couse != nil {
		if err := s.couse.TriggerStrictRecheck(ctx); err != nil {
			errsList = append(errsList, fmt.Errorf("触发 strict 设备重算: %w", err))
		}
	}
	return res, errors.Join(errsList...)
}

// CoUseDisconnectView 是后台只读展示的一条家庭合用短时断连记录。
type CoUseDisconnectView struct {
	ID               uuid.UUID
	SubscriptionID   uuid.UUID
	UserID           uuid.UUID
	Email            string
	PeakDevices      int
	DeviceLimit      int
	DisconnectedAt   time.Time
	BlockedUntil     time.Time
	RestoredAt       *time.Time
	RestoreReason    string
	ThrottleApplied  bool
	PrevThrottleKbps *int
}

// ListCoUseDisconnects 分页列出家庭合用超额短时断连租约（带用户邮箱）。
func (s *Service) ListCoUseDisconnects(ctx context.Context, activeOnly bool, limit, offset int) ([]CoUseDisconnectView, int64, error) {
	rows, total, err := s.repo.ListCoUseDisconnects(ctx, activeOnly, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.UserID)
	}
	emails := s.emailsOf(ctx, ids)
	out := make([]CoUseDisconnectView, 0, len(rows))
	for _, r := range rows {
		out = append(out, CoUseDisconnectView{
			ID:               r.ID,
			SubscriptionID:   r.SubscriptionID,
			UserID:           r.UserID,
			Email:            emails[r.UserID],
			PeakDevices:      r.PeakDevices,
			DeviceLimit:      r.DeviceLimit,
			DisconnectedAt:   r.DisconnectedAt,
			BlockedUntil:     r.BlockedUntil,
			RestoredAt:       r.RestoredAt,
			RestoreReason:    r.RestoreReason,
			ThrottleApplied:  r.ThrottleApplied,
			PrevThrottleKbps: cloneIntPtr(r.PrevThrottleKbps),
		})
	}
	return out, total, nil
}
