package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 唯一诱饵人工批准与误伤回滚的审计动作名（与前端 audit-actions.ts 严格一一对应）。
const (
	ActionCanaryApprove  = "guard.canary.approve"
	ActionCanaryRollback = "guard.canary.rollback"

	defaultCanaryWatchGroupName = "Guard-v2-唯一诱饵观察组"
	defaultCanaryHostZone       = "canary.guard.internal"
	defaultCanarySNIZone        = "sni.guard.internal"
	canaryRollbackReasonMax     = 200
)

// CanarySubInfo 是用户活跃订阅的轻量视图（供批准入观察组签发唯一诱饵时选定订阅）。
type CanarySubInfo struct {
	SubscriptionID uuid.UUID
	UserID         uuid.UUID
	Active         bool
	Reseller       bool
}

// CanarySubLookup 由 app 层桥接 subscription / settings / node：查用户活跃订阅并提供默认诱饵域名后缀与兜底节点 IP。
type CanarySubLookup interface {
	UserActiveSubscription(ctx context.Context, userID uuid.UUID) (CanarySubInfo, bool, error)
	CanaryBaitDefaults(ctx context.Context) (hostZone, sniZone string, baitIPs []string)
}

// UseCanarySecret 注入唯一诱饵 HMAC 派生密钥（主密钥 HKDF 派生）。
func (s *Service) UseCanarySecret(secret []byte) {
	if len(secret) == 0 {
		s.canarySecret = nil
		return
	}
	cp := make([]byte, len(secret))
	copy(cp, secret)
	s.canarySecret = cp
}

// UseCanarySubLookup 注入订阅与默认诱饵配置兜底查询端口。
func (s *Service) UseCanarySubLookup(l CanarySubLookup) { s.canarySubs = l }

// CanaryBindingView 是对外展示的一条持久化唯一诱饵绑定记录。
type CanaryBindingView struct {
	BindingID        string
	WatchGroupID     int64
	SubscriptionID   uuid.UUID
	UserID           uuid.UUID
	Email            string
	ApprovedBy       string
	ApprovedAt       time.Time
	Epoch            int
	BaitIP           string
	BaitPort         int
	BaitHost         string
	BaitSNI          string
	Status           string
	AssignedAt       time.Time
	FirstDeliveredAt *time.Time
	LastDeliveredAt  *time.Time
	DeliveredPulls   int
	SelfCheckHits    int
	HostileHits      int
	LastHostileAt    *time.Time
	DecidedAt        *time.Time
	DecisionReason   string
	Retired          bool
	RollbackBy       string
	RollbackReason   string
	RolledBackAt     *time.Time
}

// ReviewQueueItem 是 Guard v2 待人工审核清单的一行：账号三轨分数、完整证据链与关联诱饵状态。
type ReviewQueueItem struct {
	UserID               uuid.UUID
	Email                string
	Verdict              string
	Score                int
	Rules                int
	Strong               bool
	Disposition          string
	PrimaryTrack         string
	LeakScore            int
	AbuseScore           int
	ResellScore          int
	ManualReviewRequired bool
	ArchiveOnlyNote      string
	V2Evidence           json.RawMessage
	UpdatedAt            time.Time
	ActiveCanary         *CanaryBindingView
	Canaries             []CanaryBindingView
}

// ApproveWatchInput 是后台管理员人工点击「确认入观察组并下发唯一诱饵」的输入。
type ApproveWatchInput struct {
	WatchGroupID   *int64
	SubscriptionID *uuid.UUID
	Note           string
	Reason         string
	HostZone       string
	SNIZone        string
	BaitIPs        []string
}

func canaryViewFrom(r model.CanaryBindingRow, email string) CanaryBindingView {
	var gid int64
	if r.WatchGroupID != nil {
		gid = *r.WatchGroupID
	}
	return CanaryBindingView{
		BindingID:        r.BindingID,
		WatchGroupID:     gid,
		SubscriptionID:   r.SubscriptionID,
		UserID:           r.UserID,
		Email:            email,
		ApprovedBy:       r.ApprovedBy,
		ApprovedAt:       r.ApprovedAt,
		Epoch:            r.Epoch,
		BaitIP:           r.BaitIP,
		BaitPort:         r.BaitPort,
		BaitHost:         r.BaitHost,
		BaitSNI:          r.BaitSNI,
		Status:           r.Status,
		AssignedAt:       r.AssignedAt,
		FirstDeliveredAt: r.FirstDeliveredAt,
		LastDeliveredAt:  r.LastDeliveredAt,
		DeliveredPulls:   r.DeliveredPulls,
		SelfCheckHits:    r.SelfCheckHits,
		HostileHits:      r.HostileHits,
		LastHostileAt:    r.LastHostileAt,
		DecidedAt:        r.DecidedAt,
		DecisionReason:   r.DecisionReason,
		Retired:          r.Retired,
		RollbackBy:       r.RollbackBy,
		RollbackReason:   r.RollbackReason,
		RolledBackAt:     r.RolledBackAt,
	}
}

func canaryBindingFromRow(r model.CanaryBindingRow) CanaryBinding {
	var gid int64
	if r.WatchGroupID != nil {
		gid = *r.WatchGroupID
	}
	return CanaryBinding{
		BindingID:        r.BindingID,
		WatchGroupID:     gid,
		SubscriptionID:   r.SubscriptionID.String(),
		AccountID:        r.UserID.String(),
		ApprovedBy:       r.ApprovedBy,
		ApprovedAt:       r.ApprovedAt,
		Epoch:            r.Epoch,
		BaitIP:           r.BaitIP,
		BaitPort:         r.BaitPort,
		BaitHost:         r.BaitHost,
		BaitSNI:          r.BaitSNI,
		Status:           r.Status,
		AssignedAt:       r.AssignedAt,
		FirstDeliveredAt: r.FirstDeliveredAt,
		LastDeliveredAt:  r.LastDeliveredAt,
		DeliveredPulls:   r.DeliveredPulls,
		SelfCheckHits:    r.SelfCheckHits,
		HostileHits:      r.HostileHits,
		LastHostileAt:    r.LastHostileAt,
		DecidedAt:        r.DecidedAt,
		DecisionReason:   r.DecisionReason,
		Retired:          r.Retired,
	}
}

// ListReviewQueue 分页列出待人工审核确认的灰区账号（manual_review_required = true），附邮箱、证据链与历史诱饵。
func (s *Service) ListReviewQueue(ctx context.Context, limit, offset int) ([]ReviewQueueItem, int64, error) {
	rows, total, err := s.repo.ListReviewQueueVerdicts(ctx, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.UserID)
	}
	emails := s.emailsOf(ctx, ids)
	bindings, err := s.repo.ListCanaryBindingsByUsers(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	byUser := make(map[uuid.UUID][]CanaryBindingView, len(ids))
	for _, b := range bindings {
		byUser[b.UserID] = append(byUser[b.UserID], canaryViewFrom(b, emails[b.UserID]))
	}
	out := make([]ReviewQueueItem, 0, len(rows))
	for _, r := range rows {
		cbs := byUser[r.UserID]
		if cbs == nil {
			cbs = []CanaryBindingView{}
		}
		var active *CanaryBindingView
		for i := range cbs {
			if !cbs[i].Retired && cbs[i].Status == CanaryStatusObserving {
				c := cbs[i]
				active = &c
				break
			}
		}
		out = append(out, ReviewQueueItem{
			UserID:               r.UserID,
			Email:                emails[r.UserID],
			Verdict:              r.Verdict,
			Score:                r.Score,
			Rules:                r.Rules,
			Strong:               r.Strong,
			Disposition:          r.Disposition,
			PrimaryTrack:         r.PrimaryTrack,
			LeakScore:            r.LeakScore,
			AbuseScore:           r.AbuseScore,
			ResellScore:          r.ResellScore,
			ManualReviewRequired: r.ManualReviewRequired,
			ArchiveOnlyNote:      r.ArchiveOnlyNote,
			V2Evidence:           parseV2EvidenceRaw(r.V2Evidence),
			UpdatedAt:            r.UpdatedAt,
			ActiveCanary:         active,
			Canaries:             cbs,
		})
	}
	return out, total, nil
}

// ListCanaryBindings 分页列出唯一诱饵绑定；status 为空时列出全部状态。
func (s *Service) ListCanaryBindings(ctx context.Context, status string, limit, offset int) ([]CanaryBindingView, int64, error) {
	status = strings.TrimSpace(status)
	if status != "" && status != CanaryStatusObserving && status != CanaryStatusConfirmedInsider &&
		status != CanaryStatusCleared && status != CanaryStatusRolledBack {
		return nil, 0, errs.Invalid(map[string]string{"status": "状态不合法"})
	}
	rows, total, err := s.repo.ListCanaryBindings(ctx, status, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.UserID)
	}
	emails := s.emailsOf(ctx, ids)
	out := make([]CanaryBindingView, 0, len(rows))
	for _, r := range rows {
		out = append(out, canaryViewFrom(r, emails[r.UserID]))
	}
	return out, total, nil
}

func requireAdminActor(ctx context.Context) (authn.Principal, error) {
	p, ok := authn.From(ctx)
	if !ok || p.UserID == uuid.Nil {
		return authn.Principal{}, errs.New(errs.Unauthorized)
	}
	if p.Audience != authn.AudienceAdmin {
		return authn.Principal{}, errs.New(errs.Forbidden)
	}
	return p, nil
}

func (s *Service) resolveCanarySecret(ctx context.Context) ([]byte, error) {
	if len(s.canarySecret) > 0 {
		return s.canarySecret, nil
	}
	if s.sealer != nil {
		sg, err := s.signer(ctx)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(sg.priv)
		return sum[:], nil
	}
	return nil, errs.Newf(errs.Unavailable, "未装配唯一诱饵派生密钥")
}

func (s *Service) resolveUserSubscriptionForCanary(ctx context.Context, userID uuid.UUID, explicit *uuid.UUID, now time.Time) (uuid.UUID, error) {
	if explicit != nil && *explicit != uuid.Nil {
		if s.watchSrc != nil {
			rows, err := s.watchSrc.SubscriptionsByID(ctx, []uuid.UUID{*explicit})
			if err != nil {
				return uuid.Nil, err
			}
			// 查不到就拒绝：否则写进一条指向不存在订阅的绑定，同时清掉待复核标记
			if len(rows) == 0 {
				return uuid.Nil, errs.Invalid(map[string]string{"subscription_id": "订阅不存在"})
			}
			if rows[0].UserID != userID {
				return uuid.Nil, errs.Invalid(map[string]string{"subscription_id": "该订阅不属于目标账号"})
			}
			if rows[0].Reseller {
				return uuid.Nil, errs.Invalid(map[string]string{"subscription_id": "分销订阅不能按个人账号下发唯一诱饵"})
			}
		}
		return *explicit, nil
	}
	if s.canarySubs != nil {
		info, ok, err := s.canarySubs.UserActiveSubscription(ctx, userID)
		if err != nil {
			return uuid.Nil, err
		}
		if ok && info.SubscriptionID != uuid.Nil {
			if info.Reseller {
				return uuid.Nil, errs.Invalid(map[string]string{"user_id": "分销商订阅不按个人账号下发唯一诱饵"})
			}
			return info.SubscriptionID, nil
		}
	}
	if s.watchSrc != nil {
		rows, err := s.watchSrc.PulledSubscriptions(ctx, now.Add(-watchWindowMax), now.Add(time.Minute), watchPreviewLimit)
		if err != nil {
			return uuid.Nil, err
		}
		for _, r := range rows {
			if r.UserID == userID && !r.Reseller {
				return r.SubscriptionID, nil
			}
		}
	}
	return uuid.Nil, errs.Invalid(map[string]string{"user_id": "该账号没有可绑定唯一诱饵的活跃个人订阅"})
}

func (s *Service) resolveCanaryBaitParams(ctx context.Context, groupID int64, in ApproveWatchInput) (hostZone, sniZone string, baitIPs []string, err error) {
	hostZone = strings.TrimSpace(in.HostZone)
	sniZone = strings.TrimSpace(in.SNIZone)
	seenIP := map[string]bool{}
	addIP := func(raw string) {
		raw = strings.TrimSpace(raw)
		if ip := net.ParseIP(raw); ip != nil {
			s := ip.String()
			if !seenIP[s] {
				seenIP[s] = true
				baitIPs = append(baitIPs, s)
			}
		}
	}
	for _, raw := range in.BaitIPs {
		addIP(raw)
	}

	baits, err := s.repo.AllWatchBaits(ctx)
	if err != nil {
		return "", "", nil, err
	}
	collectFromBait := func(b model.WatchBait) {
		bh := strings.TrimSpace(b.BaitHost)
		if net.ParseIP(bh) != nil {
			addIP(bh)
			return
		}
		if bh != "" {
			if hostZone == "" {
				hostZone = bh
			}
			if sniZone == "" {
				sniZone = bh
			}
		}
	}
	for _, b := range baits {
		if b.GroupID == groupID {
			collectFromBait(b)
		}
	}
	if len(baitIPs) == 0 {
		for _, b := range baits {
			if b.GroupID != groupID {
				collectFromBait(b)
			}
		}
	}
	if s.canarySubs != nil && (len(baitIPs) == 0 || hostZone == "" || sniZone == "") {
		defHost, defSNI, defIPs := s.canarySubs.CanaryBaitDefaults(ctx)
		if hostZone == "" && defHost != "" {
			hostZone = defHost
		}
		if sniZone == "" && defSNI != "" {
			sniZone = defSNI
		}
		if len(baitIPs) == 0 {
			for _, ip := range defIPs {
				addIP(ip)
			}
		}
	}
	if len(baitIPs) == 0 && s.nodes != nil {
		if rawAddrs, nerr := s.nodes.DefenseInfraAddrs(ctx); nerr == nil {
			for _, ip := range rawAddrs {
				addIP(ip)
			}
		}
	}
	if hostZone == "" {
		hostZone = defaultCanaryHostZone
	}
	if sniZone == "" {
		sniZone = defaultCanarySNIZone
	}
	if len(baitIPs) == 0 {
		return "", "", nil, errs.Invalid(map[string]string{"bait_ips": "没有可用的诱饵节点 IP，请先在观察组配置诱饵地址"})
	}
	return hostZone, sniZone, baitIPs, nil
}

// ApproveWatchGroup 经后台管理员人工确认，将审核清单中的候选账号编入观察组并确定性签发唯一诱饵凭据（绝不自动入组）。
func (s *Service) ApproveWatchGroup(ctx context.Context, userID uuid.UUID, in ApproveWatchInput) (CanaryBindingView, error) {
	p, err := requireAdminActor(ctx)
	if err != nil {
		return CanaryBindingView{}, err
	}
	if p.UserID == userID {
		return CanaryBindingView{}, errs.Invalid(map[string]string{"user_id": "不能将当前登录管理员自己加入观察组"})
	}
	if s.IsInsiderAccount(userID) {
		return CanaryBindingView{}, errs.Invalid(map[string]string{"user_id": "该账号已在内鬼组，无需再入观察组"})
	}
	rawReason := strings.TrimSpace(in.Reason)
	if rawReason == "" {
		rawReason = strings.TrimSpace(in.Note)
	}
	reason, rerr := requireReason(rawReason)
	if rerr != nil {
		return CanaryBindingView{}, rerr
	}
	secret, err := s.resolveCanarySecret(ctx)
	if err != nil {
		return CanaryBindingView{}, err
	}
	now := s.clock().UTC()
	subID, err := s.resolveUserSubscriptionForCanary(ctx, userID, in.SubscriptionID, now)
	if err != nil {
		return CanaryBindingView{}, err
	}

	var saved model.CanaryBindingRow
	err = s.inTx(ctx, func(ctx context.Context) error {
		var groupID int64
		if in.WatchGroupID != nil && *in.WatchGroupID > 0 {
			g, err := s.openWatchGroup(ctx, *in.WatchGroupID)
			if err != nil {
				return mapWatchErr(err)
			}
			groupID = g.ID
		} else {
			open, err := s.repo.ListWatchGroups(ctx, false)
			if err != nil {
				return mapWatchErr(err)
			}
			for _, g := range open {
				if g.Name == defaultCanaryWatchGroupName {
					groupID = g.ID
					break
				}
			}
			if groupID == 0 {
				if len(open) >= watchGroupMax {
					groupID = open[0].ID
				} else {
					actor := p.UserID
					ng := model.WatchGroup{
						Name:      defaultCanaryWatchGroupName,
						Note:      "Guard v2 人工审核批准下发唯一诱饵默认观察组",
						CreatedBy: &actor,
						UpdatedAt: now,
					}
					if err := s.repo.CreateWatchGroup(ctx, &ng); err != nil {
						return mapWatchErr(err)
					}
					groupID = ng.ID
				}
			}
		}

		hostZone, sniZone, baitIPs, err := s.resolveCanaryBaitParams(ctx, groupID, in)
		if err != nil {
			return err
		}
		if s.tx != nil {
			if err := s.repo.LockWatchSubscription(ctx, subID); err != nil {
				return err
			}
		}
		active, err := s.repo.ActiveCanaryOfSub(ctx, subID)
		if err != nil {
			return err
		}
		if active != nil {
			return errs.Newf(errs.Conflict, "该订阅已存在观察中的唯一诱饵绑定")
		}
		epoch, err := s.repo.NextCanaryEpoch(ctx, subID)
		if err != nil {
			return err
		}
		cb, err := AssignCanary(secret, groupID, subID.String(), userID.String(), p.UserID.String(), hostZone, sniZone, baitIPs, epoch, now, DefaultCanaryConfig())
		if err != nil {
			return errs.Invalid(map[string]string{"canary": err.Error()})
		}

		curGroup, err := s.repo.WatchGroupOf(ctx, subID)
		if err != nil {
			return err
		}
		if curGroup == nil || *curGroup != groupID {
			gid := groupID
			actor := p.UserID
			evReason := reason
			if evReason == "" {
				evReason = "人工审核批准签发唯一诱饵 " + cb.BindingID
			}
			if err := s.repo.InsertWatchMemberEvent(ctx, model.WatchMemberEvent{
				SubscriptionID: subID,
				UserID:         userID,
				GroupID:        &gid,
				Action:         model.WatchActionJoin,
				Reason:         evReason,
				CreatedBy:      &actor,
			}); err != nil {
				return err
			}
		}

		gidCopy := groupID
		saved = model.CanaryBindingRow{
			BindingID:      cb.BindingID,
			WatchGroupID:   &gidCopy,
			SubscriptionID: subID,
			UserID:         userID,
			ApprovedBy:     cb.ApprovedBy,
			ApprovedAt:     cb.ApprovedAt,
			Epoch:          cb.Epoch,
			BaitIP:         cb.BaitIP,
			BaitPort:       cb.BaitPort,
			BaitHost:       cb.BaitHost,
			BaitSNI:        cb.BaitSNI,
			Status:         cb.Status,
			AssignedAt:     cb.AssignedAt,
		}
		if err := s.repo.UpsertCanaryBinding(ctx, saved); err != nil {
			return err
		}
		if err := s.repo.ClearManualReviewRequired(ctx, userID); err != nil {
			return err
		}
		uid := userID
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionCanaryApprove,
			ResourceType: "user",
			ResourceID:   &uid,
			Data: map[string]any{
				"binding_id":      saved.BindingID,
				"watch_group_id":  groupID,
				"subscription_id": subID.String(),
				"epoch":           saved.Epoch,
				"reason":          reason,
			},
		})
	})
	if err != nil {
		return CanaryBindingView{}, err
	}
	s.refreshWatch(ctx)
	return canaryViewFrom(saved, s.emailOf(ctx, userID)), nil
}

// RollbackCanaryBinding 一键回滚唯一诱饵误伤：废弃诱饵槽位（retired=true, status='rolled_back'）、若仍在观察组则追加放回事件，并写审计。
func (s *Service) RollbackCanaryBinding(ctx context.Context, bindingID, reason string) (CanaryBindingView, error) {
	p, err := requireAdminActor(ctx)
	if err != nil {
		return CanaryBindingView{}, err
	}
	bindingID = strings.TrimSpace(bindingID)
	if len(bindingID) < 8 || len(bindingID) > 64 {
		return CanaryBindingView{}, errs.New(errs.NotFound)
	}
	reason = strings.TrimSpace(reason)
	rc := utf8.RuneCountInString(reason)
	if rc == 0 || rc > canaryRollbackReasonMax {
		return CanaryBindingView{}, errs.Invalid(map[string]string{"reason": "请填写 1 到 200 字的回滚原因"})
	}
	now := s.clock().UTC()
	var outRow model.CanaryBindingRow

	err = s.inTx(ctx, func(ctx context.Context) error {
		row, err := s.repo.GetCanaryBinding(ctx, bindingID)
		if err != nil {
			return err
		}
		if row == nil {
			return errs.New(errs.NotFound)
		}
		if row.Status == CanaryStatusRolledBack {
			return errs.Newf(errs.Conflict, "该唯一诱饵已回滚")
		}

		updated, rec := RollbackCanary(canaryBindingFromRow(*row), p.UserID.String(), reason, now)
		ok, err := s.repo.RollbackCanaryBinding(ctx, bindingID, rec.OperatorID, rec.Reason, updated.DecisionReason, rec.RolledBackAt)
		if err != nil {
			return err
		}
		if !ok {
			return errs.Newf(errs.Conflict, "该唯一诱饵已回滚")
		}

		if s.tx != nil {
			if err := s.repo.LockWatchSubscription(ctx, row.SubscriptionID); err != nil {
				return err
			}
		}
		curGroup, err := s.repo.WatchGroupOf(ctx, row.SubscriptionID)
		if err != nil {
			return err
		}
		if curGroup != nil && (row.WatchGroupID == nil || *curGroup == *row.WatchGroupID) {
			actor := p.UserID
			if err := s.repo.InsertWatchMemberEvent(ctx, model.WatchMemberEvent{
				SubscriptionID: row.SubscriptionID,
				UserID:         row.UserID,
				Action:         model.WatchActionRelease,
				Reason:         "诱饵误伤回滚：" + rec.Reason,
				CreatedBy:      &actor,
			}); err != nil {
				return err
			}
		}
		if err := s.repo.ClearManualReviewRequired(ctx, row.UserID); err != nil {
			return err
		}

		outRow = *row
		outRow.Status = CanaryStatusRolledBack
		outRow.Retired = true
		outRow.DecidedAt = &rec.RolledBackAt
		outRow.DecisionReason = updated.DecisionReason
		outRow.RollbackBy = rec.OperatorID
		outRow.RollbackReason = rec.Reason
		outRow.RolledBackAt = &rec.RolledBackAt

		uid := row.UserID
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionCanaryRollback,
			ResourceType: "user",
			ResourceID:   &uid,
			Data: map[string]any{
				"binding_id":        rec.BindingID,
				"subscription_id":   row.SubscriptionID.String(),
				"reason":            rec.Reason,
				"retired_bait_host": rec.RetiredBaitHost,
				"retired_bait_sni":  rec.RetiredBaitSNI,
				"retired_bait_port": rec.RetiredBaitPort,
			},
		})
	})
	if err != nil {
		return CanaryBindingView{}, err
	}
	s.refreshWatch(ctx)
	return canaryViewFrom(outRow, s.emailOf(ctx, outRow.UserID)), nil
}
