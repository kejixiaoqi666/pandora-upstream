package service

import (
	"context"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"github.com/shopspring/decimal"
)

// 本文件由块负责人定稿：批量运营（预览、导出、群发收件人、批量生成）、用户画像、访问明细、
// 同源 IP 风控用到的对外类型，以及这些功能要的端口。改这里要同时改实现方（subscription 的 ops_reads.go、
// notify 的 bulk_mail.go、app 装配），先和块负责人对齐。

// ---- 人群筛选 ----

// SubFilter 是交给 subscription 的订阅条件（用户筛选里 sub_state、套餐、到期区间这几项；列表与批量运营共用）。
type SubFilter struct {
	// State 是 ""、active、expired、none
	State string
	// PlanID 是当前订阅的套餐
	PlanID *uuid.UUID
	// ExpireFrom / ExpireTo 限定当前订阅的到期时间区间 [ExpireFrom, ExpireTo)，哪端为 nil 就不限那端
	ExpireFrom, ExpireTo *time.Time
}

// TrafficFilter 是交给 subscription 的流量条件：说的是用户「当前订阅」的主流量配额行；nil 的项不限。
type TrafficFilter struct {
	// UsedMin / UsedMax 是已用字节的闭区间
	UsedMin, UsedMax *int64
	// PctMin 是已用占上限的百分比下限；不限量的不满足
	PctMin *int
}

// Empty 报告是否没有任何流量条件。
func (f TrafficFilter) Empty() bool {
	return f.UsedMin == nil && f.UsedMax == nil && f.PctMin == nil
}

// Empty 报告是否没有任何订阅条件。
func (f SubFilter) Empty() bool {
	return f.State == "" && f.PlanID == nil && f.ExpireFrom == nil && f.ExpireTo == nil
}

// CurrentSub 是一个用户的「当前订阅」摘要，口径与 subscription 的 UserSubscriptions.Current 相同
// （生效的优先，再到期晚的优先，再创建晚的优先）。
type CurrentSub struct {
	PlanName  string
	PeriodEnd time.Time
	// Permanent 是订阅上的永久标记：期末是远期哨兵，页面不写天数
	Permanent bool
	// Live 是当前订阅是否生效
	Live bool
	// LiveCount 是名下生效订阅的份数
	LiveCount int
}

// BulkPreview 是预览的结果：命中人数与前 10 个样本（注册时间倒序）。
type BulkPreview struct {
	Total   int64
	Samples []BulkSample
}

// BulkSample 是预览里的一个样本；没有订阅时 PlanName、PeriodEnd 为 nil。
type BulkSample struct {
	Email     string
	PlanName  *string
	PeriodEnd *time.Time
	Permanent bool
}

// ExportRow 是导出 CSV 的一行。
type ExportRow struct {
	Email       string
	Status      string
	GroupName   string
	ActiveSubs  int
	Orders      int64
	Paid        string
	CreatedAt   time.Time
	LastLoginAt *time.Time
}

// BulkRecipient 是群发邮件的一个收件人；当前订阅的套餐与到期给正文里的 $plan、$expire 用，没有订阅时为空。
type BulkRecipient struct {
	UserID    uuid.UUID
	Email     string
	PlanName  string
	PeriodEnd *time.Time
}

// ---- 批量生成账号 ----

// 批量生成任务的状态（与迁移 00033 的 CHECK 一致）。
const (
	JobQueued    = "queued"
	JobRunning   = "running"
	JobSucceeded = "succeeded"
	JobFailed    = "failed"
)

// GenerateInput 是提交批量生成任务的输入。
type GenerateInput struct {
	Count       int
	EmailPrefix string
	EmailDomain string
	GroupID     *uuid.UUID
	Reason      string
}

// GenerationJob 是批量生成任务（不含结果）。
type GenerationJob struct {
	ID              uuid.UUID
	ActorID         uuid.UUID
	Status          string
	Total           int
	Completed       int
	Failed          int
	EmailPrefix     string
	EmailDomain     string
	GroupID         *uuid.UUID
	Reason          string
	Error           *string
	ResultAvailable bool
	ResultExpiresAt *time.Time
	CreatedAt       time.Time
	StartedAt       *time.Time
	FinishedAt      *time.Time
}

// GeneratedUser 是生成出来的一个账号与初始口令；结果密文里是它的 JSON 数组。
type GeneratedUser struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// GenerationPayload 是 identity:generate_users 任务的载荷。
type GenerationPayload struct {
	JobID uuid.UUID `json:"job_id"`
}

// ---- 画像、访问明细、同源 IP ----

// UserProfile 是后台用户画像；IP 都是解封后的明文（解不开为空串），列表永不为 nil。
type UserProfile struct {
	Events         []ProfileEvent
	IPs            []ProfileIP
	Related        []UserRef
	Fetches        []FetchRecord
	FetchSources7d int
	RegisteredIP   string
	// RegisteredGeo 是注册 IP 的归属地（读时按 IP 库现算）；RegisteredOverseas 为真是注册地在境外（观察线索，不改风险等级）
	RegisteredGeo      string
	RegisteredOverseas bool
	// Risk 各 IP 风险里最高的一档；没有共用 IP 为空串
	Risk string
	// Defense 是这些 IP 在节点防御层的现状；没装配时为空。
	Defense DefenseView
}

// DefenseView 是一个用户 IP 在防御层的现状（node 侧算，identity 只透传）。
// 按 IP 查，不含其他账号的身份：ClusterAccounts 是「这个 IP 上认证成功过几个账号」的计数。
type DefenseView struct {
	Sources []DefenseSource
	// Worst 是这些来源里最高的风险档；没有数据为空串
	Worst string
	// Blocked 是其中当前被封的来源数
	Blocked int
}

// DefenseSource 是一个来源的防御事实。
type DefenseSource struct {
	Source        string
	Kind          string
	Domestic      bool
	ASN           uint32
	ASName        string
	Country       string
	Confidence    string
	Score         int
	Band          string
	Evidence      []DefenseEvidence
	Blocked       bool
	Level         int
	RuleExpiresAt *time.Time
	Events        int64
	LastSeen      *time.Time
}

// DefenseEvidence 是画像的一条证据。
type DefenseEvidence struct {
	Code   string
	Points int
	Detail string
}

// ProfileEvent 是画像里的一条行为（本人作为操作者的审计）。
type ProfileEvent struct {
	Action    string
	Outcome   string
	IP        string
	UserAgent string
	// Domain 是 public / admin（审计的 actor_audience），没有为空串
	Domain string
	At     time.Time
}

// ProfileIP 是按来源 IP 归并的统计；Accounts 是近 90 天同一 IP 上的账号数（含本人，至少 1）。
type ProfileIP struct {
	IP       string
	Count    int
	First    time.Time
	Last     time.Time
	Accounts int
	// Geo 读时按 IP 库现算，同访问日志
	Geo string
	// NetworkKind 读时按 IP 库现算，同访问日志
	NetworkKind string
	// Risk 近 90 天和别的账号共用这个 IP 时按 clusterRisk 定的 high / mid / low，与风控聚类同一条规则；没共用为空串
	Risk string
}

// FetchQuery 是访问明细里订阅拉取的筛选。
type FetchQuery struct {
	// IP 非空时按来源 IP 精确匹配（subscription 自己算哈希）
	IP string
	// FilterUsers 为 true 时只看 UserIDs 这些用户的订阅（UserIDs 为空即一条都不要）
	FilterUsers bool
	UserIDs     []uuid.UUID
	// Outcome 是 ""（全部）、success（只要 ok）、error（只要非 ok）
	Outcome string
	// Limit 是最多取几条（按拉取时间倒序）
	Limit int
}

// FetchRecord 是一次订阅拉取；IP、UA 是解封后的明文（解不开为空串）。未认证失败的拉取没有 UserID。
type FetchRecord struct {
	UserID    *uuid.UUID
	RequestID *string
	IP        string
	UserAgent string
	Family    string
	Result    string
	Format    string
	At        time.Time
	// Ops 为真是我们自己的运维拉取
	Ops bool
	// 下面三项只有用户详情「订阅记录」填：下发了几条线路（只有成功的拉取有）、回包字节数（成功与过期提示有）、
	// 用的是哪条订阅链接（令牌前缀）
	NodeCount   *int
	Bytes       *int64
	TokenPrefix string
}

// UserFetchQuery 是用户详情「订阅记录」的查询；From、To 是 UTC 日期（含两端），空的按最近 30 天。
type UserFetchQuery struct {
	From, To      time.Time
	Limit, Offset int
}

// UserFetchItem 是「订阅记录」的一行：来源 IP 只给打码串与「显示」令牌（明文走 TraceReveal，那里写查看明文的审计）。
type UserFetchItem struct {
	IPMasked    string
	Reveal      string
	RequestID   *string
	UserAgent   string
	Family      string
	Result      string
	Format      string
	At          time.Time
	Ops         bool
	NodeCount   *int
	Bytes       *int64
	TokenPrefix string
}

// UserFetchPage 是一页订阅拉取记录（按拉取时间倒序）。
type UserFetchPage struct {
	Items    []UserFetchItem
	Total    int64
	From, To time.Time
}

// AccessLogQuery 是访问明细的筛选（参数已由 handler 绑定，service 校验取值）。
type AccessLogQuery struct {
	// Category 是 ""、login、register、reset_password、order、payment、ticket、admin、other、subscribe
	Category string
	// Outcome 是 ""、success、failure、denied、partial、error（= 非 success）
	Outcome string
	// IP 是来源 IP 精确匹配
	IP string
	// User 是用户 id，或邮箱片段
	User   string
	Limit  int
	Offset int
}

// AccessItem 是访问明细的一行（审计与订阅拉取两路归并）。
type AccessItem struct {
	Category        string
	Action          string
	RequestID       *string
	UserID          *uuid.UUID
	UserEmail       string
	TargetUserID    *uuid.UUID
	TargetUserEmail string
	IP              string
	Geo             string
	NetworkKind     string
	UserAgent       string
	Outcome         string
	At              time.Time
	// Ops 为真是我们自己的运维请求（带对了运维令牌），后台标「运维」
	Ops bool
	// Reason 只有被拦截的行（Category blocked）有：防御中心的命中原因代号
	Reason string
}

// BlockedHitQuery 是访问日志「被拦截」一路的筛选（语义同 FetchQuery 的 IP 与 FilterUsers）。
type BlockedHitQuery struct {
	IP          string
	FilterUsers bool
	UserIDs     []uuid.UUID
	Limit       int
}

// BlockedHit 是防御中心真拦下（含换假订阅、要求先验证）的一次请求；UserID 是令牌主人，认不出为空。
type BlockedHit struct {
	At        time.Time
	RequestID *string
	Scope     string
	Verdict   string
	Reason    string
	IP        string
	UserAgent string
	UserID    *uuid.UUID
}

// AccessBlocks 由 app 适配器包 security 实现：把防御中心拦下的请求并进访问日志（2026-11-13）。
type AccessBlocks interface {
	BlockedHits(ctx context.Context, q BlockedHitQuery) ([]BlockedHit, error)
}

// UseAccessBlocks 只在启动装配时调用（不并发安全）。
func (s *Service) UseAccessBlocks(b AccessBlocks) { s.blocks = b }

// IPCluster 是一个同源 IP 聚类（近 90 天同一来源 IP 关联到多个用户账号）。
type IPCluster struct {
	// Key 是来源 IP 哈希的 hex，处置接口用它定位
	Key         string
	IP          string
	Geo         string
	NetworkKind string
	// Risk 是 high / mid / low
	Risk string
	// Registered 是在这个来源 IP 上注册的账号数；SharedEgress 为真是共用出口（CDN、公司、移动网络），不判人
	Registered   int
	SharedEgress bool
	Accounts     int
	Events       int
	First        time.Time
	Last         time.Time
	// Emails、Users 按邮箱升序，永不为 nil
	Emails []string
	Users  []ClusterUser
	Review *ClusterReview
}

// ClusterUser 是聚类里的一个账号；ActivePlan 是当前生效订阅的套餐名，没有为 nil。
type ClusterUser struct {
	ID         uuid.UUID
	Email      string
	Status     string
	ActivePlan *string
}

// ClusterReview 是聚类当前的处置结论。
type ClusterReview struct {
	// Decision 是 normal / disabled
	Decision  string
	DecidedAt time.Time
	// ExpiresAt 只有 normal 有（30 天后重新提示）
	ExpiresAt *time.Time
}

// 批量停用时逐个账号的跳过原因（与前端 SKIP_REASONS 一致）。
const (
	SkipSelf            = "self"
	SkipAdministrator   = "administrator"
	SkipNotMember       = "not_member"
	SkipAlreadyDisabled = "already_disabled"
)

// ClusterSkip 是批量停用里没停的一个账号与原因。
type ClusterSkip struct {
	UserID uuid.UUID
	Reason string
}

// DisableClusterResult 是批量停用的结果；Skipped 永不为 nil。
type DisableClusterResult struct {
	Disabled int
	Skipped  []ClusterSkip
}

// ---- 端口 ----

// OpsSubscriptions 由 subscription 实现（subscription/service/ops_reads.go），启动装配时经 UseOpsSubscriptions 注入。
type OpsSubscriptions interface {
	// UserIDsBySubFilter 按订阅条件给出用户 id：exclude 为 false 时只保留 ids 里的用户，为 true 时排除 ids 里的用户。
	// 调用方只在 f 非空时调用。
	UserIDsBySubFilter(ctx context.Context, f SubFilter) (ids []uuid.UUID, exclude bool, err error)
	// UserIDsByTraffic 按当前订阅主流量配额行的已用量圈人，只保留 ids 里的用户（没有订阅的人不满足任何流量条件）。调用方只在 f 非空时调用。
	UserIDsByTraffic(ctx context.Context, f TrafficFilter) ([]uuid.UUID, error)
	// TrafficUsed 批量取用户当前订阅主流量配额行的已用字节；没有订阅或没有流量配额行的不在结果里（按流量排序用）。
	TrafficUsed(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]int64, error)
	// OnlineDevices 批量取用户名下生效订阅（不含分销）的在线设备数之和；没有在线设备的不在结果里（按在线设备排序用）。
	OnlineDevices(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]int, error)
	// TrialUserIDs 是领过注册试用的全部用户 id（后台用户列表的「领过试用」筛选）。
	TrialUserIDs(ctx context.Context) ([]uuid.UUID, error)
	// CurrentSubs 批量取用户的当前订阅；没有订阅的用户不在结果里。
	CurrentSubs(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]CurrentSub, error)
	// Fetches 是访问明细里的订阅拉取，按拉取时间倒序。
	Fetches(ctx context.Context, q FetchQuery) ([]FetchRecord, error)
	// UserFetches 是画像里一个用户最近 50 次拉取，与近 7 天成功拉取的不同来源数。
	UserFetches(ctx context.Context, userID uuid.UUID) ([]FetchRecord, int, error)
	// UserFetchHistory 是用户详情「订阅记录」：一个用户在 [from, to) 内经他的订阅链接发生的拉取（倒序翻页）与总条数。
	UserFetchHistory(ctx context.Context, userID uuid.UUID, from, to time.Time, limit, offset int) ([]FetchRecord, int64, error)
	// AdminSubs 批量取用户的全部订阅（后台用户列表、详情）；每个入参用户都在结果里（没有订阅的是空列表）。
	// 查询条数与用户数无关。
	AdminSubs(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]AdminUserSubs, error)
	// NodeUIDsByUser 是用户全部订阅（含已到期、停用的）的节点用户号，节点访问留证按它对应到账号。
	NodeUIDsByUser(ctx context.Context, userID uuid.UUID) ([]int64, error)
	// PurgeHoldings 是 AdminSubs 不含、但挡着彻底删除的持有：他名下还在生效的分销订阅（卖给客户的）份数，
	// 与还有效的付费节点授权（有购买单的）条数。
	PurgeHoldings(ctx context.Context, userID uuid.UUID) (PurgeHoldings, error)
	// UserIDBySubToken 按搜索框里贴的订阅令牌或整条订阅链接找订阅主人（含已换掉的旧链接）：
	// 只按令牌哈希精确匹配，前缀、错一位都找不到；认不出的回 false。令牌不进日志与错误。
	UserIDBySubToken(ctx context.Context, q string) (uuid.UUID, bool, error)
}

// PurgeHoldings 见 OpsSubscriptions.PurgeHoldings。
type PurgeHoldings struct {
	ResellerSubscriptions int
	PaidNodeGrants        int
}

// OrderStat 是一个用户的订单总数与实付金额汇总。
type OrderStat struct {
	Orders int64
	Paid   decimal.Decimal
}

// OpsOrders 由 order 模块经适配器实现（app/adapters.go），启动装配时经 UseOpsOrders 注入。
type OpsOrders interface {
	UserOrderStats(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]OrderStat, error)
	// UserIDsByPaid 按实付合计闭区间圈人（lo、hi 哪端为 nil 就不限那端）：exclude 为 false 时只保留 ids 里的用户，为 true 时排除 ids 里的用户
	// （没有已付订单的用户实付按 0 算，所以区间含 0 时给的是排除名单）。
	UserIDsByPaid(ctx context.Context, lo, hi *decimal.Decimal) (ids []uuid.UUID, exclude bool, err error)
	// RecentOrders 是一个用户最近 limit 单（下单时间倒序），行与后台订单列表同形；ctx 须是后台登录主体。
	RecentOrders(ctx context.Context, userID uuid.UUID, limit int) ([]AdminOrderRow, error)
}

// JobQueue 入队一次性任务；*asynq.Client 实现。
type JobQueue interface {
	EnqueueContext(ctx context.Context, task *asynq.Task, opts ...asynq.Option) (*asynq.TaskInfo, error)
}

// auditOps 是 identity 用到的 audit 读与复核写；*auditsvc.Service 实现（audit/service/ops.go）。
type auditOps interface {
	UserActivity(ctx context.Context, userID uuid.UUID) (auditsvc.Activity, error)
	AccessEvents(ctx context.Context, q auditsvc.AccessQuery) ([]auditsvc.AccessEvent, error)
	IPClusters(ctx context.Context, includeReviewed bool) ([]auditsvc.Cluster, error)
	ClusterMembers(ctx context.Context, key string) ([]uuid.UUID, error)
	MarkClusterNormal(ctx context.Context, key, note string) (time.Time, error)
	MarkClusterDisabled(ctx context.Context, key, note string) (uuid.UUID, error)
	RecordSourceIPView(ctx context.Context, view string, userID *uuid.UUID, filter map[string]any) error
	// RecordNodeAccessView 记录后台查询某账号的节点访问留证（audit/service/ops.go）。
	RecordNodeAccessView(ctx context.Context, userID uuid.UUID, filter map[string]any) error
	// RecordSubFetchView 记录后台查询某账号的订阅拉取记录（audit/service/ops.go）。
	RecordSubFetchView(ctx context.Context, userID uuid.UUID, filter map[string]any) error
	// 溯源总览的两个聚合读（audit/service/trace_reads.go）
	TraceIPs(ctx context.Context, q auditsvc.TraceIPQuery) (auditsvc.TraceIPSet, error)
	TraceUsers(ctx context.Context, q auditsvc.TraceUserQuery) ([]auditsvc.TraceUser, error)
	// TraceActions 是「操作」排行的读：用户关键操作按类型合计、按来源 IP 数（audit/service/trace_actions.go）
	TraceActions(ctx context.Context, q auditsvc.TraceActionQuery) (auditsvc.TraceActionSet, error)
	// Registrations 是境外注册观察读的注册记录（audit/service/registrations.go）
	Registrations(ctx context.Context, since time.Time) ([]auditsvc.Registration, error)
}

var _ auditOps = (*auditsvc.Service)(nil)

// UseOpsSubscriptions 只在启动装配时调用（不并发安全）。
func (s *Service) UseOpsSubscriptions(o OpsSubscriptions) { s.subs = o }

// UseOpsOrders 只在启动装配时调用（不并发安全）。
func (s *Service) UseOpsOrders(o OpsOrders) { s.orders = o }

// UseJobQueue 只在启动装配时调用（不并发安全）。没注入时批量生成任务只靠 reconcile:user_generation 每分钟补排。
func (s *Service) UseJobQueue(q JobQueue) { s.queue = q }

func (s *Service) needSubs() (OpsSubscriptions, error) {
	if s.subs == nil {
		return nil, errs.Wrap(errs.Internal, errNotWired)
	}
	return s.subs, nil
}

func (s *Service) needOrders() (OpsOrders, error) {
	if s.orders == nil {
		return nil, errs.Wrap(errs.Unavailable, errNotWired)
	}
	return s.orders, nil
}
