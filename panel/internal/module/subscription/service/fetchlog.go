package service

import (
	"context"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 拉取日志的结果（与迁移 00017 的 CHECK 一致）。
const (
	FetchOK          = "ok"
	FetchExpired     = "expired"
	FetchRateLimited = "rate_limited"
	FetchError       = "error"
	FetchNotFound    = "not_found"
	// FetchRevoked 是凭据已吊销、过了宽限期后旧链接仍被拉取（带凭据与订阅，对外照旧伪装 404；迁移 00100）。
	FetchRevoked = "revoked"
	// FetchImportClosed 是订阅导入限时开着、导入窗口关着时第三方客户端来拉（带凭据与订阅，对外伪装 404；迁移 00221）。
	FetchImportClosed = "import_closed"
	// FetchPaused 是暂停中的订阅被拉取，回了暂停提示节点（迁移 00222）。
	FetchPaused = "paused"
)

// FetchViaDoH 写在拉取日志 format 列：这一行是私有 DoH 的认证失败，不是订阅拉取（迁移 00177）。
// DoH 与拉取共用认证与留痕，不标出来就分不清（11-29 两次因此误判空 UA 拒收）。拉取的这几种失败行 format 为空。
const FetchViaDoH render.Format = "doh"

const (

	// failureSampleWindow 与 failureSamplesPerWindow：未认证失败每分钟最多落 60 行，同一来源每分钟最多 1 行。
	// 后台仍能看到「有人在扫、从哪些来源扫」，写入量与扫描速度脱钩。
	failureSampleWindow     = time.Minute
	failureSamplesPerWindow = 60

	// revokedSampleWindow 与 revokedSamplesPerWindow：旧链接拉取每个（凭据，来源）每小时最多 1 行，全局每小时最多 500 行。
	revokedSampleWindow     = time.Hour
	revokedSamplesPerWindow = 500

	// fetchLogAAD 是封存拉取日志里 IP、UA 的附加数据：与审计、订阅凭据的密文隔开，互换密文解不开。
	fetchLogAAD = "sub-fetch-log"
	// maxUAFamily 是 ua_family 列的长度上限（迁移 CHECK）。
	maxUAFamily = 32
	// fetchLogWriteTimeout 是客户端断开后仍写完一条拉取日志的时限（一条 INSERT）。
	fetchLogWriteTimeout = 3 * time.Second
)

// fetchEntry 是一条要记的拉取。未认证失败的 credID、subID 为 nil。
type fetchEntry struct {
	credID    *uuid.UUID
	subID     *uuid.UUID
	result    string
	format    render.Format
	family    string
	nodeCount int
	bytesSent int
}

// with 返回改了结果与计数的副本。
func (e fetchEntry) with(result string, nodeCount, bytesSent int) fetchEntry {
	e.result, e.nodeCount, e.bytesSent = result, nodeCount, bytesSent
	return e
}

// fetchLogRow 把一条拉取转成日志行：来源 IP 与 UA 从 ctx 取，存 HMAC（关联用）与封存的原文（后台查看用）。
// 封存失败只少存密文，不让整条日志写不进去。
func (s *Service) fetchLogRow(ctx context.Context, d *Delivery, e fetchEntry) *model.FetchLog {
	meta := reqmeta.From(ctx)
	row := &model.FetchLog{
		CredentialID:   e.credID,
		SubscriptionID: e.subID,
		UAFamily:       cleanFamily(e.family),
		Result:         e.result,
		NodeCount:      e.nodeCount,
		BytesSent:      e.bytesSent,
		Ops:            meta.Ops,
	}
	if e.format != "" {
		f := string(e.format)
		// 两种小火箭导入共用现有拉取日志分类，配置格式仅用于渲染。
		if e.format == render.FormatShadowrocketConfig {
			f = string(render.FormatShadowrocket)
		}
		row.Format = &f
	}
	if meta.RequestID != "" {
		rid := meta.RequestID
		row.RequestID = &rid
	}
	row.IPHash, row.IPEnc = s.protect(d, meta.IP)
	row.UAHash, row.UAEnc = s.protect(d, meta.UserAgent)
	return row
}

// protect 返回一条来源信息的 HMAC 与封存密文；空串两样都不存。
func (s *Service) protect(d *Delivery, v string) (hash, sealed []byte) {
	if v == "" {
		return nil, nil
	}
	hash = d.Hasher.HMAC(crypto.InfoHMACSubAudit, []byte(v))
	if s.sealer != nil {
		if out, err := s.sealer.Seal([]byte(v), []byte(fetchLogAAD)); err == nil {
			sealed = out
		}
	}
	return hash, sealed
}

// cleanFamily 让客户端家族满足列约束（1–32 字）。
func cleanFamily(f string) string {
	if f == "" {
		return "unknown"
	}
	if utf8.RuneCountInString(f) > maxUAFamily {
		return string([]rune(f)[:maxUAFamily])
	}
	return f
}

// logFetch 尽力追加一条拉取日志（自己的语句，不在调用方事务里）；失败只记警告，不影响响应。
// 写入与请求的取消脱钩、只留 fetchLogWriteTimeout：扫描器与旧链接拉取多是发完就断，最该留证的正是这些行。
func (s *Service) logFetch(ctx context.Context, d *Delivery, e fetchEntry) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchLogWriteTimeout)
	defer cancel()
	if err := s.repo.InsertFetchLog(wctx, s.fetchLogRow(ctx, d, e)); err != nil {
		plog.From(ctx).Warn("订阅拉取日志写入失败", zap.String("result", e.result), zap.Error(err))
	}
}

// recordFetch 在一个事务里记下一次成功（或过期提示）拉取：凭据的拉取次数与时间、拉取日志。
func (s *Service) recordFetch(ctx context.Context, d *Delivery, e fetchEntry) error {
	return s.tx.Do(ctx, func(ctx context.Context) error {
		// 运维拉取不改凭据的「最近拉取」（那是给用户与后台看的用户行为）
		if e.credID != nil && !reqmeta.From(ctx).Ops {
			if err := s.repo.TouchCredential(ctx, *e.credID, s.clock()); err != nil {
				return subErr(err)
			}
		}
		return subErr(s.repo.InsertFetchLog(ctx, s.fetchLogRow(ctx, d, e)))
	})
}

// recordUnauthenticated 记一次未认证失败（前缀或令牌不对、凭据失效、订阅已停用、主人停用）。
// 这类请求几乎全是扫描器：按来源（IP 的 HMAC）采样落库，其余只计数；窗口切换时把上一窗口没落库的次数打一条汇总日志。
// 采样状态放在进程内：部署是单实例，采样只为削减扫描带来的写入，不需要跨进程精确，也不给扫描流量再加一次 Redis 往返。
// via 是请求入口：拉取传空，私有 DoH 传 FetchViaDoH。
func (s *Service) recordUnauthenticated(ctx context.Context, d *Delivery, family string, via render.Format) {
	source := ""
	if ip := reqmeta.From(ctx).IP; ip != "" {
		source = string(d.Hasher.HMAC(crypto.InfoHMACSubAudit, []byte(ip)))
	}
	admit, dropped := s.failures.admit(source)
	if dropped > 0 {
		plog.From(ctx).Warn("订阅未认证失败超出采样额度，上一窗口未落库", zap.Int64("dropped", dropped))
	}
	if admit {
		s.logFetch(ctx, d, fetchEntry{result: FetchNotFound, family: family, format: via})
	}
}

// recordRevoked 记一条旧链接被拉取：凭据已吊销且过了宽限期。带上凭据与订阅，归因到是谁的旧链接；
// 同一个（凭据，来源）每小时只记一次，全局每小时有上限，旧链接被扫描器刷不满日志。对外响应不变（调用方仍回拒绝）。
func (s *Service) recordRevoked(ctx context.Context, d *Delivery, row repo.PullRow, family string, via render.Format) {
	s.recordSampled(ctx, d, row, family, via, FetchRevoked)
}

// recordImportClosed 记一条导入窗口关着时的拉取（订阅导入限时）；采样与 recordRevoked 同一套（同一凭据同一来源每小时一次）。
func (s *Service) recordImportClosed(ctx context.Context, d *Delivery, row repo.PullRow, family string, format render.Format) {
	s.recordSampled(ctx, d, row, family, format, FetchImportClosed)
}

func (s *Service) recordSampled(ctx context.Context, d *Delivery, row repo.PullRow, family string, via render.Format, result string) {
	key := result + "|" + row.CredentialID.String()
	if ip := reqmeta.From(ctx).IP; ip != "" {
		key += "|" + string(d.Hasher.HMAC(crypto.InfoHMACSubAudit, []byte(ip)))
	}
	admit, dropped := s.revoked.admit(key)
	if dropped > 0 {
		plog.From(ctx).Warn("旧链接或导入已关的拉取超出采样额度，上一窗口未落库", zap.Int64("dropped", dropped))
	}
	if admit {
		s.logFetch(ctx, d, fetchEntry{credID: &row.CredentialID, subID: &row.SubscriptionID, result: result, family: family, format: via})
	}
}

// UseRetention 接上数据保留设置（启动装配时调用，不并发安全）。
func (s *Service) UseRetention(src settingssvc.RetentionSource) { s.retention = src }

// PurgeFetchLogs 删一批超过保留期（数据保留设置的 fetch_log_days，缺省 31 天）的拉取日志（最多 limit 行），返回删除行数。
// 由保留期任务经 jobs.PurgeInBatches 分批调用。拉取日志只追加，删除只经库函数（库里另有 7 天的下限）。
func (s *Service) PurgeFetchLogs(ctx context.Context, limit int) (int64, error) {
	r, err := settingssvc.ReadRetention(ctx, s.retention)
	if err != nil {
		return 0, err
	}
	n, err := s.repo.PurgeFetchLogs(ctx, s.clock().AddDate(0, 0, -r.Get(settingssvc.RetentionFetchLog)), limit)
	if err != nil {
		return 0, subErr(err)
	}
	return n, nil
}

// PurgeUsageDaily 删一批超过保留期（数据保留设置的 traffic_rollup_days，缺省 400 天）的每订阅每天用量（最多 limit 行）。
// 读它的最远是用户端流量历史与报表（都远短于 90 天，设置下限）；本周期已用量记在订阅配额上，不靠它。
func (s *Service) PurgeUsageDaily(ctx context.Context, limit int) (int64, error) {
	r, err := settingssvc.ReadRetention(ctx, s.retention)
	if err != nil {
		return 0, err
	}
	n, err := s.repo.PurgeUsageDaily(ctx, s.clock().AddDate(0, 0, -r.Get(settingssvc.RetentionTrafficRollup)), limit)
	if err != nil {
		return 0, subErr(err)
	}
	return n, nil
}

// failureSampler 决定哪些未认证失败落库。窗口内记过的来源只存 HMAC，条目数不超过每窗口额度，窗口切换时整体清空。
type failureSampler struct {
	mu        sync.Mutex
	window    time.Duration
	perWindow int
	now       func() time.Time

	start    time.Time
	seen     map[string]struct{}
	admitted int
	dropped  int64
}

// newFailureSampler 构造采样器。
func newFailureSampler(window time.Duration, perWindow int) *failureSampler {
	return &failureSampler{window: window, perWindow: perWindow, now: time.Now,
		seen: make(map[string]struct{}, perWindow)}
}

// admit 返回这次是否落库，以及刚结束的窗口里没落库的次数（只在窗口切换时非零）。采样器为 nil 时一律落库。
func (f *failureSampler) admit(source string) (bool, int64) {
	if f == nil {
		return true, 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var rolled int64
	now := f.now()
	if now.Before(f.start) || now.Sub(f.start) >= f.window {
		rolled = f.dropped
		f.start, f.admitted, f.dropped = now, 0, 0
		clear(f.seen)
	}
	if _, dup := f.seen[source]; dup || f.admitted >= f.perWindow {
		f.dropped++
		return false, rolled
	}
	f.seen[source] = struct{}{}
	f.admitted++
	return true, rolled
}
