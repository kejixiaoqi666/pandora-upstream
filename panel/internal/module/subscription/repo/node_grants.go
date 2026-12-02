package repo

// 独立节点授权（node_grants 表，2026-11-12 由 node 迁来）的数据访问层：某个节点单独授权给某个用户。
// 节点的展示名不在这里 JOIN（nodes 属 node 模块），由 service 经 GrantNodes 端口批量取。

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

var (
	// ErrNodeGrantExists 表示这个用户已经有这个节点的有效授权（node_grants_active_uidx）。
	ErrNodeGrantExists = errors.New("subscription: 该用户已有这个节点的有效授权")
	// ErrNodeGrantCheck 表示授权数据不满足库 CHECK 约束。
	ErrNodeGrantCheck = errors.New("subscription: 授权数据不满足库约束")
)

var nodeGrantErrs = db.ConstraintErrors{
	ByCode: map[string]error{db.CodeUnique: ErrNodeGrantExists, db.CodeCheck: ErrNodeGrantCheck},
}

// InsertNodeGrant 新增一条有效授权，返回写后的行。同一（节点, 用户）已有有效授权返回 ErrNodeGrantExists。
func (r *Repo) InsertNodeGrant(ctx context.Context, g *model.NodeGrant) error {
	if err := r.d.Conn(ctx).Create(g).Error; err != nil {
		return nodeGrantErrs.Map(err)
	}
	return nil
}

// NodeGrantByID 按 id 取一条授权，不加锁（改绑先读出用户与当前绑定，锁完目标订阅再 LockNodeGrant 复核）；没有返回 false。
func (r *Repo) NodeGrantByID(ctx context.Context, id uuid.UUID) (model.NodeGrant, bool, error) {
	return r.nodeGrantByID(ctx, "SELECT * FROM node_grants WHERE id = ?", id)
}

// LockNodeGrant 按 id 取一条授权并加行锁（改与收回用）；没有返回 false。
func (r *Repo) LockNodeGrant(ctx context.Context, id uuid.UUID) (model.NodeGrant, bool, error) {
	return r.nodeGrantByID(ctx, "SELECT * FROM node_grants WHERE id = ? FOR UPDATE", id)
}

func (r *Repo) nodeGrantByID(ctx context.Context, query string, id uuid.UUID) (model.NodeGrant, bool, error) {
	var out []model.NodeGrant
	err := r.d.Conn(ctx).Raw(query, id).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return model.NodeGrant{}, false, err
	}
	return out[0], true, nil
}

// UpdateNodeGrantFields 改授权的到期时间与备注（只改传进来的列）。
func (r *Repo) UpdateNodeGrantFields(ctx context.Context, id uuid.UUID, fields map[string]any) error {
	fields["updated_at"] = time.Now()
	return nodeGrantErrs.Map(r.d.Conn(ctx).Model(&model.NodeGrant{}).Where("id = ?", id).Updates(fields).Error)
}

// RevokeNodeGrant 把一条有效授权收回；返回是否真收回了一行（已收回或已到期的不动）。
func (r *Repo) RevokeNodeGrant(ctx context.Context, id uuid.UUID, now time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		"UPDATE node_grants SET status = 'revoked', revoked_at = ?, updated_at = ? WHERE id = ? AND status = 'active'", now, now, id)
	return res.RowsAffected == 1, res.Error
}

// NodeGrantsByUser 列出一个用户的全部授权（含收回、到期的），新的在前。永不为 nil。
func (r *Repo) NodeGrantsByUser(ctx context.Context, userID uuid.UUID) ([]model.NodeGrant, error) {
	return r.listNodeGrants(ctx, "user_id = ?", userID)
}

// NodeGrantsByNode 列出一个节点的全部授权，新的在前。永不为 nil。
func (r *Repo) NodeGrantsByNode(ctx context.Context, nodeID uuid.UUID) ([]model.NodeGrant, error) {
	return r.listNodeGrants(ctx, "node_id = ?", nodeID)
}

func (r *Repo) listNodeGrants(ctx context.Context, cond string, arg any) ([]model.NodeGrant, error) {
	var out []model.NodeGrant
	err := r.d.Conn(ctx).Raw(`
		SELECT * FROM node_grants
		 WHERE `+cond+`
		 ORDER BY created_at DESC, id DESC LIMIT 500`, arg).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []model.NodeGrant{}
	}
	return out, nil
}

// ActiveGrantNodeIDs 是绑在这一份订阅上、当前有效（未收回、未到期）授权的节点 id，带限额且本期用满的不算（00183：用完只停这个节点，
// 订阅线路里也先不列，清零后回来）。拉取拼线路用；能不能真连由名单定（ActiveGrantsByNodes）。永不为 nil。
func (r *Repo) ActiveGrantNodeIDs(ctx context.Context, subscriptionID uuid.UUID, now time.Time) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := r.d.Conn(ctx).Raw(`
		SELECT g.node_id FROM node_grants g
		 WHERE g.subscription_id = ? AND g.status = 'active' AND (g.expires_at IS NULL OR g.expires_at > ?) AND `+grantTrafficLeft+`
		 ORDER BY g.node_id`, subscriptionID, now).Scan(&ids).Error
	if err != nil {
		return nil, err
	}
	if ids == nil {
		ids = []uuid.UUID{}
	}
	return ids, nil
}

// UnbindNodeGrants 把绑在这一份订阅上的有效授权全部解绑（subscription_id 置空，授权本身不收回），返回解绑了几条。
// 终止订阅时用：没绑的授权不进名单、不进线路。
func (r *Repo) UnbindNodeGrants(ctx context.Context, subscriptionID uuid.UUID, now time.Time) (int64, error) {
	res := r.d.Conn(ctx).Exec(
		"UPDATE node_grants SET subscription_id = NULL, updated_at = ? WHERE subscription_id = ? AND status = 'active'", now, subscriptionID)
	return res.RowsAffected, nodeGrantErrs.Map(res.Error)
}

// ActiveGrantsByNodes 是这些节点当前有效、已绑订阅、此刻能用（grantServesCond：带限额的看自己的流量，不限额的看套餐流量）的授权：
// 节点 id → 订阅 id（按订阅 id 升序）。名单用：订阅因带限额的授权以 grant_only 进了名单时，同一份上不限额的授权不能跟着放行。
// adminIDs 同 ServingSubscriptions（管理员不看套餐流量）。
func (r *Repo) ActiveGrantsByNodes(ctx context.Context, nodeIDs []uuid.UUID, now time.Time, adminIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	out := map[uuid.UUID][]uuid.UUID{}
	if len(nodeIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		NodeID         uuid.UUID
		SubscriptionID uuid.UUID
	}
	serves, servesArgs := grantServesCond(now, adminIDs)
	err := r.d.Conn(ctx).Raw(`
		SELECT g.node_id, g.subscription_id FROM node_grants g
		  JOIN subscriptions s ON s.id = g.subscription_id
		 WHERE g.node_id IN ? AND g.status = 'active' AND (g.expires_at IS NULL OR g.expires_at > ?) AND `+serves+`
		 ORDER BY g.node_id, g.subscription_id`, append([]any{nodeIDs, now}, servesArgs...)...).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.NodeID] = append(out[row.NodeID], row.SubscriptionID)
	}
	return out, nil
}

// SetNodeGrantSubscription 把一条有效授权改绑到另一份订阅（调用方已锁授权行、校验过订阅）。
func (r *Repo) SetNodeGrantSubscription(ctx context.Context, id, subscriptionID uuid.UUID, now time.Time) error {
	return nodeGrantErrs.Map(r.d.Conn(ctx).Exec(
		"UPDATE node_grants SET subscription_id = ?, updated_at = ? WHERE id = ? AND status = 'active'", subscriptionID, now, id).Error)
}

// ExpireDueNodeGrants 把到期的有效授权翻成 expired，返回翻了多少条（周期任务用，翻了就要推进名单纪元）。
func (r *Repo) ExpireDueNodeGrants(ctx context.Context, now time.Time) (int64, error) {
	res := r.d.Conn(ctx).Exec(
		"UPDATE node_grants SET status = 'expired', updated_at = ? WHERE status = 'active' AND expires_at IS NOT NULL AND expires_at <= ?", now, now)
	return res.RowsAffected, res.Error
}

// ActiveNodeGrantFor 取某用户在某节点上的有效（未收回；是否到期由调用方看 expires_at）授权，lock 为真时加行锁。没有返回 false。
// 加锁的调用方必须已锁住要绑的那份订阅（锁序先订阅、后授权行，见 service 的 lockGrantTarget）。
func (r *Repo) ActiveNodeGrantFor(ctx context.Context, nodeID, userID uuid.UUID, lock bool) (model.NodeGrant, bool, error) {
	q := `SELECT * FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`
	if lock {
		q += ` FOR UPDATE`
	}
	var out []model.NodeGrant
	err := r.d.Conn(ctx).Raw(q, nodeID, userID).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return model.NodeGrant{}, false, err
	}
	return out[0], true, nil
}

// ExpireNodeGrantByID 把一条有效授权翻成 expired（购买时遇到已过期、周期任务还没翻的旧授权先收口）。
func (r *Repo) ExpireNodeGrantByID(ctx context.Context, id uuid.UUID, now time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec("UPDATE node_grants SET status = 'expired', updated_at = ? WHERE id = ? AND status = 'active'", now, id)
	return res.RowsAffected == 1, res.Error
}

// NodeGrantsActiveOnNode 是这个节点上还没收回的授权（status = active，含到期未翻状态的），按 id 升序，不加锁。
// 删节点时用：先按它算退款，记完账再一并收回、核对收回的就是算过的这些。永不为 nil。
func (r *Repo) NodeGrantsActiveOnNode(ctx context.Context, nodeID uuid.UUID) ([]model.NodeGrant, error) {
	var out []model.NodeGrant
	if err := r.d.Conn(ctx).Raw(`SELECT * FROM node_grants WHERE node_id = ? AND status = 'active' ORDER BY id`, nodeID).Scan(&out).Error; err != nil {
		return nil, err
	}
	if out == nil {
		out = []model.NodeGrant{}
	}
	return out, nil
}

// RevokeNodeGrantsOnNode 把这个节点上还没收回的授权全部收回，返回收回了的行。
func (r *Repo) RevokeNodeGrantsOnNode(ctx context.Context, nodeID uuid.UUID, now time.Time) ([]model.NodeGrant, error) {
	var out []model.NodeGrant
	err := r.d.Conn(ctx).Raw(`
		UPDATE node_grants SET status = 'revoked', revoked_at = ?, updated_at = ?
		 WHERE node_id = ? AND status = 'active'
		RETURNING *`, now, now, nodeID).Scan(&out).Error
	return out, err
}

// NodeGrantPriorEnds 是每个用户在这个节点上已结束的授权最晚的结束时刻（收回的取收回时刻，到期的取到期时刻）：
// 之后的购买单才属于他现在这条有效授权（ApplyNodePurchase 只在没有未到期的有效授权时新开一条）。走 node_grants_node_idx。
func (r *Repo) NodeGrantPriorEnds(ctx context.Context, nodeID uuid.UUID) (map[uuid.UUID]time.Time, error) {
	var rows []struct {
		UserID uuid.UUID
		Ended  time.Time
	}
	err := r.d.Conn(ctx).Raw(`
		SELECT user_id, max(coalesce(revoked_at, expires_at, updated_at)) AS ended
		  FROM node_grants WHERE node_id = ? AND status <> 'active'
		 GROUP BY user_id`, nodeID).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]time.Time, len(rows))
	for _, row := range rows {
		out[row.UserID] = row.Ended
	}
	return out, nil
}
