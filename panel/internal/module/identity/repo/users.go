package repo

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/aegispanel/aegis/internal/module/identity/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

// UserListQuery 是后台用户列表的筛选；零值不筛。
type UserListQuery struct {
	Pattern string     // 非空时：email::text ILIKE Pattern ESCAPE '\' OR coalesce(display_name,'') ILIKE Pattern ESCAPE '\'
	ExactID *uuid.UUID // 非空时与 Pattern 的条件 OR 在一起：OR u.id = ExactID
	// TokenOwnerID 是搜索词作为订阅令牌认出的主人，与 Pattern 的条件 OR 在一起
	TokenOwnerID *uuid.UUID
	Statuses     []string    // 非空时 u.status IN ?
	GroupID      *uuid.UUID  // 非空时 u.user_group_id = ?
	NoGroup      bool        // true 时 u.user_group_id IS NULL
	SubFilter    bool        // true 时按订阅条件圈人（见 applySubIDs）
	SubIDs       []uuid.UUID // subscription 按订阅条件给出的用户 id
	SubExclude   bool        // true 时排除 SubIDs，false 时只保留 SubIDs
	Identity     IdentityCond
	// Sets 是别的模块按各自条件圈出的用户 id 集合（余额、领过试用…），每个都要满足
	Sets []IDSet
	// SortKey 是 ListUsers 的排序键（SortCreated 缺省、SortLastLogin）；别的键由 service 取到别模块的数据后自己排
	SortKey  string
	SortDesc bool
}

// IDSet 是一组用户 id 与它的语义：Exclude 为 false 时只保留这些人，为 true 时排除这些人。
type IDSet struct {
	IDs     []uuid.UUID
	Exclude bool
}

// 列表能直接在 SQL 里排的键。
const (
	SortCreated   = "created"
	SortLastLogin = "last_login"
)

// UserListRow 是列表的一行：users 的列加组名（左连 user_groups）。
type UserListRow struct {
	model.User
	GroupName *string `gorm:"column:group_name"`
}

// UserRef 是一个用户的 id 与邮箱。
type UserRef struct {
	ID    uuid.UUID `gorm:"column:id"`
	Email string    `gorm:"column:email"`
}

// LikePattern 导出给 service：生成 ILIKE 包含模式。
func LikePattern(q string) string { return db.ContainsPattern(q) }

// UserByID 按主键查用户。
func (r *Repo) UserByID(ctx context.Context, id uuid.UUID) (model.User, bool, error) {
	var u model.User
	err := r.d.Conn(ctx).Where("id = ?", id).Take(&u).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.User{}, false, nil
		}
		return model.User{}, false, err
	}
	return u, true, nil
}

// UserStatusShared 读用户状态并加共享行锁（FOR SHARE）：在调用方事务里持有到提交，与注销的 FOR NO KEY UPDATE 互斥。
// 用户不存在返回 false。
func (r *Repo) UserStatusShared(ctx context.Context, id uuid.UUID) (string, bool, error) {
	var rows []struct{ Status string }
	err := r.d.Conn(ctx).Raw("SELECT status FROM users WHERE id = ? FOR SHARE", id).Scan(&rows).Error
	if err != nil {
		return "", false, err
	}
	if len(rows) == 0 {
		return "", false, nil
	}
	return rows[0].Status, true, nil
}

// UsersByIDs 批量按 id 查用户。
func (r *Repo) UsersByIDs(ctx context.Context, ids []uuid.UUID) ([]model.User, error) {
	if len(ids) == 0 {
		return []model.User{}, nil
	}
	var users []model.User
	err := r.d.Conn(ctx).Where("id = ANY(CAST(? AS uuid[]))", uuidArray(ids)).Find(&users).Error
	if err != nil {
		return nil, err
	}
	if users == nil {
		return []model.User{}, nil
	}
	return users, nil
}

// UserByEmail 按邮箱查用户（citext，不分大小写）。
func (r *Repo) UserByEmail(ctx context.Context, email string) (model.User, bool, error) {
	var u model.User
	err := r.d.Conn(ctx).Where("email = ?", email).Take(&u).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.User{}, false, nil
		}
		return model.User{}, false, err
	}
	return u, true, nil
}

// LockUser 锁定用户行（FOR NO KEY UPDATE）。
func (r *Repo) LockUser(ctx context.Context, id uuid.UUID) (model.User, bool, error) {
	var u model.User
	err := r.d.Conn(ctx).Raw(
		"SELECT * FROM users WHERE id = ? FOR NO KEY UPDATE", id,
	).Scan(&u).Error
	if err != nil {
		return model.User{}, false, err
	}
	if u.ID == uuid.Nil {
		return model.User{}, false, nil
	}
	return u, true, nil
}

// InsertUser 插入用户；id、created_at 由库生成并回填。邮箱撞号回 ErrDuplicate，调用方都翻成业务结果，SQL 日志不记 Error。
func (r *Repo) InsertUser(ctx context.Context, u *model.User) error {
	return mapErr(r.d.Conn(db.ExpectConstraint(ctx, "users_email_key")).Create(u).Error)
}

// SetUserStatus 更新用户状态。
func (r *Repo) SetUserStatus(ctx context.Context, id uuid.UUID, status string) error {
	return r.d.Conn(ctx).Exec(
		"UPDATE users SET status = ?, updated_at = now() WHERE id = ?", status, id,
	).Error
}

// SetUserGroup 设置用户所属组。
func (r *Repo) SetUserGroup(ctx context.Context, id uuid.UUID, groupID *uuid.UUID) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		"UPDATE users SET user_group_id = ?, updated_at = now() WHERE id = ?", groupID, id,
	)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// TouchLastLogin 更新最近登录时间（不改 updated_at）。
func (r *Repo) TouchLastLogin(ctx context.Context, id uuid.UUID) error {
	return r.d.Conn(ctx).Exec(
		"UPDATE users SET last_login_at = now() WHERE id = ?", id,
	).Error
}

// AcceptTerms 记下同意协议的时间；已有的不覆盖（不改 updated_at）。
func (r *Repo) AcceptTerms(ctx context.Context, id uuid.UUID) error {
	return mapErr(r.d.Conn(ctx).Exec(
		"UPDATE users SET terms_accepted_at = now() WHERE id = ? AND terms_accepted_at IS NULL", id,
	).Error)
}

// Emails 批量查用户邮箱文本。
func (r *Repo) Emails(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	if len(ids) == 0 {
		return map[uuid.UUID]string{}, nil
	}
	var rows []UserRef
	err := r.d.Conn(ctx).Raw(
		"SELECT id, email::text AS email FROM users WHERE id = ANY(CAST(? AS uuid[]))", uuidArray(ids),
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]string, len(rows))
	for _, row := range rows {
		out[row.ID] = row.Email
	}
	return out, nil
}

// RegisteredAt 批量取用户的注册时间（一条 SQL）；不存在的 id 不在结果里。
func (r *Repo) RegisteredAt(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]time.Time, error) {
	if len(ids) == 0 {
		return map[uuid.UUID]time.Time{}, nil
	}
	var rows []struct {
		ID        uuid.UUID `gorm:"column:id"`
		CreatedAt time.Time `gorm:"column:created_at"`
	}
	err := r.d.Conn(ctx).Raw(
		"SELECT id, created_at FROM users WHERE id = ANY(CAST(? AS uuid[]))", uuidArray(ids),
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]time.Time, len(rows))
	for _, row := range rows {
		out[row.ID] = row.CreatedAt
	}
	return out, nil
}

// IDsByEmailLike 按邮箱模糊匹配查 id 列表。
func (r *Repo) IDsByEmailLike(ctx context.Context, q string, limit int) ([]uuid.UUID, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, nil
	}
	var rows []UserRef
	err := r.d.Conn(ctx).Raw(
		"SELECT id FROM users WHERE email::text ILIKE ? ESCAPE '\\' ORDER BY id LIMIT ?",
		db.ContainsPattern(q), limit,
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids, nil
}

// CountUsers 统计列表命中数。
func (r *Repo) CountUsers(ctx context.Context, q UserListQuery) (int64, error) {
	var n int64
	err := applyUserListWhere(r.d.Conn(ctx).Table("users u"), q).Count(&n).Error
	return n, err
}

// ListUsers 分页列出用户及组名。
func (r *Repo) ListUsers(ctx context.Context, q UserListQuery, limit, offset int) ([]UserListRow, error) {
	var rows []UserListRow
	err := applyUserListWhere(r.d.Conn(ctx).Table("users u"), q).
		Select("u.*, g.name AS group_name").
		Joins("LEFT JOIN user_groups g ON g.id = u.user_group_id").
		Order(listOrderBy(q.SortKey, q.SortDesc)).
		Limit(limit).Offset(offset).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if rows == nil {
		return []UserListRow{}, nil
	}
	return rows, nil
}

// MatchingIDs 按创建时间倒序取命中的用户 id，最多 limit 个（多取一个就能知道有没有超）。
func (r *Repo) MatchingIDs(ctx context.Context, q UserListQuery, limit int) ([]uuid.UUID, error) {
	ids := []uuid.UUID{}
	err := applyUserListWhere(r.d.Conn(ctx).Table("users u"), q).
		Order("u.created_at DESC, u.id DESC").Limit(limit).Pluck("u.id", &ids).Error
	return ids, err
}

// listOrderBy 只由白名单拼排序；每个键都以创建时间、id 兜底，翻页稳定。没有最近登录的排最后，不论升降。
func listOrderBy(key string, desc bool) string {
	if key == "" {
		return "u.created_at DESC, u.id DESC"
	}
	dir := "ASC"
	if desc {
		dir = "DESC"
	}
	if key == SortLastLogin {
		return "u.last_login_at " + dir + " NULLS LAST, u.created_at DESC, u.id DESC"
	}
	return "u.created_at " + dir + ", u.id " + dir
}

// Referrer 查被邀请人的上级（读生效视图：后台改过邀请人的以最新一条为准）。
func (r *Repo) Referrer(ctx context.Context, refereeID uuid.UUID) (UserRef, bool, error) {
	var ref UserRef
	err := r.d.Conn(ctx).Raw(
		"SELECT u.id, u.email::text AS email FROM effective_referrals r JOIN users u ON u.id = r.referrer_user_id WHERE r.referee_user_id = ?",
		refereeID,
	).Scan(&ref).Error
	if err != nil {
		return UserRef{}, false, err
	}
	if ref.ID == uuid.Nil {
		return UserRef{}, false, nil
	}
	return ref, true, nil
}

// ReferrerEmails 批量取一批用户的邀请人邮箱（读生效视图，后台改过邀请人的以最新一条为准）；没有邀请人的用户不在结果里。
func (r *Repo) ReferrerEmails(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := make(map[uuid.UUID]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []struct {
		RefereeUserID uuid.UUID `gorm:"column:referee_user_id"`
		Email         string    `gorm:"column:email"`
	}
	err := r.d.Conn(ctx).Raw(
		"SELECT r.referee_user_id, u.email::text AS email FROM effective_referrals r JOIN users u ON u.id = r.referrer_user_id WHERE r.referee_user_id = ANY(CAST(? AS uuid[]))",
		uuidArray(ids),
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.RefereeUserID] = row.Email
	}
	return out, nil
}

// ReferralCount 统计某人邀请的人数（读生效视图：后台改过邀请人的以最新一条为准）。
func (r *Repo) ReferralCount(ctx context.Context, referrerID uuid.UUID) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw(
		"SELECT count(*) FROM effective_referrals WHERE referrer_user_id = ?", referrerID,
	).Scan(&n).Error
	return n, err
}

func applyUserListWhere(tx *gorm.DB, q UserListQuery) *gorm.DB {
	if q.Pattern != "" {
		pat := q.Pattern
		cond := "(u.email::text ILIKE ? ESCAPE '\\' OR coalesce(u.display_name, '') ILIKE ? ESCAPE '\\')"
		args := []any{pat, pat}
		for _, id := range []*uuid.UUID{q.ExactID, q.TokenOwnerID} {
			if id != nil {
				cond = "(" + cond + " OR u.id = ?)"
				args = append(args, *id)
			}
		}
		tx = tx.Where(cond, args...)
	} else if q.ExactID != nil {
		tx = tx.Where("u.id = ?", *q.ExactID)
	}
	if len(q.Statuses) > 0 {
		tx = tx.Where("u.status IN ?", q.Statuses)
	}
	if q.GroupID != nil {
		tx = tx.Where("u.user_group_id = ?", *q.GroupID)
	}
	if q.NoGroup {
		tx = tx.Where("u.user_group_id IS NULL")
	}
	tx = applyIdentityWhere(tx, q.Identity)
	for _, s := range q.Sets {
		tx = applySubIDs(tx, true, s.IDs, s.Exclude)
	}
	return applySubIDs(tx, q.SubFilter, q.SubIDs, q.SubExclude)
}

// TotalReferrals 统计全站邀请关系总数（读生效视图：后台改过邀请人的以最新一条为准）。
func (r *Repo) TotalReferrals(ctx context.Context) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw("SELECT count(*) FROM effective_referrals").Scan(&n).Error
	return n, err
}

// EmailsByAffix 列邮箱以 prefix 开头、以 suffix 结尾的账号邮箱（LIKE 通配符在这里转义），最多 limit 条。
func (r *Repo) EmailsByAffix(ctx context.Context, prefix, suffix string, limit int) ([]string, error) {
	out := []string{}
	pattern := db.EscapeLike(prefix) + "%" + db.EscapeLike(suffix)
	err := r.d.Conn(ctx).Raw(`SELECT email::text FROM users WHERE email LIKE ? ESCAPE '\' LIMIT ?`, pattern, limit).Scan(&out).Error
	return out, mapErr(err)
}
