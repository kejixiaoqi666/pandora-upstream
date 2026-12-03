package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 内鬼组（迁移 00174 guard_insider_account_events）：后台手动确认的内鬼账号。组内账号拉订阅时只拿到按真订阅克隆的假线路
// （subscription 的 fake_nodes.go），续费、购买、用户端页面照旧。入组、移出都只追加事件（库里拒绝改与删），
// 账号是否在组看他最后一条事件；没有自动入组或移出。

// 内鬼组的审计动作：入组、移出。
const (
	ActionInsiderAccountAdd    = "guard.insider_account.add"
	ActionInsiderAccountRemove = "guard.insider_account.remove"
)

// NodeIdentityRotator 换掉某账号所有订阅的节点身份（proxy_uuid），让他手里缓存的旧真配置立即连不上；
// 订阅令牌不动，旧订阅链接继续有效（拉到的是假线路）。subscription 经 app 适配器满足。
type NodeIdentityRotator interface {
	RotateNodeIdentities(ctx context.Context, userID uuid.UUID) (int, error)
}

// SwitchReader 读降级 / 发布开关（settings 模块实现）；缺行按开启。
type SwitchReader interface {
	SwitchEnabled(ctx context.Context, code string) (bool, error)
}

// UseSwitches 接上开关读取（内鬼组发布开关 release.security.insider_group，迁移 00167 种为关闭）。
func (s *Service) UseSwitches(r SwitchReader) { s.switches = r }

// UseNodeIdentityRotator 接上换节点身份的端口。
func (s *Service) UseNodeIdentityRotator(r NodeIdentityRotator) { s.rotator = r }

// InsiderAccount 是内鬼组里的一个账号。
type InsiderAccount struct {
	UserID    uuid.UUID
	Email     string
	Reason    string
	CreatedAt time.Time
}

// InsiderGroupSNI 报告内鬼组是否在「真线路 + 专用 SNI」模式：设置打开且内鬼组发布开关开着。订阅热路径用，只读快照。
func (s *Service) InsiderGroupSNI() bool {
	return s.insiderOn.Load() && s.snap.Load().insiderGroupSNI
}

// IsInsiderAccount 回答某账号是否在内鬼组里：只读进程内快照，订阅拉取热路径用，不查库。
func (s *Service) IsInsiderAccount(id uuid.UUID) bool {
	if !s.insiderOn.Load() {
		return false
	}
	m := s.insiderIDs.Load()
	if m == nil {
		return false
	}
	_, ok := (*m)[id]
	return ok
}

// loadInsiderAccounts 重读发布开关与整个内鬼组换进快照（Reload 里调）。读开关出错按关处理（新功能的口径）。
func (s *Service) loadInsiderAccounts(ctx context.Context) error {
	on := false
	if s.switches != nil {
		var err error
		if on, err = s.switches.SwitchEnabled(ctx, settingssvc.SwitchReleaseInsiderGroup); err != nil {
			s.insiderOn.Store(false)
			return err
		}
	}
	s.insiderOn.Store(on)
	// 读库到换快照这一段拿着锁，并把「入组事务还没提交」的账号补进去：否则每 30 秒一次的重读正好落在入组事务中间时，
	// 读到的是提交前的组（没有他），换上去就把提前标好的那一个冲掉，直到下一次重读他拿到的都是真线路。
	s.insiderMu.Lock()
	defer s.insiderMu.Unlock()
	ids, err := s.repo.InsiderAccountIDs(ctx)
	if err != nil {
		return err
	}
	m := make(map[uuid.UUID]struct{}, len(ids)+len(s.insiderPending))
	for _, id := range ids {
		m[id] = struct{}{}
	}
	for id := range s.insiderPending {
		m[id] = struct{}{}
	}
	s.insiderIDs.Store(&m)
	return nil
}

// markInsider 在快照里加入或撤销一个账号（写时复制）。入组在提交前就先标上，换节点身份与提交之间的拉取也走假线路；
// 事务失败再撤销。pending 为真表示入组事务还没结束：这期间的重读（loadInsiderAccounts）会把他补回快照；
// 事务结束后（成没成都要）用 pending=false 再调一次收尾。
func (s *Service) markInsider(id uuid.UUID, in, pending bool) {
	s.insiderMu.Lock()
	defer s.insiderMu.Unlock()
	if pending {
		if s.insiderPending == nil {
			s.insiderPending = map[uuid.UUID]struct{}{}
		}
		s.insiderPending[id] = struct{}{}
	} else {
		delete(s.insiderPending, id)
	}
	next := map[uuid.UUID]struct{}{}
	if cur := s.insiderIDs.Load(); cur != nil {
		for k := range *cur {
			next[k] = struct{}{}
		}
	}
	if in {
		next[id] = struct{}{}
	} else {
		delete(next, id)
	}
	s.insiderIDs.Store(&next)
}

// AddInsiderAccount 把账号加入内鬼组：同一事务里写组记录、换掉他所有订阅的节点身份、写审计。
// 已在组里返回 false，什么都不再做。不能把自己加进去（后台管理员误操作会让自己拿不到真订阅）。
func (s *Service) AddInsiderAccount(ctx context.Context, userID uuid.UUID, reason string) (bool, error) {
	if s.tx == nil || s.rotator == nil || s.dir == nil {
		return false, errs.New(errs.Unavailable)
	}
	if !s.insiderOn.Load() {
		return false, errs.Invalid(map[string]string{"user_id": "内鬼组功能还没开启（安全 → 开关）"})
	}
	reason, rerr := requireReason(reason)
	if rerr != nil {
		return false, rerr
	}
	var creator *uuid.UUID
	if p, ok := authn.From(ctx); ok {
		if p.UserID == userID {
			return false, errs.Invalid(map[string]string{"user_id": "不能把自己加入内鬼组"})
		}
		id := p.UserID
		creator = &id
	}
	emails, err := s.dir.Emails(ctx, []uuid.UUID{userID})
	if err != nil {
		return false, err
	}
	if _, ok := emails[userID]; !ok {
		return false, errs.New(errs.NotFound)
	}
	var added bool
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.repo.LockInsiderAccount(ctx, userID); err != nil {
			return err
		}
		in, err := s.repo.InsiderAccountActive(ctx, userID)
		if err != nil || in {
			return err
		}
		if err := s.repo.InsertInsiderAccountEvent(ctx, model.InsiderAccountEvent{
			UserID: userID, Action: model.InsiderActionAdd, Reason: reason, CreatedBy: creator,
		}); err != nil {
			return err
		}
		added = true
		s.markInsider(userID, true, true)
		n, err := s.rotator.RotateNodeIdentities(ctx, userID)
		if err != nil {
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionInsiderAccountAdd, ResourceType: "user", ResourceID: &userID, Data: map[string]any{
			"reason": reason, "subscriptions_rotated": n,
		}})
	})
	if added {
		s.markInsider(userID, err == nil, false) // 提交了留在快照里，失败了撤下；两种情况都结束「还没提交」的标记
	}
	if err != nil {
		return false, err
	}
	return added, nil
}

// RemoveInsiderAccount 把账号移出内鬼组：同一事务里追加移出事件、写审计，提交后才从快照撤下
// （提交前撤下的话，事务失败时中间那段拉取会拿到真线路）。不在组里返回 false，什么都不做。
// 不换节点身份：入组时换过的真身份从没下发给他（他拿到的是假线路），移出后刷新订阅即拿到真线路。
// 发布开关暂停时也能移出（暂停只影响下发与入组）。
func (s *Service) RemoveInsiderAccount(ctx context.Context, userID uuid.UUID, reason string) (bool, error) {
	if s.tx == nil {
		return false, errs.New(errs.Unavailable)
	}
	reason, rerr := requireReason(reason)
	if rerr != nil {
		return false, rerr
	}
	var creator *uuid.UUID
	if p, ok := authn.From(ctx); ok {
		id := p.UserID
		creator = &id
	}
	var removed bool
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.repo.LockInsiderAccount(ctx, userID); err != nil {
			return err
		}
		in, err := s.repo.InsiderAccountActive(ctx, userID)
		if err != nil || !in {
			return err
		}
		if err := s.repo.InsertInsiderAccountEvent(ctx, model.InsiderAccountEvent{
			UserID: userID, Action: model.InsiderActionRemove, Reason: reason, CreatedBy: creator,
		}); err != nil {
			return err
		}
		removed = true
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionInsiderAccountRemove, ResourceType: "user", ResourceID: &userID, Data: map[string]any{
			"reason": reason,
		}})
	})
	if err != nil {
		return false, err
	}
	if removed {
		s.markInsider(userID, false, false)
	}
	return removed, nil
}

// ListInsiderAccounts 列出整个内鬼组（带邮箱），新的在前。
func (s *Service) ListInsiderAccounts(ctx context.Context) ([]InsiderAccount, error) {
	rows, err := s.repo.ListInsiderAccounts(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.UserID)
	}
	var emails map[uuid.UUID]string
	if s.dir != nil && len(ids) > 0 {
		if emails, err = s.dir.Emails(ctx, ids); err != nil {
			return nil, err
		}
	}
	out := make([]InsiderAccount, 0, len(rows))
	for _, r := range rows {
		out = append(out, InsiderAccount{UserID: r.UserID, Email: emails[r.UserID], Reason: r.Reason, CreatedAt: r.CreatedAt})
	}
	return out, nil
}
