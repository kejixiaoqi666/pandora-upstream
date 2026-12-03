package service

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 观察组成员：按订阅入组、换组、放回、升内鬼组，全部只追加事件（watch_groups.go 的说明）。

// 成员操作的上限。
const (
	watchWindowMax    = 31 * 24 * time.Hour // 拉取窗口最长 31 天
	watchPreviewLimit = 5000                // 窗口里最多取这么多份订阅
	watchBatchMax     = 5000                // 一次最多处理这么多份订阅
	watchSplitMax     = 10                  // 一次最多均分成这么多组
)

// WatchCandidateView 是预览里的一份订阅：订阅事实加邮箱、现在在哪个观察组、账号是否在内鬼组。
type WatchCandidateView struct {
	WatchCandidate
	Email     string
	GroupID   int64
	GroupName string
	Insider   bool
}

// WatchPreview 是拉取窗口的预览结果；Truncated 为真表示窗口里的订阅超过上限、只取了前一部分。
type WatchPreview struct {
	Rows      []WatchCandidateView
	Truncated bool
}

// checkWatchWindow 校验拉取窗口：起点早于终点，最长 31 天。
func checkWatchWindow(from, to time.Time) error {
	if from.IsZero() || to.IsZero() || !from.Before(to) {
		return errs.Invalid(map[string]string{"from": "开始时间要早于结束时间"})
	}
	if to.Sub(from) > watchWindowMax {
		return errs.Invalid(map[string]string{"from": "时间窗最长 31 天"})
	}
	return nil
}

// PreviewWatchWindow 列出窗口内（含起点、不含终点）成功拉过订阅的订阅：换域名之后到再次被墙之间更新过订阅的人。
func (s *Service) PreviewWatchWindow(ctx context.Context, from, to time.Time) (WatchPreview, error) {
	if s.watchSrc == nil {
		return WatchPreview{}, errs.New(errs.Unavailable)
	}
	if err := checkWatchWindow(from, to); err != nil {
		return WatchPreview{}, err
	}
	rows, err := s.watchSrc.PulledSubscriptions(ctx, from, to, watchPreviewLimit+1)
	if err != nil {
		return WatchPreview{}, err
	}
	out := WatchPreview{Truncated: len(rows) > watchPreviewLimit}
	if out.Truncated {
		rows = rows[:watchPreviewLimit]
	}
	out.Rows, err = s.watchViews(ctx, rows)
	return out, err
}

// watchViews 给订阅补上邮箱、当前观察组与内鬼标记。
func (s *Service) watchViews(ctx context.Context, rows []WatchCandidate) ([]WatchCandidateView, error) {
	members, err := s.repo.CurrentWatchMembers(ctx, 0)
	if err != nil {
		return nil, err
	}
	groups, err := s.repo.ListWatchGroups(ctx, true)
	if err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(groups))
	for _, g := range groups {
		names[g.ID] = g.Name
	}
	in := make(map[uuid.UUID]int64, len(members))
	for _, m := range members {
		if m.GroupID != nil {
			in[m.SubscriptionID] = *m.GroupID
		}
	}
	emails, err := s.watchEmails(ctx, rows)
	if err != nil {
		return nil, err
	}
	out := make([]WatchCandidateView, 0, len(rows))
	for _, r := range rows {
		v := WatchCandidateView{WatchCandidate: r, Email: emails[r.UserID], Insider: s.IsInsiderAccount(r.UserID)}
		if gid, ok := in[r.SubscriptionID]; ok {
			v.GroupID, v.GroupName = gid, names[gid]
		}
		out = append(out, v)
	}
	return out, nil
}

// watchEmails 取这批订阅属主的邮箱；没接目录时为空。
func (s *Service) watchEmails(ctx context.Context, rows []WatchCandidate) (map[uuid.UUID]string, error) {
	if s.dir == nil || len(rows) == 0 {
		return map[uuid.UUID]string{}, nil
	}
	seen := map[uuid.UUID]bool{}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		if !seen[r.UserID] {
			seen[r.UserID] = true
			ids = append(ids, r.UserID)
		}
	}
	return s.dir.Emails(ctx, ids)
}

// WatchMembersInput 指定一批订阅：按 id 或按订阅号（用户看到的编号），两种可以混用。
type WatchMembersInput struct {
	SubscriptionIDs []uuid.UUID
	UIDs            []int64
	Reason          string
}

// WatchJoinResult 是入组结果：新入组、从别的组换过来、本来就在这组、内鬼账号跳过的份数，以及没找到的订阅号。
type WatchJoinResult struct {
	Joined, Moved, Unchanged, SkippedInsider int
	NotFound                                 []int64
}

// resolveWatchSubs 把输入的 id 与订阅号换成订阅事实（去重）；返回没找到的订阅号。
func (s *Service) resolveWatchSubs(ctx context.Context, in WatchMembersInput) ([]WatchCandidate, []int64, error) {
	if s.watchSrc == nil {
		return nil, nil, errs.New(errs.Unavailable)
	}
	if n := len(in.SubscriptionIDs) + len(in.UIDs); n == 0 || n > watchBatchMax {
		return nil, nil, errs.Invalid(map[string]string{"subscriptions": "一次 1 到 5000 份订阅"})
	}
	var out []WatchCandidate
	if len(in.SubscriptionIDs) > 0 {
		rows, err := s.watchSrc.SubscriptionsByID(ctx, in.SubscriptionIDs)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, rows...)
	}
	var missing []int64
	if len(in.UIDs) > 0 {
		rows, err := s.watchSrc.SubscriptionsByUID(ctx, in.UIDs)
		if err != nil {
			return nil, nil, err
		}
		found := map[int64]bool{}
		for _, r := range rows {
			found[r.UID] = true
		}
		for _, u := range in.UIDs {
			if !found[u] {
				missing = append(missing, u)
			}
		}
		out = append(out, rows...)
	}
	seen := map[uuid.UUID]bool{}
	dedup := out[:0]
	for _, r := range out {
		if !seen[r.SubscriptionID] {
			seen[r.SubscriptionID] = true
			dedup = append(dedup, r)
		}
	}
	return dedup, missing, nil
}

// AddWatchMembers 把一批订阅放进观察组（在别的组的就换过来）。内鬼账号的订阅跳过（内鬼组优先）。
func (s *Service) AddWatchMembers(ctx context.Context, groupID int64, in WatchMembersInput) (WatchJoinResult, error) {
	if s.tx == nil {
		return WatchJoinResult{}, errs.New(errs.Unavailable)
	}
	if !s.watchOn.Load() {
		return WatchJoinResult{}, errs.Invalid(map[string]string{"group_id": "观察组功能还没开启（安全 → 开关）"})
	}
	reason, rerr := requireReason(in.Reason)
	if rerr != nil {
		return WatchJoinResult{}, rerr
	}
	subs, missing, err := s.resolveWatchSubs(ctx, in)
	if err != nil {
		return WatchJoinResult{}, err
	}
	res := WatchJoinResult{NotFound: missing}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		res = WatchJoinResult{NotFound: missing}
		g, err := s.openWatchGroup(ctx, groupID)
		if err != nil {
			return err
		}
		if err := s.joinWatchTx(ctx, g.ID, subs, reason, &res); err != nil {
			return err
		}
		return s.audit.Write(ctx, s.watchAudit(ActionWatchMemberJoin, map[string]any{
			"group_id": g.ID, "reason": reason, "joined": res.Joined, "moved": res.Moved, "unchanged": res.Unchanged, "skipped_insider": res.SkippedInsider,
		}))
	})
	if err != nil {
		return WatchJoinResult{}, mapWatchErr(err)
	}
	s.refreshWatch(ctx)
	return res, nil
}

// joinWatchTx 在事务里逐份订阅加锁、判断、追加入组事件，并累计结果。
func (s *Service) joinWatchTx(ctx context.Context, groupID int64, subs []WatchCandidate, reason string, res *WatchJoinResult) error {
	creator := actorID(ctx)
	for _, sub := range subs {
		if s.IsInsiderAccount(sub.UserID) {
			res.SkippedInsider++
			continue
		}
		if err := s.repo.LockWatchSubscription(ctx, sub.SubscriptionID); err != nil {
			return err
		}
		cur, err := s.repo.WatchGroupOf(ctx, sub.SubscriptionID)
		if err != nil {
			return err
		}
		switch {
		case cur != nil && *cur == groupID:
			res.Unchanged++
			continue
		case cur != nil:
			res.Moved++
		default:
			res.Joined++
		}
		gid := groupID
		if err := s.repo.InsertWatchMemberEvent(ctx, model.WatchMemberEvent{
			SubscriptionID: sub.SubscriptionID, UserID: sub.UserID, GroupID: &gid, Action: model.WatchActionJoin, Reason: reason, CreatedBy: creator,
		}); err != nil {
			return err
		}
	}
	return nil
}

// WatchSplitInput 是「按拉取窗口随机均分成几个新观察组」的输入。
type WatchSplitInput struct {
	From, To   time.Time
	Groups     int
	NamePrefix string
	Reason     string
}

// WatchSplitResult 是均分结果：建出来的组（带成员数）与内鬼账号跳过的份数。
type WatchSplitResult struct {
	Groups         []WatchGroupView
	SkippedInsider int
}

// SplitWatchWindow 取窗口内成功拉过订阅的订阅（内鬼账号除外），随机打乱后均分进 N 个新建的观察组（名称「前缀-序号」）。
// 已经在别的观察组的订阅也一起换过来。各组建好后再分别配诱饵（不同 IP），看哪组的诱饵被封。
func (s *Service) SplitWatchWindow(ctx context.Context, in WatchSplitInput) (WatchSplitResult, error) {
	if s.tx == nil || s.watchSrc == nil {
		return WatchSplitResult{}, errs.New(errs.Unavailable)
	}
	if !s.watchOn.Load() {
		return WatchSplitResult{}, errs.Invalid(map[string]string{"groups": "观察组功能还没开启（安全 → 开关）"})
	}
	if err := checkWatchWindow(in.From, in.To); err != nil {
		return WatchSplitResult{}, err
	}
	if in.Groups < 1 || in.Groups > watchSplitMax {
		return WatchSplitResult{}, errs.Invalid(map[string]string{"groups": "分成 1 到 10 组"})
	}
	reason, rerr := requireReason(in.Reason)
	if rerr != nil {
		return WatchSplitResult{}, rerr
	}
	prefix, err := normalizeWatchGroup(WatchGroupInput{Name: in.NamePrefix})
	if err != nil {
		return WatchSplitResult{}, err
	}
	rows, err := s.watchSrc.PulledSubscriptions(ctx, in.From, in.To, watchPreviewLimit+1)
	if err != nil {
		return WatchSplitResult{}, err
	}
	if len(rows) > watchPreviewLimit {
		return WatchSplitResult{}, errs.Invalid(map[string]string{"from": "窗口里的订阅超过 5000 份，缩短时间窗"})
	}
	var res WatchSplitResult
	picked := make([]WatchCandidate, 0, len(rows))
	for _, r := range rows {
		if s.IsInsiderAccount(r.UserID) {
			res.SkippedInsider++
			continue
		}
		picked = append(picked, r)
	}
	if len(picked) == 0 {
		return WatchSplitResult{}, errs.Invalid(map[string]string{"from": "窗口里没有可分组的订阅"})
	}
	if err := shuffleWatch(picked); err != nil {
		return WatchSplitResult{}, err
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		res.Groups = res.Groups[:0]
		for i := 0; i < in.Groups; i++ {
			name := fmt.Sprintf("%s-%d", prefix.Name, i+1)
			if len([]rune(name)) > watchNameMax {
				return errs.Invalid(map[string]string{"name": "名称前缀太长"})
			}
			g, err := s.createWatchGroupTx(ctx, WatchGroupInput{Name: name, Note: fmt.Sprintf("拉取窗口 %s ~ %s 随机均分", in.From.Format(time.RFC3339), in.To.Format(time.RFC3339))})
			if err != nil {
				return err
			}
			// 第 i 组拿下标 i、i+N、i+2N…：打乱后的轮转，各组人数最多差 1
			var part []WatchCandidate
			for j := i; j < len(picked); j += in.Groups {
				part = append(part, picked[j])
			}
			var jr WatchJoinResult
			if err := s.joinWatchTx(ctx, g.ID, part, reason, &jr); err != nil {
				return err
			}
			res.Groups = append(res.Groups, watchGroupView(g, jr.Joined+jr.Moved, nil))
		}
		ids := make([]int64, 0, len(res.Groups))
		for _, g := range res.Groups {
			ids = append(ids, g.ID)
		}
		return s.audit.Write(ctx, s.watchAudit(ActionWatchMemberSplit, map[string]any{
			"group_ids": ids, "reason": reason, "from": in.From, "to": in.To, "subscriptions": len(picked), "skipped_insider": res.SkippedInsider,
		}))
	})
	if err != nil {
		return WatchSplitResult{}, mapWatchErr(err)
	}
	s.refreshWatch(ctx)
	return res, nil
}

// shuffleWatch 用密码学随机数原地打乱（Fisher–Yates）：分组不可预测，内鬼猜不到自己和谁同组。
func shuffleWatch(rows []WatchCandidate) error {
	for i := len(rows) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return err
		}
		j := int(n.Int64())
		rows[i], rows[j] = rows[j], rows[i]
	}
	return nil
}

// WatchMemberView 是观察组里的一份订阅。
type WatchMemberView struct {
	SubscriptionID uuid.UUID
	UserID         uuid.UUID
	UID            int64
	Email          string
	Reseller       bool
	Insider        bool
	Reason         string
	JoinedAt       time.Time
}

// ListWatchMembers 列出一个观察组当前的订阅，新入组的在前。
func (s *Service) ListWatchMembers(ctx context.Context, groupID int64) ([]WatchMemberView, error) {
	if s.watchSrc == nil {
		return nil, errs.New(errs.Unavailable)
	}
	rows, err := s.repo.CurrentWatchMembers(ctx, groupID)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.SubscriptionID)
	}
	facts := map[uuid.UUID]WatchCandidate{}
	if len(ids) > 0 {
		subs, err := s.watchSrc.SubscriptionsByID(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, f := range subs {
			facts[f.SubscriptionID] = f
		}
	}
	cands := make([]WatchCandidate, 0, len(rows))
	for _, r := range rows {
		cands = append(cands, WatchCandidate{UserID: r.UserID})
	}
	emails, err := s.watchEmails(ctx, cands)
	if err != nil {
		return nil, err
	}
	out := make([]WatchMemberView, 0, len(rows))
	for _, r := range rows {
		f := facts[r.SubscriptionID]
		out = append(out, WatchMemberView{
			SubscriptionID: r.SubscriptionID, UserID: r.UserID, UID: f.UID, Email: emails[r.UserID], Reseller: f.Reseller,
			Insider: s.IsInsiderAccount(r.UserID), Reason: r.Reason, JoinedAt: r.CreatedAt,
		})
	}
	return out, nil
}

// ReleaseWatchMembers 把一批订阅放回（移出观察组，下次拉取拿回真地址）。不在组里的跳过；开关关着也能放回。返回放回了几份。
func (s *Service) ReleaseWatchMembers(ctx context.Context, subIDs []uuid.UUID, reason string) (int, error) {
	return s.leaveWatch(ctx, subIDs, reason, model.WatchActionRelease, ActionWatchMemberRemove)
}

// leaveWatch 给在组里的订阅追加离组事件（放回或升内鬼组），写一条审计。
func (s *Service) leaveWatch(ctx context.Context, subIDs []uuid.UUID, reason, action, auditAction string) (int, error) {
	if s.tx == nil {
		return 0, errs.New(errs.Unavailable)
	}
	if len(subIDs) == 0 || len(subIDs) > watchBatchMax {
		return 0, errs.Invalid(map[string]string{"subscriptions": "一次 1 到 5000 份订阅"})
	}
	reason, rerr := requireReason(reason)
	if rerr != nil {
		return 0, rerr
	}
	creator := actorID(ctx)
	n := 0
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		n = 0
		for _, id := range subIDs {
			if err := s.repo.LockWatchSubscription(ctx, id); err != nil {
				return err
			}
			cur, err := s.repo.WatchGroupOf(ctx, id)
			if err != nil {
				return err
			}
			if cur == nil {
				continue
			}
			uid, err := s.repo.WatchMemberUser(ctx, id)
			if err != nil {
				return err
			}
			if err := s.repo.InsertWatchMemberEvent(ctx, model.WatchMemberEvent{
				SubscriptionID: id, UserID: uid, Action: action, Reason: reason, CreatedBy: creator,
			}); err != nil {
				return err
			}
			n++
		}
		return s.audit.Write(ctx, s.watchAudit(auditAction, map[string]any{"reason": reason, "subscriptions": n}))
	})
	if err != nil {
		return 0, mapWatchErr(err)
	}
	s.refreshWatch(ctx)
	return n, nil
}

// WatchPromoteResult 是升内鬼组的结果：新加入内鬼组的账号数、移出观察组的订阅数。
type WatchPromoteResult struct {
	Accounts int
	Released int
}

// PromoteWatchMembers 把一批订阅的属主账号升进内鬼组（内鬼组按账号：入组会换掉他全部订阅的节点身份），再把这些订阅移出观察组。
// 分销订阅拒绝：分销商账号下挂着大量下游订阅，整号升内鬼会把正常下游一起换成假线路。
func (s *Service) PromoteWatchMembers(ctx context.Context, subIDs []uuid.UUID, reason string) (WatchPromoteResult, error) {
	if s.watchSrc == nil {
		return WatchPromoteResult{}, errs.New(errs.Unavailable)
	}
	if len(subIDs) == 0 || len(subIDs) > watchBatchMax {
		return WatchPromoteResult{}, errs.Invalid(map[string]string{"subscriptions": "一次 1 到 5000 份订阅"})
	}
	if _, rerr := requireReason(reason); rerr != nil {
		return WatchPromoteResult{}, rerr
	}
	subs, err := s.watchSrc.SubscriptionsByID(ctx, subIDs)
	if err != nil {
		return WatchPromoteResult{}, err
	}
	users := []uuid.UUID{}
	seen := map[uuid.UUID]bool{}
	for _, sub := range subs {
		if sub.Reseller {
			return WatchPromoteResult{}, errs.Invalid(map[string]string{"subscriptions": fmt.Sprintf("订阅 %d 是分销订阅，不能整号升内鬼组；先放回，再单独处理", sub.UID)})
		}
		if !seen[sub.UserID] {
			seen[sub.UserID] = true
			users = append(users, sub.UserID)
		}
	}
	var res WatchPromoteResult
	for _, u := range users {
		added, err := s.AddInsiderAccount(ctx, u, reason)
		if err != nil {
			return res, err
		}
		if added {
			res.Accounts++
		}
	}
	ids := make([]uuid.UUID, 0, len(subs))
	for _, sub := range subs {
		ids = append(ids, sub.SubscriptionID)
	}
	if len(ids) == 0 {
		return res, nil
	}
	res.Released, err = s.leaveWatch(ctx, ids, reason, model.WatchActionPromote, ActionWatchMemberUp)
	return res, err
}
