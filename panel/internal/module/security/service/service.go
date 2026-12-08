// Package service 是 security 模块（安全板块，2026-11-12 由 guard 改名）的业务层：订阅拉取与网站入口的名单、模式、拦截事件与统计。
//
// 判定在进程内做：名单读成不可变快照、原子替换，热路径（Check）只读快照与内存计数，不查库、不写库；
// 事件与小时计数由后台循环（Run）批量落库。缺省 monitor 模式只记录「本应拦」，确认没有误伤付费用户再切 enforce。
// 名单优先级：任一 allow 命中就放行；否则令牌、IP、UA 的 deny 命中即拦；再看按来源 IP 的额外限流。
package service

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/jobs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// auditWriter 是 audit service 的写入面。
type auditWriter interface {
	Write(ctx context.Context, e auditsvc.Event) error
}

// Limiter 是限流器的判定面；*ratelimit.Limiter 满足。nil 时不做额外限流。
type Limiter interface {
	Allow(ctx context.Context, rule ratelimit.Rule, key string) error
}

// IPClassifier 给来源地址分类（机房、云、扫描器、住宅……）；node 模块的 IP 情报满足它，guard 不另存一份地址段。
// nil 时两个「按来源网络」的开关不生效。
type IPClassifier interface {
	ClassifySource(ctx context.Context, addr netip.Addr) ipintel.Class
}

// 审计动作名。
const (
	ActionRuleAdd      = "guard.rule.add"
	ActionRuleDelete   = "guard.rule.delete"
	ActionSettingsSave = "guard.settings.save"
)

// 批量参数。保留期取后台「数据保留」设置：事件与探测按 guard_events_days，小时汇总、每天拉取、导入的网关历史按 guard_rollup_days。
const (
	flushEvery      = 10 * time.Second
	reloadEvery     = 30 * time.Second
	purgeBatch      = 5000
	purgeMaxBatches = 200
	eventQueueSize  = 4096
	maxUALen        = 200
)

type counterKey struct {
	hour                   int64 // 小时起点的 Unix 秒
	scope, verdict, reason string
}

// Service 是 security 模块对外的业务入口。
type Service struct {
	// retention 是后台「数据保留」设置（defense_retention.go 的 UseRetention）
	retention settingssvc.RetentionSource

	repo  *repo.Repo
	audit auditWriter
	lim   Limiter
	class IPClassifier
	owner OwnerLookup
	geo   GeoLookup
	node  NodeSide
	paid  PaidSource

	// 探测路径缓冲（probe.go）：没匹配路由的请求按净化后的路径和客户端类别累加，flush 时落库
	// 两个重作业各自的「正在跑」标记（behavior_job.go 的 startJob）
	behaviorBusy, dailyBusy sync.Mutex

	pmu      sync.Mutex
	probes   map[probeKey]*probeAgg
	pdropped int

	// 账号登录与注册来源缓冲（login_source.go）
	lmu        sync.Mutex
	lsrc       map[loginKey]*loginAgg
	ldropped   int
	redis      redis.Cmdable
	alerter    Alerter
	fetches    FetchSource
	leaks      chan leakEvent
	challenger Challenger
	avail      availMemo
	behavior   BehaviorSource
	enum       *enumTracker
	dir        UserDirectory
	// auditRules 是规则审计汇总的端口（audit_rules.go）
	auditRules AuditRuleSource
	actions    AccountActions
	marks      MarkTracer
	tx         *tx.Manager

	// 内鬼组快照（insider_accounts.go）：订阅拉取热路径只读它，不查库
	insiderIDs atomic.Pointer[map[uuid.UUID]struct{}]
	insiderMu  sync.Mutex
	// insiderPending 是入组事务还没结束的账号（insiderMu 保护）：重读快照时补回去
	insiderPending map[uuid.UUID]struct{}
	rotator        NodeIdentityRotator
	switches       SwitchReader
	// insiderOn 是内鬼组发布开关的进程内副本（Reload 读）：关着时组内账号照旧拿真订阅、不能入组
	insiderOn atomic.Bool

	// 观察组快照（watch_groups.go）：订阅拉取热路径只读它，不查库；watchMu 让「读库到换快照」排队
	watchSnap atomic.Pointer[watchSnap]
	watchMu   sync.Mutex
	// watchOn 是观察组发布开关的进程内副本（Reload 读）：关着时不下发诱饵、不能入组
	watchOn  atomic.Bool
	watchSrc WatchSource

	snap   atomic.Pointer[snapshot]
	events chan model.Event

	mu       sync.Mutex
	counters map[counterKey]int64
	// hits 是各小时命中的请求数（告警用），只留最近两个小时
	hits map[int64]int64
	// surgeHour / surgeHits 是上一次命中突增告警的小时与当时的命中数（s.mu 保护），同一小时翻倍才再告一次
	surgeHour, surgeHits int64
	// scans 是今天在猜订阅链接的来源（告警用，alerts.go），零值可用
	scans scanTally
	// listHits 是新命中拦截名单的来源（告警用，alerts_listhit.go），同一来源 30 天告一次（New 里设 quiet）
	listHits listHitTally
	// cloudPulls 是今天从阿里云 / 腾讯云 / 华为云机房拉订阅、没命中规则的来源（告警用，alerts_cloud.go），零值可用
	cloudPulls listHitTally
	// 自动临时封禁（autoban.go）：坏请求计数、到阈值的候选队列、今天封了几个（s.mu 保护后两个）
	bans         *banTracker
	banQueue     chan banCandidate
	autoBanDay   string
	autoBanToday int
	// 拦截报告（block_report.go）：查订阅的端口与入队的命中
	blockedSubs BlockedSubs
	blockHits   chan blockHit
	// evSeen 记着同一条事件最近一次入队的时刻（event_dedup.go），一分钟内重复的只计数、不再逐条落事件
	evSeen map[eventKey]time.Time
	// memo 是「同一令牌的不同来源 IP 数」的短期本地缓存（见 check.go）
	memoMu sync.Mutex
	memo   map[string]distinctMemo
	// now 是测试用的时钟，nil 表示 time.Now。
	now func() time.Time

	// 节点防御（defense_*.go，2026-11-12 批 4.5b 从 node 迁入）
	// nodes 是节点侧事实与动作（defense_ports.go 的 UseDefenseNodes）
	nodes DefenseNodes
	// sealer 封存规则包签名私钥（UseDefenseSealer）；没装配时不签发
	sealer DefenseSealer
	// grey 是外部情报灰名单（CrowdSec 决定流）的运行态（defense_greylist.go），零值可用
	grey greylistRT
	// alerts 把防御告警送到管理员群组（defense_alerts.go 的 UseDefenseAlerts）；没装配时评估什么都不做
	alerts DefenseAlertSender
	// obsStarted 记「认证来源的观察起点」已落库，之后的在线上报不再重复写（defense_replay.go）
	obsStarted atomic.Bool
	// logins 是面板侧的登录佐证（defense_profile.go 的 UseLoginCorroboration）
	logins LoginCorroboration
	// defSigner 是规则包的签名密钥缓存（defense_sign.go），零值可用
	defSigner defenseSignerCache
}

// New 构造 guard service；lim 为 nil 时不做按来源 IP 的额外限流。
func New(r *repo.Repo, audit *auditsvc.Service, lim Limiter) *Service {
	s := &Service{repo: r, audit: audit, lim: lim, events: make(chan model.Event, eventQueueSize), counters: map[counterKey]int64{}, hits: map[int64]int64{}, evSeen: map[eventKey]time.Time{}, memo: map[string]distinctMemo{}, leaks: make(chan leakEvent, 64), enum: newEnumTracker(), bans: newBanTracker(), banQueue: make(chan banCandidate, 256), blockHits: make(chan blockHit, blockReportQueue), probes: map[probeKey]*probeAgg{}, lsrc: map[loginKey]*loginAgg{}}
	s.listHits.quiet = listHitQuiet
	s.snap.Store(buildSnapshot(model.Settings{Mode: ModeMonitor}, nil))
	return s
}

// UseIPClass 接上来源网络分类（app 装配时传 node service）。
func (s *Service) UseIPClass(c IPClassifier) { s.class = c }

// OwnerLookup 查来源 IP 的归属单位文本（纯真库）；只给后台画像看，不参与判定。可选端口：没放数据文件就不注入，画像里该栏为空，所以不算 MissingPorts。
type OwnerLookup interface {
	Lookup(addr netip.Addr) string
}

// UseOwner 接上归属单位查询。
func (s *Service) UseOwner(o OwnerLookup) { s.owner = o }

// GeoView 是来源 IP 的归属地（国家、省、城市、运营商），只给后台画像看，不参与判定。
type GeoView struct {
	Country string
	Region  string
	City    string
	ISP     string
	Display string
}

// GeoLookup 查来源 IP 的归属地（ip2region 优先，缺项由外部库补）。可选端口：没放数据文件就不注入，画像里该栏为空，所以不算 MissingPorts。
type GeoLookup interface {
	Lookup(addr netip.Addr) GeoView
}

// UseGeo 接上归属地查询。
func (s *Service) UseGeo(g GeoLookup) { s.geo = g }

func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Reload 从库里重读设置与名单并替换快照。
func (s *Service) Reload(ctx context.Context) error {
	st, err := s.repo.GetSettings(ctx)
	if err != nil {
		return err
	}
	rules, err := s.repo.AllRules(ctx, s.clock())
	if err != nil {
		return err
	}
	s.snap.Store(buildSnapshot(st, rules))
	if err := s.loadInsiderAccounts(ctx); err != nil {
		return err
	}
	return s.loadWatchGroups(ctx)
}

func (s *Service) count(scope, verdict, reason string) {
	hour := s.clock().Truncate(time.Hour).Unix()
	s.mu.Lock()
	s.counters[counterKey{hour, scope, verdict, reason}]++
	if hitVerdict(verdict) {
		s.hits[hour]++
	}
	s.mu.Unlock()
}

// flush 把内存里的事件与计数写进库；失败时计数放回去，下次再写。
func (s *Service) flush(ctx context.Context) {
	var evs []model.Event
	for len(evs) < eventQueueSize {
		select {
		case e := <-s.events:
			evs = append(evs, e)
			continue
		default:
		}
		break
	}
	if err := s.repo.InsertEvents(ctx, evs); err != nil {
		plog.From(ctx).Warn("防御事件落库失败", zap.Int("n", len(evs)), zap.Error(err))
	}
	s.mu.Lock()
	pending := s.counters
	s.counters = map[counterKey]int64{}
	s.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	rows := make([]model.Hourly, 0, len(pending))
	for k, n := range pending {
		rows = append(rows, model.Hourly{Hour: time.Unix(k.hour, 0), Scope: k.scope, Verdict: k.verdict, Reason: k.reason, N: n})
	}
	if err := s.repo.AddHourly(ctx, rows); err != nil {
		plog.From(ctx).Warn("防御计数落库失败", zap.Int("rows", len(rows)), zap.Error(err))
		s.mu.Lock()
		for k, n := range pending {
			s.counters[k] += n
		}
		s.mu.Unlock()
	}
}

// Run 是后台循环：定时落库、重读快照；ctx 结束时再落库一次。清保留期之外的数据是 worker 的 retention:security 任务（PurgeRetention）。
func (s *Service) Run(ctx context.Context) {
	if err := s.Reload(ctx); err != nil {
		plog.From(ctx).Warn("防御名单首次载入失败，先按空名单、监控模式运行", zap.Error(err))
	}
	flushT := time.NewTicker(flushEvery)
	reloadT := time.NewTicker(reloadEvery)
	behaviorT := time.NewTicker(behaviorEvery)
	dailyT := time.NewTicker(pullDailyEvery)
	defer behaviorT.Stop()
	defer dailyT.Stop()
	s.startJob(ctx, &s.dailyBusy, "pull_daily", pullDailyTimeout, s.RunPullDaily)
	go func() {
		select {
		case <-time.After(30 * time.Second):
			s.startJob(ctx, &s.behaviorBusy, "behavior", behaviorTimeout, s.RunBehavior)
		case <-ctx.Done():
		}
	}()
	defer flushT.Stop()
	defer reloadT.Stop()
	for {
		select {
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			s.flush(final)
			s.flushProbes(final)
			s.flushLoginSources(final)
			cancel()
			return
		case <-flushT.C:
			s.flush(ctx)
			s.flushProbes(ctx)
			s.flushLoginSources(ctx)
			s.checkAlerts(ctx)
			s.processBans(ctx)
			s.processBlockReports(ctx)
		case <-reloadT.C:
			if err := s.Reload(ctx); err != nil {
				plog.From(ctx).Warn("防御名单重读失败，沿用旧快照", zap.Error(err))
			}
		case <-behaviorT.C:
			s.startJob(ctx, &s.behaviorBusy, "behavior", behaviorTimeout, s.RunBehavior)
		case <-dailyT.C:
			s.startJob(ctx, &s.dailyBusy, "pull_daily", pullDailyTimeout, s.RunPullDaily)
		}
	}
}

// PurgeRetention 清保留期之外的风控数据（worker 的 retention:security 任务每小时调一次）：事件、探测路径按
// guard_events_days，每天拉取、网关历史、小时汇总按 guard_rollup_days，登录来源按 loginRetention，再删到期名单。
// 前三张分批删，每轮最多 purgeMaxBatches 批，删不完的留给下一轮；删到上限由 jobs 的积压中间件记账，连续几天进告警中心。
// 读设置失败这一轮不清；某一步失败接着做别的，最后一起返回。
func (s *Service) PurgeRetention(ctx context.Context) error {
	now := s.clock()
	r, err := settingssvc.ReadRetention(ctx, s.retention)
	if err != nil {
		return fmt.Errorf("读数据保留设置: %w", err)
	}
	events := now.AddDate(0, 0, -r.Get(settingssvc.RetentionGuardEvents))
	rollup := now.AddDate(0, 0, -r.Get(settingssvc.RetentionGuardRollup))
	var failed []error
	for _, p := range []struct {
		what  string
		purge func(ctx context.Context, limit int) (int64, error)
	}{
		{"防御事件", func(ctx context.Context, limit int) (int64, error) { return s.repo.PurgeEvents(ctx, events, limit) }},
		{"每天拉取汇总", func(ctx context.Context, limit int) (int64, error) { return s.repo.PurgePullDaily(ctx, rollup, limit) }},
		{"导入的网关历史", func(ctx context.Context, limit int) (int64, error) {
			return s.repo.PurgeGatewayHistory(ctx, rollup, limit)
		}},
	} {
		n, err := jobs.PurgeInBatches(ctx, purgeBatch, purgeMaxBatches, p.purge)
		if err != nil {
			failed = append(failed, fmt.Errorf("清理%s: %w", p.what, err))
			continue
		}
		if n > 0 {
			plog.From(ctx).Info("清理"+p.what, zap.Int64("rows", n))
		}
	}
	for _, p := range []struct {
		what  string
		purge func() (int64, error)
	}{
		{"防御汇总", func() (int64, error) { return s.repo.PurgeHourly(ctx, rollup) }},
		{"探测路径", func() (int64, error) { return s.repo.PurgeProbes(ctx, events) }},
		{"账号登录来源", func() (int64, error) { return s.repo.PurgeLoginSources(ctx, now.Add(-loginRetention)) }},
		// 到期的名单早已不进快照（AllRules 按到期时间过滤），这里只是把行删掉
		{"到期名单", func() (int64, error) { return s.repo.PurgeExpiredRules(ctx, now) }},
	} {
		if _, err := p.purge(); err != nil {
			failed = append(failed, fmt.Errorf("清理%s: %w", p.what, err))
		}
	}
	return errors.Join(failed...)
}

// ---------------------------------------------------------------------------
// 后台：设置、名单、事件、统计
// ---------------------------------------------------------------------------

// Settings 是防御设置。
type Settings struct {
	Mode            string
	SubIPPerMinute  int
	BlockDatacenter bool
	BlockScanner    bool
	// 风险评分的三档线；0 = 这一档不启用
	ScoreObserve, ScoreHoneypot, ScoreBlock int
	// 网站入口（登录、注册等）
	SiteIPPerMinute     int
	SiteBlockDatacenter bool
	SiteBlockScanner    bool
	// SiteChallenge：网站入口命中后不直接拦，先要求人机验证（需要人机验证已配好；没配好退回直接拦）
	SiteChallenge bool
	// SiteRequireIPv4：用户登录与登录后使用面板必须走 IPv4，IPv6 来源被拒（只管用户端，不管后台、订阅拉取和节点通道）
	SiteRequireIPv4 bool
	// SubEnumLimit：同一来源 10 分钟内试了多少个不存在的订阅令牌就判命中（猜链接）；0 = 不启用
	SubEnumLimit int
	// SubWatermark：订阅正文里嵌入每份凭据固定的标记（Clash 系、Surge 系、sing-box），订阅被转贴时可以查回是哪个账号
	SubWatermark bool
	// InsiderGroupSNI：内鬼组改拿真线路，每台 Reality 节点最后一个 server_name 只发给组内账号（subscription render.WithGroupSNI）；关着照旧假线路
	InsiderGroupSNI bool
	// 告警阈值：每小时命中数、同一令牌 24 小时内不同来源 IP 数；0 = 不告警
	AlertHitsPerHour, AlertLeakIPs int
	// SubDailyPullLimit：同一订阅令牌一天最多拉几次；0 = 不限（autoban.go）
	SubDailyPullLimit int
	// AutoBan：自动临时封禁；AutoBanHits 是 10 分钟内坏请求次数门槛，AutoBanMinutes 是封多久
	AutoBan                     bool
	AutoBanHits, AutoBanMinutes int
	// BlockReport：名单拦下带有效令牌的拉取时出拦截报告（block_report.go）
	BlockReport bool
	UpdatedAt   time.Time
}

// GetSettings 读设置。
func (s *Service) GetSettings(ctx context.Context) (Settings, error) {
	st, err := s.repo.GetSettings(ctx)
	if err != nil {
		return Settings{}, err
	}
	return settingsFrom(st), nil
}

// SaveSettings 写设置并立即刷新快照；reason 选填（写进审计的 reason）。
func (s *Service) SaveSettings(ctx context.Context, in Settings, reason string) (Settings, error) {
	in = withBanDefaults(in)
	fields := validateSettings(in)
	reason, rerr := requireReason(reason)
	if rerr != nil {
		fields["reason"] = rerr.Fields["reason"]
	}
	if len(fields) > 0 {
		return Settings{}, errs.Invalid(fields)
	}
	before, err := s.repo.GetSettings(ctx)
	if err != nil {
		return Settings{}, err
	}
	return s.saveValidated(ctx, in, before, reason)
}

// ResetToMonitor 把防御回到监控模式（只记录、不拦），其余设置不动；给「拦错了人、连后台都进不去」时在服务器本机用
// （pandora admin guard-reset）。已经是监控模式时什么都不做。
func (s *Service) ResetToMonitor(ctx context.Context, reason string) (changed bool, err error) {
	before, err := s.repo.GetSettings(ctx)
	if err != nil {
		return false, err
	}
	if before.Mode == ModeMonitor {
		return false, nil
	}
	in := settingsFrom(before)
	in.Mode = ModeMonitor
	if _, err := s.saveValidated(ctx, in, before, reason); err != nil {
		return false, err
	}
	return true, nil
}

// reasonMax 是修改原因的最大字数，与节点防御的写操作同口径。
const reasonMax = 200

// requireReason 规整并校验「修改原因」：去首尾空白、≤200 个字；选填，空串原样放行（11-10 后台重做第三批起原因改选填）。
func requireReason(raw string) (string, *errs.Error) {
	r := strings.TrimSpace(raw)
	if len([]rune(r)) > reasonMax {
		return "", errs.Invalid(map[string]string{"reason": "修改原因最多 200 个字"})
	}
	return r, nil
}

// 自动封禁两个数的缺省值（与迁移 00127 的列缺省一致）
const (
	defaultAutoBanHits    = 30
	defaultAutoBanMinutes = 60
)

// withBanDefaults 给没填（0）的自动封禁门槛与时长补缺省值：00127 之前的调用方不带这两个键，保存时不该因此 422。
func withBanDefaults(in Settings) Settings {
	if in.AutoBanHits == 0 {
		in.AutoBanHits = defaultAutoBanHits
	}
	if in.AutoBanMinutes == 0 {
		in.AutoBanMinutes = defaultAutoBanMinutes
	}
	return in
}

// validateSettings 校验一份设置，返回字段名到提示；空 = 合法。保存和配置模拟共用。
func validateSettings(in Settings) map[string]string {
	fields := map[string]string{}
	if in.Mode != ModeMonitor && in.Mode != ModeEnforce {
		fields["mode"] = "只能是监控或拦截"
	}
	if in.SubIPPerMinute < 0 || in.SubIPPerMinute > 100000 {
		fields["sub_ip_per_minute"] = "填 0 到 100000，0 表示不额外限制"
	}
	if in.SiteIPPerMinute < 0 || in.SiteIPPerMinute > 100000 {
		fields["site_ip_per_minute"] = "填 0 到 100000，0 表示不额外限制"
	}
	if in.SubEnumLimit < 0 || in.SubEnumLimit > 200 {
		fields["sub_enum_limit"] = "填 0 到 200，0 表示不启用"
	}
	if in.AlertHitsPerHour < 0 || in.AlertHitsPerHour > 10_000_000 {
		fields["alert_hits_per_hour"] = "填 0 到 10000000，0 表示不告警"
	}
	if in.AlertLeakIPs < 0 || in.AlertLeakIPs > 1000 {
		fields["alert_leak_ips"] = "填 0 到 1000，0 表示不告警"
	}
	if in.SubDailyPullLimit < 0 || in.SubDailyPullLimit > 100000 {
		fields["sub_daily_pull_limit"] = "填 0 到 100000，0 表示不限"
	}
	if in.AutoBanHits < 5 || in.AutoBanHits > 10000 {
		fields["auto_ban_hits"] = "填 5 到 10000"
	}
	if in.AutoBanMinutes < 5 || in.AutoBanMinutes > 43200 {
		fields["auto_ban_minutes"] = "填 5 到 43200 分钟（30 天）"
	}
	for name, v := range map[string]int{"score_observe": in.ScoreObserve, "score_honeypot": in.ScoreHoneypot, "score_block": in.ScoreBlock} {
		if v < 0 || v > 1000 {
			fields[name] = "填 0 到 1000，0 表示不启用这一档"
		}
	}
	if len(fields) == 0 {
		if msg := scoreOrderProblem(in.ScoreObserve, in.ScoreHoneypot, in.ScoreBlock); msg != "" {
			fields["score_honeypot"] = msg
		}
	}
	return fields
}

func (s *Service) saveValidated(ctx context.Context, in Settings, before model.Settings, reason string) (Settings, error) {
	next := model.Settings{
		Mode: in.Mode, SubIPPerMinute: in.SubIPPerMinute, BlockDatacenter: in.BlockDatacenter, BlockScanner: in.BlockScanner,
		ScoreObserve: in.ScoreObserve, ScoreHoneypot: in.ScoreHoneypot, ScoreBlock: in.ScoreBlock,
		SiteIPPerMinute: in.SiteIPPerMinute, SiteBlockDatacenter: in.SiteBlockDatacenter, SiteBlockScanner: in.SiteBlockScanner, SiteChallenge: in.SiteChallenge, SiteRequireIPv4: in.SiteRequireIPv4, SubEnumLimit: in.SubEnumLimit, SubWatermark: in.SubWatermark, InsiderGroupSNI: in.InsiderGroupSNI,
		AlertHitsPerHour: in.AlertHitsPerHour, AlertLeakIPs: in.AlertLeakIPs,
		SubDailyPullLimit: in.SubDailyPullLimit, AutoBan: in.AutoBan, AutoBanHits: in.AutoBanHits, AutoBanMinutes: in.AutoBanMinutes, BlockReport: in.BlockReport,
	}
	if p, ok := authn.From(ctx); ok {
		id := p.UserID
		next.UpdatedBy = &id
	}
	// 设置与审计同一个事务：审计写不进去，设置也不落库（不留下没有记录的改动）；快照等提交后再换
	if err := s.inTx(ctx, func(ctx context.Context) error {
		if err := s.repo.SaveSettings(ctx, next); err != nil {
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionSettingsSave, ResourceType: "guard_settings", Data: map[string]any{
			"before": settingsAudit(before),
			"after":  settingsAudit(next),
			"reason": reason,
		}})
	}); err != nil {
		return Settings{}, err
	}
	if err := s.Reload(ctx); err != nil {
		return Settings{}, err
	}
	return s.GetSettings(ctx)
}

func settingsFrom(st model.Settings) Settings {
	return Settings{
		Mode: st.Mode, SubIPPerMinute: st.SubIPPerMinute, BlockDatacenter: st.BlockDatacenter, BlockScanner: st.BlockScanner,
		ScoreObserve: st.ScoreObserve, ScoreHoneypot: st.ScoreHoneypot, ScoreBlock: st.ScoreBlock,
		SiteIPPerMinute: st.SiteIPPerMinute, SiteBlockDatacenter: st.SiteBlockDatacenter, SiteBlockScanner: st.SiteBlockScanner, SiteChallenge: st.SiteChallenge, SiteRequireIPv4: st.SiteRequireIPv4, SubEnumLimit: st.SubEnumLimit, SubWatermark: st.SubWatermark, InsiderGroupSNI: st.InsiderGroupSNI,
		AlertHitsPerHour: st.AlertHitsPerHour, AlertLeakIPs: st.AlertLeakIPs,
		SubDailyPullLimit: st.SubDailyPullLimit, AutoBan: st.AutoBan, AutoBanHits: st.AutoBanHits, AutoBanMinutes: st.AutoBanMinutes, BlockReport: st.BlockReport,
		UpdatedAt: st.UpdatedAt,
	}
}

func settingsAudit(st model.Settings) map[string]any {
	return map[string]any{
		"mode": st.Mode, "sub_ip_per_minute": st.SubIPPerMinute, "block_datacenter": st.BlockDatacenter, "block_scanner": st.BlockScanner,
		"score_observe": st.ScoreObserve, "score_honeypot": st.ScoreHoneypot, "score_block": st.ScoreBlock,
		"site_ip_per_minute": st.SiteIPPerMinute, "site_block_datacenter": st.SiteBlockDatacenter, "site_block_scanner": st.SiteBlockScanner, "site_challenge": st.SiteChallenge, "site_require_ipv4": st.SiteRequireIPv4, "sub_enum_limit": st.SubEnumLimit, "sub_watermark": st.SubWatermark, "insider_group_sni": st.InsiderGroupSNI,
		"alert_hits_per_hour": st.AlertHitsPerHour, "alert_leak_ips": st.AlertLeakIPs,
		"sub_daily_pull_limit": st.SubDailyPullLimit, "auto_ban": st.AutoBan, "auto_ban_hits": st.AutoBanHits, "auto_ban_minutes": st.AutoBanMinutes, "block_report": st.BlockReport,
	}
}

// scoreOrderProblem 要求启用的几档线从低到高：观察 <= 蜜罐 <= 拦截，否则低的那档永远轮不到。
func scoreOrderProblem(observe, honeypot, block int) string {
	if observe > 0 && honeypot > 0 && observe > honeypot {
		return "观察线不能高于蜜罐线"
	}
	if honeypot > 0 && block > 0 && honeypot > block {
		return "蜜罐线不能高于拦截线"
	}
	if observe > 0 && block > 0 && observe > block {
		return "观察线不能高于拦截线"
	}
	return ""
}

// Event 是一条被拦或本应被拦的请求。
type Event struct {
	ID        uuid.UUID
	RequestID *string
	At        time.Time
	Scope     string
	Verdict   string
	Reason    string
	IP        string
	UserAgent string
	TokenHash string
	Detail    string
	// UserID / Email 是令牌主人（按令牌哈希反查，含已吊销的凭据）；没带令牌、认不出或反查失败时为空
	UserID *uuid.UUID
	Email  string
}

// EventFilter 是事件列表的筛选。
type EventFilter struct {
	Scope, Verdict, IP string
	Limit, Offset      int
}

// ListEvents 分页列事件。
func (s *Service) ListEvents(ctx context.Context, f EventFilter) ([]Event, int64, error) {
	rows, total, err := s.repo.ListEvents(ctx, repo.EventFilter{Scope: f.Scope, Verdict: f.Verdict, IP: f.IP, Limit: f.Limit, Offset: f.Offset})
	if err != nil {
		return nil, 0, err
	}
	out := make([]Event, 0, len(rows))
	for _, e := range rows {
		out = append(out, Event{ID: e.ID, RequestID: e.RequestID, At: e.At, Scope: e.Scope, Verdict: e.Verdict, Reason: e.Reason, IP: e.IP, UserAgent: e.UserAgent, TokenHash: e.TokenHash, Detail: e.Detail})
	}
	s.fillOwners(ctx, out)
	return out, total, nil
}

// Totals 是一个范围在统计窗口里的合计。
type Totals struct {
	Pass, WouldBlock, Blocked, Observe, WouldHoneypot, Honeypot, Challenged int64
}

// TrendPoint 是一个小时的合计。
type TrendPoint struct {
	Hour                                                                    time.Time
	Pass, WouldBlock, Blocked, Observe, WouldHoneypot, Honeypot, Challenged int64
}

// ScopeStats 是一个范围的统计。
type ScopeStats struct {
	Totals  Totals
	Trend   []TrendPoint
	Reasons map[string]int64 // 拦截与本应拦截的原因分布
}

// Overview 是防御总览：模式、各范围的统计。
type Overview struct {
	Mode  string
	Hours int
	Scope map[string]ScopeStats
}

// windowStart 是「最近 hours 小时」窗口的起点：往回推满 hours 小时再落到整点，
// 窗口一定盖住最近 hours×60 分钟（整点刚过时也看得到上一小时末尾）。两个总览共用这一个口径。
func windowStart(now time.Time, hours int) time.Time {
	return now.Add(-time.Duration(hours) * time.Hour).Truncate(time.Hour)
}

// Overview 读最近 hours 小时的统计（含当前尚未落库的内存计数），口径见 windowStart。
func (s *Service) Overview(ctx context.Context, hours int) (Overview, error) {
	if hours < 1 || hours > 24*30 {
		return Overview{}, errs.Invalid(map[string]string{"hours": "填 1 到 720"})
	}
	st, err := s.repo.GetSettings(ctx)
	if err != nil {
		return Overview{}, err
	}
	now := s.clock()
	since := windowStart(now, hours)
	rows, err := s.repo.HourlySince(ctx, since)
	if err != nil {
		return Overview{}, err
	}
	// 还没落库的内存计数也算进去，刚发生的拦截马上能在看板上看到
	s.mu.Lock()
	for k, n := range s.counters {
		if t := time.Unix(k.hour, 0); !t.Before(since) {
			rows = append(rows, model.Hourly{Hour: t, Scope: k.scope, Verdict: k.verdict, Reason: k.reason, N: n})
		}
	}
	s.mu.Unlock()
	out := Overview{Mode: st.Mode, Hours: hours, Scope: map[string]ScopeStats{}}
	byHour := map[string]map[int64]*TrendPoint{}
	for _, sc := range []string{ScopeSubscription, ScopeSite} {
		out.Scope[sc] = ScopeStats{Reasons: map[string]int64{}}
		byHour[sc] = map[int64]*TrendPoint{}
	}
	for _, r := range rows {
		ss, ok := out.Scope[r.Scope]
		if !ok {
			continue
		}
		pt := byHour[r.Scope][r.Hour.Unix()]
		if pt == nil {
			pt = &TrendPoint{Hour: r.Hour}
			byHour[r.Scope][r.Hour.Unix()] = pt
		}
		switch r.Verdict {
		case VerdictPass:
			ss.Totals.Pass += r.N
			pt.Pass += r.N
		case VerdictWouldBlock:
			ss.Totals.WouldBlock += r.N
			pt.WouldBlock += r.N
			ss.Reasons[r.Reason] += r.N
		case VerdictBlocked:
			ss.Totals.Blocked += r.N
			pt.Blocked += r.N
			ss.Reasons[r.Reason] += r.N
		case VerdictObserve:
			ss.Totals.Observe += r.N
			pt.Observe += r.N
			ss.Reasons[r.Reason] += r.N
		case VerdictWouldHoneypot:
			ss.Totals.WouldHoneypot += r.N
			pt.WouldHoneypot += r.N
			ss.Reasons[r.Reason] += r.N
		case VerdictHoneypot:
			ss.Totals.Honeypot += r.N
			pt.Honeypot += r.N
			ss.Reasons[r.Reason] += r.N
		case VerdictChallenged:
			ss.Totals.Challenged += r.N
			pt.Challenged += r.N
			ss.Reasons[r.Reason] += r.N
		}
		out.Scope[r.Scope] = ss
	}
	for sc, ss := range out.Scope {
		// 趋势按整点补零，图上没有断档：从起点那一小时排到当前小时，共 hours+1 根，首尾两根是不满一小时的部分
		for h := since; !h.After(now.Truncate(time.Hour)); h = h.Add(time.Hour) {
			if pt := byHour[sc][h.Unix()]; pt != nil {
				ss.Trend = append(ss.Trend, *pt)
			} else {
				ss.Trend = append(ss.Trend, TrendPoint{Hour: h})
			}
		}
		out.Scope[sc] = ss
	}
	return out, nil
}

// MissingPorts 返回还没注入的必需端口名（见 panel-architecture.md）：来源网络分类漏接，两个按来源网络的开关会悄悄不生效。
// 节点防御的 DefenseNodes、DefenseSealer 也必需（迁入前 node 的 ECHSealer 同样必需）；告警发送端与登录佐证是可选的，没装配时只是不发、不佐证。
func (s *Service) MissingPorts() []string {
	var missing []string
	if s.class == nil {
		missing = append(missing, "IPClassifier")
	}
	if s.retention == nil {
		missing = append(missing, "RetentionSource")
	}
	if s.alerter == nil {
		missing = append(missing, "Alerter")
	}
	if s.fetches == nil {
		missing = append(missing, "FetchSource")
	}
	if s.challenger == nil {
		missing = append(missing, "Challenger")
	}
	if s.behavior == nil {
		missing = append(missing, "BehaviorSource")
	}
	if s.dir == nil {
		missing = append(missing, "UserDirectory")
	}
	if s.auditRules == nil {
		missing = append(missing, "AuditRuleSource")
	}
	if s.actions == nil {
		missing = append(missing, "AccountActions")
	}
	if s.nodes == nil {
		missing = append(missing, "DefenseNodes")
	}
	if s.sealer == nil {
		missing = append(missing, "DefenseSealer")
	}
	if s.rotator == nil {
		missing = append(missing, "NodeIdentityRotator")
	}
	if s.switches == nil {
		missing = append(missing, "SwitchReader")
	}
	return missing
}
