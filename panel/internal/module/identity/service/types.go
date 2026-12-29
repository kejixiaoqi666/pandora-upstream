package service

import (
	"github.com/aegispanel/aegis/internal/module/subscription/contract"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// 本文件是 service 对外方法用到的输入、输出类型（handler 与别的模块只看这些，不看 model）。

// 用户状态（与迁移的 CHECK 一致）。
const (
	StatusActive    = "active"
	StatusSuspended = "suspended"
	StatusBanned    = "banned"
	// StatusDeleted 已注销并匿名化：不能登录、不能找回；订单、账本、佣金、审计保留
	StatusDeleted = "deleted"
)

// liveStatuses 是没注销的三种状态：后台用户列表与批量运营不选状态时都按它，两边人数一致。
func liveStatuses() []string { return []string{StatusActive, StatusSuspended, StatusBanned} }

// 验证码用途（与迁移的 CHECK 一致）。
const (
	PurposeEmailVerify   = "email_verify"
	PurposePasswordReset = "password_reset"
)

// RegistrationPending 是注册会话待验证的状态（消费后由 repo 的 SQL 改成 consumed）。
const RegistrationPending = "pending"

// 审计动作名与资源类型。
const (
	ActionRegistered             = "user.registered"
	ActionCreated                = "user.created"
	ActionPasswordChanged        = "user.password_changed"
	ActionInviteCodeCreated      = "invite.code_created"
	ActionPasswordResetRequest   = "user.password_reset_requested"
	ActionPasswordReset          = "user.password_reset"
	ActionPasswordResetByAdmin   = "user.password_reset_by_admin"
	ActionStatusChange           = "user.status_change"
	ActionGroupChanged           = "user.group_changed"
	ActionUserGroupSaved         = "user_group.saved"
	ActionUserGroupDeleted       = "user_group.deleted"
	ActionUserGroupStatusChanged = "user_group.status_changed"
	ActionEmailChanged           = "user.email_changed"
	ActionNoteChanged            = "user.note_changed"
	ActionDeleted                = "user.deleted"
	ActionPurged                 = "user.purged"
	ActionReregistered           = "user.reregistered_after_purge"
	ActionBulkBanned             = "user.bulk_banned"

	ResourceUser      = "user"
	ResourceUserGroup = "user_group"
)

// 用户组状态（user_groups.status）。
const (
	GroupActive   = "active"
	GroupDisabled = "disabled"
)

// 验证码邮件模板（notify 模块种的模板码）。
const (
	TemplateEmailVerify   = "auth.email_verify"
	TemplatePasswordReset = "auth.password_reset"
)

// 流程参数。有效期同时决定库里的 expires_at 与邮件里写的分钟数。
const (
	registrationTTL          = 10 * time.Minute
	passwordResetTTL         = 10 * time.Minute
	passwordResetMaxAttempts = 5
	registrationMaxAttempts  = 5
	registrationTokenBytes   = 32
	verificationCodeDigits   = 6
	inviteesLimit            = 100
	directoryMaxLimit        = 1000
)

// Profile 是用户端与后台 /me 要的账户资料。
type Profile struct {
	ID          uuid.UUID
	Email       string
	DisplayName *string
	Status      string
	CreatedAt   time.Time
	// 同意《安全使用协议》的时间；nil = 还没同意，用户端先显示协议页
	TermsAcceptedAt *time.Time
}

// RegistrationStart 是注册第 1 步的结果。账号存不存在，除 DevCode 外完全一样（DevCode 只在非生产环境出现）。
type RegistrationStart struct {
	Token                string
	ExpiresAt            time.Time
	VerificationRequired bool
	DevCode              string
}

// PasswordResetStart 是找回密码第 1 步的结果；DevCode 只在非生产环境且确实发了码时非空。
type PasswordResetStart struct {
	ExpiresAt time.Time
	DevCode   string
}

// Invite 是用户自己的邀请码概况。
type Invite struct {
	Code      string
	Invited   int
	MaxUses   *int
	CreatedAt time.Time
}

// Invitee 是我邀请来的一个人；Email 已打码。
type Invitee struct {
	Email    string
	BoundAt  time.Time
	RiskFlag string
}

// UserFilter 是后台用户列表的筛选；零值不筛。
type UserFilter struct {
	// Query 按邮箱、显示名片段（不分大小写）或用户 id 精确匹配
	Query string
	// Statuses 等值匹配任一
	Statuses []string
	// GroupID 为 nil 不筛；NoGroup 为 true 时只要未分组的
	GroupID *uuid.UUID
	NoGroup bool
	// SubState 是 active / expired / none；空不筛
	SubState string

	// 下面是只靠 identity 自己的表判的条件（repo.IdentityCond），nil / 零值不筛；时间区间是 [From, To)
	// EmailVerified true 已验证邮箱，false 未验证
	EmailVerified *bool
	// EmailDomain 是邮箱 @ 后面的域名（不分大小写）
	EmailDomain string
	// CreatedFrom / CreatedTo 是注册时间区间
	CreatedFrom, CreatedTo *time.Time
	// LastLoginFrom / LastLoginTo 是最近登录时间区间
	LastLoginFrom, LastLoginTo *time.Time
	// NeverLoggedIn true 从没登录过，false 登录过
	NeverLoggedIn *bool
	// HasReferrer 有无邀请人；Referrer 是邀请人邮箱片段或用户 id
	HasReferrer *bool
	Referrer    string
	// InviteesMin 大于 0 时：名下邀请人数不少于它
	InviteesMin int
	// HasNote 有无后台备注；Note 是备注包含的片段
	HasNote *bool
	Note    string

	// 下面是订阅与余额条件，数据在别的模块，经端口圈出用户 id 再交给 repo
	// PlanID 是当前订阅的套餐
	PlanID *uuid.UUID
	// ExpireFrom / ExpireTo 是当前订阅的到期时间区间 [From, To)
	ExpireFrom, ExpireTo *time.Time
	// Trial true 领过注册试用，false 没领过
	Trial *bool
	// BalanceMin / BalanceMax 是可用余额的闭区间（元），哪端为 nil 就不限那端
	BalanceMin, BalanceMax *decimal.Decimal
	// TrafficUsedMin / TrafficUsedMax 是当前订阅主流量配额行已用字节的闭区间；TrafficPctMin 是已用占总量（上限加送的量）的百分比下限（1–1000）
	TrafficUsedMin, TrafficUsedMax *int64
	TrafficPctMin                  *int
	// PaidMin / PaidMax 是累计付款（已付、已履约订单的实付合计，元）的闭区间，没有订单按 0
	PaidMin, PaidMax *decimal.Decimal
}

// 用户列表的排序键。注册时间、最近登录在 SQL 里排；其余三项的值在别的模块或要聚合，取到后在服务层排。
const (
	SortCreated   = "created"
	SortLastLogin = "last_login"
	SortExpire    = "expire"
	SortBalance   = "balance"
	SortInvitees  = "invitees"
	SortTraffic   = "traffic"
	SortPaid      = "paid"
	// SortOnline 是名下生效订阅（不含分销）的在线设备数之和，找共享账号用
	SortOnline = "online"
)

// UserSort 是用户列表的排序：Key 空按注册时间；Desc 为 true 从大到小（注册时间即新的在前）。
type UserSort struct {
	Key  string
	Desc bool
}

// UserListItem 是后台用户列表的一行：UserRow 加上列表才要的邀请关系与后台备注。
type UserListItem struct {
	UserRow
	// Referrer 是邀请人，没有为 nil
	Referrer *UserRef
	// InviteeCount 是名下邀请的人数
	InviteeCount int64
	// AdminNote 是后台备注原文，没有为 nil
	AdminNote *string
}

// UserRow 是后台用户列表的一行（只含 identity 自己的字段）。
type UserRow struct {
	ID          uuid.UUID
	Email       string
	DisplayName *string
	Status      string
	GroupID     *uuid.UUID
	GroupName   string
	CreatedAt   time.Time
	LastLoginAt *time.Time

	// 下面经端口由别的模块补（admin_views.go）
	// SubscriptionCount 是名下订阅份数（不分状态）
	SubscriptionCount int
	// ActivePlan 是当前订阅生效时的套餐名，否则 nil
	ActivePlan *string
	// Balance 是可用余额
	Balance decimal.Decimal
	// Current 是当前订阅，没有订阅为 nil
	Current *contract.AdminSub
}

// UserRef 是一个用户的 id 与邮箱。
type UserRef struct {
	ID    uuid.UUID
	Email string
}

// UserDetail 是后台用户详情里 identity 负责的部分。
type UserDetail struct {
	UserRow
	EmailVerified bool
	// IsAdmin 是否在管理员名单里（后台不分角色，只有是或不是）
	IsAdmin bool
	// TwoFactor 是否开着两步验证（后台据此给「替他关闭」）
	TwoFactor     bool
	Referrer      *UserRef
	ReferralCount int64
	AdminNote     *string
	DeletedAt     *time.Time
	// PurgedBefore 是这个邮箱此前被彻底删除的记录（再次注册时标出），永不为 nil
	PurgedBefore []PurgedBefore

	// 下面经端口由别的模块补（admin_views.go）
	// Subscriptions 按创建时间倒序；永不为 nil
	Subscriptions []contract.AdminSub
	// RecentOrders 是最近 20 单；永不为 nil
	RecentOrders []AdminOrderRow
	// PaidTotal 是实付合计（与 OpsOrders.UserOrderStats 同口径）
	PaidTotal  decimal.Decimal
	OrderCount int64
	Telegram   *TelegramRef
}

// Group 是后台用户组列表的一行。
type Group struct {
	ID          uuid.UUID
	Code        string
	Name        string
	Description string
	Users       int64
	// Status：GroupActive / GroupDisabled
	Status string
	// 下面经 OpsGroupUsage 补：引用该组的套餐、券数，与把它列入限定名单的权限组（永不为 nil）
	Plans          int64
	Coupons        int64
	ExclusivePools []PoolRef
}

// BulkBanResult 是按筛选批量封禁的结果；Skipped 的键是跳过原因：self、admin、already_banned、deleted。
type BulkBanResult struct {
	Banned  int
	Skipped map[string]int
}

// 批量封禁的跳过原因。
const (
	BanSkipSelf          = "self"
	BanSkipAdmin         = "admin"
	BanSkipAlreadyBanned = "already_banned"
	BanSkipDeleted       = "deleted"
)

// BulkBanMax 是一次批量封禁的人数上限。
const BulkBanMax = 500

// errAccountDeleted 是对已注销账号做后台操作时的错误。
func errAccountDeleted() error { return errs.Newf(errs.Conflict, "账号已注销") }

// deletedEmailDomain 是占位邮箱的域名（.invalid 是保留顶级域，不可投递）。
const deletedEmailDomain = "deleted.invalid"

// DeletedEmail 是注销后写进 users.email 的占位值：不可投递（.invalid 保留域名）、不可登录，也挡住原邮箱找回。
func DeletedEmail(id uuid.UUID) string {
	return "deleted-" + strings.ReplaceAll(id.String(), "-", "") + "@" + deletedEmailDomain
}

// reservedEmail 报告邮箱是不是占位邮箱的域名（任何大小写）。注册、命令行建号、批量生成、后台改邮箱都拒它：
// 否则有人先占了 DeletedEmail(某人 id)，那个人注销时匿名化会撞邮箱唯一约束，永远注销不了。
func reservedEmail(email string) bool {
	at := strings.LastIndexByte(email, '@')
	return at >= 0 && strings.EqualFold(strings.TrimSpace(email[at+1:]), deletedEmailDomain)
}

// DeletedShortID 是界面上「已注销 #<短 id>」用的 id 前 8 位，与后台各处显示的短 id（前端 shortId）同一口径。
func DeletedShortID(id uuid.UUID) string { return id.String()[:8] }
