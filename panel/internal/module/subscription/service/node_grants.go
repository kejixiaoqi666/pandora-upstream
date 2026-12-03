package service

// 独立节点授权（node_grants，2026-11-12 由 node 迁来，表属本模块）：把某个节点单独授权给某个用户，只出现在他的订阅里、只放行他连这个节点。
// 授权不看池与用户组，绑在用户的一份订阅上（没绑的不服务）。订阅生效时，授权是在套餐线路之外并上这几个节点；
// 订阅过期或续费窗口关闭后，只要绑着的授权还没到期、冻住的最后一期流量没用完，名单仍把这份订阅并进授权节点、不进套餐绑的池
// （repo/serving.go 的 grant_only；用户 2026-11-21 定：买了独立节点，套餐过期不影响它；关窗也不影响，待拍板第 97 项），
// 订阅链接照常能拉、只下发授权节点（pull.go 的 pullGrantOnly）。名单与拉取用同一个条件（repo.grantOnlyCond）；
// 关窗时绑着有效授权的不吊销凭据（expire.go）。冻住的流量用完后，续费这个节点时履约会改放到正在用的那份（node_grant_purchase.go）。
// 例外是后台终止与分销销毁（terminate.go）：终止一份订阅时把绑在它上面的有效授权解绑并通知名单，终止后它不留在任何节点上；
// 授权本身还在，用户或管理员改绑到另一份订阅后照常用。主人账号停用、封禁时名单与拉取都不服务。
// 分销订阅过期后不走 grant_only：名单与拉取都不放行。
// 同一个节点可授权给多个用户（不限人数）；流量照常记在用户自己的订阅上（并入套餐流量，不另设额度）。
// 节点的名字、存在与否、挂在哪些套餐的商品下、名单纪元都属 node，经 GrantNodes 端口取；审计动作沿用 node.grant_* 代号。

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 授权状态与来源（库里 node_grants 的 CHECK 同口径）。
const (
	NodeGrantActive  = "active"
	NodeGrantRevoked = "revoked"
	NodeGrantExpired = "expired"

	NodeGrantSourceAdmin = "admin"
	NodeGrantSourceOrder = "order"
)

const nodeGrantNoteMax = 200

// GrantNodes 由 node 模块实现：授权要用到的节点事实（nodes 表属 node）与名单纪元。
type GrantNodes interface {
	// GrantNodeNames 是这些节点的展示名（展示名优先、没有用名称；含已删除的节点）。
	GrantNodeNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	// GrantNode 是一个没删除的节点的展示名；节点不存在或已删除回 false。
	GrantNode(ctx context.Context, id uuid.UUID) (string, bool, error)
	// MarkUsersChanged 登记提交后推进名单纪元（同一事务只推一次；ctx 没有事务时立即推）。
	MarkUsersChanged(ctx context.Context)
	// BumpUsersEpoch 立即推进名单纪元，失败返回错误（周期任务用）。
	BumpUsersEpoch(ctx context.Context) error
	// PlanPoolAdmits 逐问回答节点在不在这份订阅的套餐池里，与名单按池放行同一套判断（node 的 poolRosters：节点所在的池与套餐绑的池
	// 有交集且池的用户组限定放行这个账号的组；管理员的订阅进节点所在的每一个池；账号不是 active 的为假）。只读、不加行锁。
	// 扣量里独立节点授权用满或刚结束后迟到的流量用（charge.go）。
	PlanPoolAdmits(ctx context.Context, qs []PlanPoolQuery) ([]bool, error)
}

// PlanPoolQuery 是 PlanPoolAdmits 的一问：这份订阅（属主、套餐版本、是不是管理员的）在节点 NodeID 上能不能按套餐池放行。
type PlanPoolQuery struct {
	NodeID        uuid.UUID
	UserID        uuid.UUID
	PlanVersionID uuid.UUID
	Admin         bool
}

// UseGrantNodes 只在启动装配时调用（不并发安全）。
func (s *Service) UseGrantNodes(n GrantNodes) { s.grantNodes = n }

// NodeGrant 是后台看到的一条独立节点授权。
type NodeGrant struct {
	ID        uuid.UUID
	NodeID    uuid.UUID
	NodeName  string
	UserID    uuid.UUID
	UserEmail string
	// SubscriptionID 是节点绑定的那一份订阅；为空 = 还没绑（不服务）
	SubscriptionID *uuid.UUID
	Source         string
	Status         string
	// Effective 为真表示此刻真的生效：状态有效且没过期（到期但周期任务还没翻状态的不算）
	Effective bool
	ExpiresAt *time.Time
	Note      string
	CreatedBy *uuid.UUID
	CreatedAt time.Time
	RevokedAt *time.Time
	// OrderID 是来源为 order 的授权最近一次购买或续费的订单
	OrderID *uuid.UUID
	// Traffic 是本期流量；空 = 不限额（流量记在所绑的那份套餐上）
	Traffic *GrantTraffic
}

// NodeGrantInput 是新增授权的入参。ExpiresAt 为 nil 表示长期有效；备注最多 200 字。
// SubscriptionID 是绑哪一份订阅（必须是这个用户的）；为空时绑他当前合格的那份，一份都没有就先不绑（不服务，等用户或管理员绑定）。
type NodeGrantInput struct {
	NodeID         uuid.UUID
	UserID         uuid.UUID
	SubscriptionID *uuid.UUID
	ExpiresAt      *time.Time
	Note           string
}

// NodeGrantPatch 是改授权的入参：只改传了的项。ClearExpiry 为真把到期时间清成长期有效；SubscriptionID 非空是改绑到这一份。
type NodeGrantPatch struct {
	ExpiresAt      *time.Time
	ClearExpiry    bool
	Note           *string
	SubscriptionID *uuid.UUID
}

func grantInvalid(field, message string) error {
	return errs.Invalid(map[string]string{field: message})
}

// grantActor 是 ctx 里登录主体的用户 id（审计与 created_by 用）；没有主体为 nil。
func grantActor(ctx context.Context) *uuid.UUID {
	if p, ok := authn.From(ctx); ok {
		id := p.UserID
		return &id
	}
	return nil
}

func (s *Service) grantNodesPort() (GrantNodes, error) {
	if s.grantNodes == nil {
		return nil, errs.New(errs.Unavailable)
	}
	return s.grantNodes, nil
}

func nodeGrantView(g model.NodeGrant, nodeName string, emails map[uuid.UUID]string, now time.Time) NodeGrant {
	eff := g.Status == NodeGrantActive && (g.ExpiresAt == nil || g.ExpiresAt.After(now))
	return NodeGrant{
		ID: g.ID, NodeID: g.NodeID, NodeName: nodeName, UserID: g.UserID, UserEmail: emails[g.UserID],
		SubscriptionID: g.SubscriptionID, Source: g.Source, Status: g.Status, Effective: eff, ExpiresAt: g.ExpiresAt, Note: g.Note,
		CreatedBy: g.CreatedBy, CreatedAt: g.CreatedAt, RevokedAt: g.RevokedAt, OrderID: g.OrderID, Traffic: grantTrafficOf(g),
	}
}

// GrantTraffic 是一条授权本期的流量（00183）：每月按购买时刻清零。
type GrantTraffic struct {
	Limit int64
	Used  int64
	// ResetAt 是下次清零时间（本期结束）
	ResetAt time.Time
}

// Exhausted 报告本期流量已用完（节点暂停到下次清零）。
func (t *GrantTraffic) Exhausted() bool { return t != nil && t.Used >= t.Limit }

// grantTrafficOf 取授权的流量视图；不限额回 nil。
func grantTrafficOf(g model.NodeGrant) *GrantTraffic {
	if g.TrafficLimit == nil || g.TrafficPeriodEnd == nil {
		return nil
	}
	return &GrantTraffic{Limit: *g.TrafficLimit, Used: g.TrafficUsed, ResetAt: *g.TrafficPeriodEnd}
}

// nodeGrantNames 批量取这些授权的节点展示名。
func (s *Service) nodeGrantNames(ctx context.Context, rows []model.NodeGrant) (map[uuid.UUID]string, error) {
	if len(rows) == 0 {
		return map[uuid.UUID]string{}, nil
	}
	gn, err := s.grantNodesPort()
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.NodeID)
	}
	return gn.GrantNodeNames(ctx, sortedUniqueIDs(ids))
}

func (s *Service) nodeGrantViews(ctx context.Context, rows []model.NodeGrant) ([]NodeGrant, error) {
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.UserID)
	}
	ids = sortedUniqueIDs(ids)
	emails := map[uuid.UUID]string{}
	if len(ids) > 0 {
		var err error
		if emails, err = s.users.Emails(ctx, ids); err != nil {
			return nil, err
		}
	}
	names, err := s.nodeGrantNames(ctx, rows)
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := make([]NodeGrant, len(rows))
	for i, r := range rows {
		out[i] = nodeGrantView(r, names[r.NodeID], emails, now)
	}
	return out, nil
}

// ListUserNodeGrants 列出一个用户的全部独立节点授权（含收回、到期的），新的在前。
func (s *Service) ListUserNodeGrants(ctx context.Context, userID uuid.UUID) ([]NodeGrant, error) {
	rows, err := s.repo.NodeGrantsByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.nodeGrantViews(ctx, rows)
}

// ListNodeGrants 列出一个节点的全部授权（含收回、到期的），新的在前。节点不存在回 NotFound。
func (s *Service) ListNodeGrants(ctx context.Context, nodeID uuid.UUID) ([]NodeGrant, error) {
	gn, err := s.grantNodesPort()
	if err != nil {
		return nil, err
	}
	if _, ok, err := gn.GrantNode(ctx, nodeID); err != nil {
		return nil, err
	} else if !ok {
		return nil, errs.New(errs.NotFound)
	}
	rows, err := s.repo.NodeGrantsByNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	return s.nodeGrantViews(ctx, rows)
}

func checkNodeGrantNote(note string) (string, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > nodeGrantNoteMax {
		return "", grantInvalid("note", "备注最多 200 个字")
	}
	return note, nil
}

func (s *Service) checkNodeGrantExpiry(t *time.Time) error {
	if t != nil && !t.After(s.now()) {
		return grantInvalid("expires_at", "到期时间要晚于现在")
	}
	return nil
}

// CreateNodeGrant 把一个节点授权给一个用户，写审计，提交后推进名单纪元（订阅线路缓存随之清掉）。
// 节点不存在或已删除回 NotFound；用户不存在回校验错误；同一（节点, 用户）已有有效授权回 Conflict。
func (s *Service) CreateNodeGrant(ctx context.Context, in NodeGrantInput) (NodeGrant, error) {
	note, err := checkNodeGrantNote(in.Note)
	if err != nil {
		return NodeGrant{}, err
	}
	if err := s.checkNodeGrantExpiry(in.ExpiresAt); err != nil {
		return NodeGrant{}, err
	}
	gn, err := s.grantNodesPort()
	if err != nil {
		return NodeGrant{}, err
	}
	emails, err := s.users.Emails(ctx, []uuid.UUID{in.UserID})
	if err != nil {
		return NodeGrant{}, err
	}
	if _, ok := emails[in.UserID]; !ok {
		return NodeGrant{}, grantInvalid("user_id", "用户不存在")
	}
	var out NodeGrant
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.checkAdminGrantBind(ctx, in.UserID, in.SubscriptionID); err != nil {
			return err
		}
		nodeName, ok, err := gn.GrantNode(ctx, in.NodeID)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		subID := in.SubscriptionID
		if subID == nil {
			// 没指定就绑他当前合格的那份（锁住后仍生效的第一份）；一份都没有先不绑（不服务），之后用户买了套餐自己绑或管理员来绑
			targets, err := s.grantBindTargets(ctx, in.UserID, in.NodeID)
			if err != nil {
				return err
			}
			for _, t := range targets {
				st, ok, err := s.lockGrantTarget(ctx, in.UserID, t.ID)
				if err != nil {
					return err
				}
				if ok && st == StateLive {
					subID = &t.ID
					break
				}
			}
		}
		g := &model.NodeGrant{
			NodeID: in.NodeID, UserID: in.UserID, SubscriptionID: subID, Source: NodeGrantSourceAdmin, Status: NodeGrantActive,
			ExpiresAt: in.ExpiresAt, Note: note, CreatedBy: grantActor(ctx),
		}
		if err := s.repo.InsertNodeGrant(ctx, g); err != nil {
			return nodeGrantDBErr(err)
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action:       "node.grant_create",
			ResourceType: "user",
			ResourceID:   &in.UserID,
			Data:         nodeGrantAuditData(g, nodeName),
		}); err != nil {
			return err
		}
		gn.MarkUsersChanged(ctx)
		out = nodeGrantView(*g, nodeName, emails, s.now())
		return nil
	})
	return out, err
}

// checkAdminGrantPatchable 是后台改授权对授权行的校验（改绑时锁前锁后各一次）：没有回 NotFound，已收回或已到期回 Conflict。
func checkAdminGrantPatchable(g model.NodeGrant, ok bool, now time.Time) error {
	if !ok {
		return errs.New(errs.NotFound)
	}
	if g.Status != NodeGrantActive || (g.ExpiresAt != nil && !g.ExpiresAt.After(now)) {
		return errs.Newf(errs.Conflict, "这条授权已收回或已到期，要重新授权")
	}
	return nil
}

// grantBoundTo 报告授权现在是不是绑在这一份订阅上。
func grantBoundTo(g model.NodeGrant, subID uuid.UUID) bool {
	return g.SubscriptionID != nil && *g.SubscriptionID == subID
}

// UpdateNodeGrant 改一条有效授权的到期时间与备注。已收回或已到期的授权不能改（要重新授权）。
func (s *Service) UpdateNodeGrant(ctx context.Context, id uuid.UUID, p NodeGrantPatch) (NodeGrant, error) {
	if p.ExpiresAt != nil && p.ClearExpiry {
		return NodeGrant{}, grantInvalid("expires_at", "到期时间与长期有效不能同时给")
	}
	if err := s.checkNodeGrantExpiry(p.ExpiresAt); err != nil {
		return NodeGrant{}, err
	}
	var note string
	if p.Note != nil {
		var err error
		if note, err = checkNodeGrantNote(*p.Note); err != nil {
			return NodeGrant{}, err
		}
	}
	gn, err := s.grantNodesPort()
	if err != nil {
		return NodeGrant{}, err
	}
	var out NodeGrant
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		// 改绑时锁序先订阅、后授权行（lockGrantTarget）：先不加锁读出授权，要换到别的那份就先锁住它，再锁授权行复核
		targetLocked := false
		if p.SubscriptionID != nil {
			g0, ok, err := s.repo.NodeGrantByID(ctx, id)
			if err != nil {
				return err
			}
			if err := checkAdminGrantPatchable(g0, ok, s.now()); err != nil {
				return err
			}
			if !grantBoundTo(g0, *p.SubscriptionID) {
				if err := s.checkAdminGrantBind(ctx, g0.UserID, p.SubscriptionID); err != nil {
					return err
				}
				targetLocked = true
			}
		}
		g, ok, err := s.repo.LockNodeGrant(ctx, id)
		if err != nil {
			return err
		}
		if err := checkAdminGrantPatchable(g, ok, s.now()); err != nil {
			return err
		}
		if p.SubscriptionID != nil {
			if !grantBoundTo(g, *p.SubscriptionID) {
				if !targetLocked {
					// 读的时候已绑在目标上、锁住时被改走了：已锁授权行，不能再回头锁订阅
					return errs.Newf(errs.Conflict, "这条授权刚被改过，刷新后再改")
				}
				if err := s.rebindNodeGrantLocked(ctx, g, *p.SubscriptionID, "node.grant_rebind"); err != nil {
					return err
				}
				g.SubscriptionID = p.SubscriptionID
			}
			// 只改放哪一份（含放到已在的那份）：到这里就完了
			if p.ExpiresAt == nil && !p.ClearExpiry && p.Note == nil {
				return s.nodeGrantOut(ctx, g, id, &out)
			}
		}
		before := nodeGrantAuditData(&g, "")
		fields := map[string]any{}
		switch {
		case p.ExpiresAt != nil:
			fields["expires_at"] = *p.ExpiresAt
			g.ExpiresAt = p.ExpiresAt
		case p.ClearExpiry:
			fields["expires_at"] = nil
			g.ExpiresAt = nil
		}
		if p.Note != nil {
			fields["note"] = note
			g.Note = note
		}
		if len(fields) == 0 {
			return grantInvalid("expires_at", "没有要改的内容")
		}
		if err := s.repo.UpdateNodeGrantFields(ctx, id, fields); err != nil {
			return nodeGrantDBErr(err)
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action:       "node.grant_update",
			ResourceType: "user",
			ResourceID:   &g.UserID,
			Data:         map[string]any{"before": before, "after": nodeGrantAuditData(&g, "")},
		}); err != nil {
			return err
		}
		gn.MarkUsersChanged(ctx)
		return s.nodeGrantOut(ctx, g, id, &out)
	})
	return out, err
}

// nodeGrantOut 读回这条授权的后台视图。
func (s *Service) nodeGrantOut(ctx context.Context, g model.NodeGrant, id uuid.UUID, out *NodeGrant) error {
	views, err := s.ListUserNodeGrants(ctx, g.UserID)
	if err != nil {
		return err
	}
	for _, v := range views {
		if v.ID == id {
			*out = v
		}
	}
	return nil
}

// RevokeNodeGrant 收回一条授权：立刻不再放行、订阅里也不再出现。已收回、已到期的回 Conflict。
func (s *Service) RevokeNodeGrant(ctx context.Context, id uuid.UUID) error {
	gn, err := s.grantNodesPort()
	if err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		g, ok, err := s.repo.LockNodeGrant(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		done, err := s.repo.RevokeNodeGrant(ctx, id, s.now())
		if err != nil {
			return err
		}
		if !done {
			return errs.Newf(errs.Conflict, "这条授权已经收回或已到期")
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action:       "node.grant_revoke",
			ResourceType: "user",
			ResourceID:   &g.UserID,
			Data:         nodeGrantAuditData(&g, ""),
		}); err != nil {
			return err
		}
		gn.MarkUsersChanged(ctx)
		return nil
	})
}

// ExpireNodeGrants 把到期的有效授权翻成 expired；翻了就推进名单纪元（周期任务每分钟调一次）。返回翻了多少条。
func (s *Service) ExpireNodeGrants(ctx context.Context) (int64, error) {
	gn, err := s.grantNodesPort()
	if err != nil {
		return 0, err
	}
	n, err := s.repo.ExpireDueNodeGrants(ctx, s.now())
	if err != nil || n == 0 {
		return n, err
	}
	return n, gn.BumpUsersEpoch(ctx)
}

// ActiveGrantNodeIDs 是绑在这一份订阅上、此刻有效的授权的节点 id（node 拼订阅线路用）。永不为 nil。
func (s *Service) ActiveGrantNodeIDs(ctx context.Context, subscriptionID uuid.UUID, now time.Time) ([]uuid.UUID, error) {
	return s.repo.ActiveGrantNodeIDs(ctx, subscriptionID, now)
}

// ActiveGrantsByNodes 是这些节点此刻有效、已绑订阅的授权：节点 id → 订阅 id（按订阅 id 升序；node 拼名单用）。
// 不限额的授权按套餐流量判，管理员不看套餐流量，所以读一次管理员名单（名单重建时才调，不在拉取路径上）。
func (s *Service) ActiveGrantsByNodes(ctx context.Context, nodeIDs []uuid.UUID, now time.Time) (map[uuid.UUID][]uuid.UUID, error) {
	if len(nodeIDs) == 0 {
		return map[uuid.UUID][]uuid.UUID{}, nil
	}
	admins, err := s.adminIDs(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.repo.ActiveGrantsByNodes(ctx, nodeIDs, now, admins)
	return out, subErr(err)
}

func nodeGrantAuditData(g *model.NodeGrant, nodeName string) map[string]any {
	d := map[string]any{"grant_id": g.ID.String(), "node_id": g.NodeID.String(), "user_id": g.UserID.String(), "note": g.Note}
	if nodeName != "" {
		d["node_name"] = nodeName
	}
	if g.ExpiresAt != nil {
		d["expires_at"] = g.ExpiresAt.UTC().Format(time.RFC3339)
	} else {
		d["expires_at"] = nil
	}
	return d
}

func nodeGrantDBErr(err error) error {
	switch {
	case errors.Is(err, repo.ErrNodeGrantExists):
		return errs.Newf(errs.Conflict, "这个用户已经有这个节点的有效授权")
	case errors.Is(err, repo.ErrNodeGrantCheck):
		return errs.Newf(errs.ValidationFailed, "授权数据不合法")
	}
	return err
}
