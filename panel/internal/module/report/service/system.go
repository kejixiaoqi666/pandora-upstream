package service

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"

	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
	"github.com/aegispanel/aegis/internal/pkg/dbbackup"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 备份判定。
const (
	backupStaleAfter = 3 * time.Hour // 每小时一次（xiaobai 2026-12-19 定），超过 3 小时没有新备份就是连着两次没出来，多半是定时器坏了
	backupRecent     = 14            // 系统状态页列出最新 14 份，看大小的走势
	probeTimeout     = 5 * time.Second
)

// offsiteConfigPaths 是异地备份（WebDAV）配置的位置，任一在就算配了：pandora backup webdav-upload 读 backup-webdav.json，备份脚本见它在才上传；
// backup-offsite.env 是备份脚本的远端钩子（PANDORA_BACKUP_REMOTE_HOOK，/opt/pandora/offsite/upload-webdav.sh，传到 123 网盘 WebDAV）读的凭据文件。单测可替换。
var offsiteConfigPaths = []string{dbbackup.DefaultWebDAVConfigPath, "/etc/pandora/backup-offsite.env"}

// 异地上传的结果由 backup-postgres.sh 记成备份目录里两个空文件的修改时间（面板只能列目录、读不了 0600 的文件内容）：
// 传成功 touch .offsite-ok，传失败 touch .offsite-failed。
const (
	offsiteOKMarker     = ".offsite-ok"
	offsiteFailedMarker = ".offsite-failed"
	// offsiteStaleAfter 是配了异地以后多久没有一次传成就算出了问题（每天备份一次，即连续三天）
	offsiteStaleAfter = 72 * time.Hour
	// spaceShortMarker：备份脚本按上一份估这一次的大小，备份目录空闲不到估值的 1.5 倍就不开始、touch 它
	spaceShortMarker = ".space-short"
	// fullSpaceShortMarker：全量（full/）空间不足没做时 touch 的标记，下一次全量做成或每周全量的开关关掉时删掉。
	// 和核心备份的分开，免得全量没空间时说成核心备份没开始
	fullSpaceShortMarker = ".full-space-short"
	// 最新一份比上一份大三成以上算突然变大；涨的量还要过 sizeJumpMinBytes，刚装好的小库每天涨几十 KB 不报
	sizeJumpPercent  = 30
	sizeJumpMinBytes = 8 << 20
)

// SystemStatus 逐项探测数据库、Redis、节点、支付回调、邮件与 Telegram 投递、实时推送、备份。
// 任何一项失败只把那一项标成 down / unknown，不让整个接口报错：系统状态页恰恰要在部分组件坏掉时还能打开。
func (s *Service) SystemStatus(ctx context.Context) (SystemStatus, error) {
	st, err := cached(ctx, s, "report:v1:system:status", func(ctx context.Context) (SystemStatus, error) {
		return s.loadSystemStatus(ctx)
	})
	if err == nil && s.diagnostics != nil {
		st.Version, st.Commit = s.diagnostics.BuildInfo()
	}
	return st, err
}

func (s *Service) loadSystemStatus(ctx context.Context) (SystemStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	now := s.now()

	backup := s.probeBackup(now)

	var db *DatabaseStats
	dbMetrics := map[string]any{}
	databaseError := ""
	st, err := s.repo.DatabaseStats(ctx)
	if err != nil {
		databaseError = "读取数据库状态失败"
		// 管理员离开页面、请求被取消不是读失败，不记 warn；探测自己超时照记
		if !errs.IsCanceled(ctx, err) {
			plog.From(ctx).Warn("读取数据库统计失败", zap.Error(err))
		}
	} else {
		db = &DatabaseStats{
			SizeBytes:      st.SizeBytes,
			Connections:    st.Connections,
			MaxConnections: st.MaxConnections,
		}
		dbMetrics["size_bytes"] = st.SizeBytes
		dbMetrics["connections"] = st.Connections
		dbMetrics["max_connections"] = st.MaxConnections
	}

	components := s.buildComponents(ctx, now, db, dbMetrics, backup)

	state := StateOK
	for _, c := range components {
		if c.State == StateWarn || c.State == StateDown {
			state = "degraded"
			break
		}
	}

	return SystemStatus{
		Backup:        backup,
		Database:      db,
		DatabaseError: databaseError,
		State:         state,
		Components:    components,
	}, nil
}

// buildComponents 按固定顺序探测 17 个组件。
func (s *Service) buildComponents(ctx context.Context, now time.Time, db *DatabaseStats, dbMetrics map[string]any, backup BackupStatus) []Component {
	out := make([]Component, 0, 17)

	start := time.Now()
	pingErr := s.repo.Ping(ctx)
	out = append(out, postgresComponent(pingErr, time.Since(start), db, dbMetrics))

	rc := Component{Key: "redis", State: StateUnknown, Metrics: map[string]any{}}
	if s.deps.Redis != nil {
		start = time.Now()
		if err := s.deps.Redis.Ping(ctx); err != nil {
			rc.State, rc.Message = StateDown, "Redis 不可达"
		} else {
			rc.State, rc.LatencyMS = StateOK, millis(time.Since(start))
		}
	}
	if s.deps.Fallbacks != nil {
		markFallback(&rc, now, "Redis 不可用，限流降级放行过", s.deps.Fallbacks.RateLimitFallbacks)
	}
	out = append(out, rc)

	out = append(out, s.nodeFabricComponent(ctx, now))
	out = append(out, s.paymentCallbacksComponent(ctx, now), s.paymentChannelsComponent(now))

	mail, telegram := s.mailTelegramComponents(ctx, now)
	out = append(out, mail, telegram)

	sse := Component{
		Key:     "sse",
		State:   StateUnknown,
		Metrics: map[string]any{},
		Message: "实时推送未启用",
	}
	if s.streams != nil {
		sse = Component{
			Key:     "sse",
			State:   StateOK,
			Metrics: map[string]any{"connections": s.streams.Count()},
		}
		if !s.streams.Live() {
			sse.State = StateWarn
			sse.Message = "实时广播订阅中断，正在重连"
		}
	}
	if s.deps.Fallbacks != nil {
		markFallback(&sse, now, "实时推送没发出去过（Redis 不可用）", s.deps.Fallbacks.PublishFailures)
	}
	out = append(out, sse)

	out = append(out, backupComponent(backup))

	// 运维看板类：磁盘、后台作业、订阅拉取、对外证书（system_extra.go）
	out = append(out, s.diskComponent(), s.jobsComponent(ctx, now), s.queuesComponent(ctx), s.pullComponent(ctx, now), s.certComponent(ctx, now), s.accessComponent(ctx), s.geoDBComponent(now))

	// 没有报错、只是生意停了（system_business.go）
	out = append(out, s.businessComponent(ctx, now))

	return out
}

// fallbackWindow 内有过降级，系统状态把对应一项标成 warn；更早的只是历史，不再告警。
const fallbackWindow = 10 * time.Minute

// markFallback 在近 fallbackWindow 内有降级时给组件补一句说明，正常的改成 warn（down、unknown 保持原状）。
// 计数只是本进程（serve）的：worker 里没发出去的推送不在这里。
func markFallback(c *Component, now time.Time, what string, stats func() (int64, time.Time)) {
	n, last := stats()
	if n == 0 || last.IsZero() || now.Sub(last) > fallbackWindow {
		return
	}
	msg := fmt.Sprintf("近 %d 分钟内%s，本进程累计 %d 次", int(fallbackWindow.Minutes()), what, n)
	if c.Message != "" {
		msg = c.Message + "；" + msg
	}
	c.Message = msg
	if c.State == StateOK {
		c.State = StateWarn
	}
}

// postgresComponent 连不上为 down；连得上但统计没读到为 warn、metrics 空；都好为 ok、三项齐全。
func postgresComponent(pingErr error, latency time.Duration, db *DatabaseStats, dbMetrics map[string]any) Component {
	pg := Component{Key: "postgres", State: StateOK, Metrics: map[string]any{}}
	if pingErr != nil {
		pg.State, pg.Message = StateDown, "数据库不可达"
		return pg
	}
	pg.LatencyMS = millis(latency)
	if db == nil {
		pg.State, pg.Message = StateWarn, "数据库可以连通，但体积与连接数统计读取失败"
		return pg
	}
	pg.Metrics["size_bytes"] = dbMetrics["size_bytes"]
	pg.Metrics["connections"] = dbMetrics["connections"]
	pg.Metrics["max_connections"] = dbMetrics["max_connections"]
	return pg
}

// nodeFabricComponent 有节点不在线或配置落后为 warn；读不到为 unknown。
func (s *Service) nodeFabricComponent(ctx context.Context, now time.Time) Component {
	c := Component{Key: "node_fabric", State: StateUnknown, Metrics: map[string]any{}}
	nodes, err := s.deps.Nodes.ReportNodeCounts(ctx, now)
	if err != nil {
		return c
	}
	lagging, err := s.deps.Nodes.ConfigLaggingCount(ctx)
	if err != nil {
		return c
	}
	c.Metrics = map[string]any{
		"total":          nodes.Total,
		"online":         nodes.Online,
		"config_lagging": lagging,
	}
	c.State = StateOK
	if nodes.Online < nodes.Total || lagging > 0 {
		c.State = StateWarn
	}
	return c
}

// paymentCallbacksComponent 有收到一分钟还没处理的回调为 warn。
func (s *Service) paymentCallbacksComponent(ctx context.Context, now time.Time) Component {
	c := Component{Key: "payment_callbacks", State: StateUnknown, Metrics: map[string]any{}}
	pending, err := s.deps.Payments.StuckCallbackCount(ctx, now.Add(-time.Minute))
	if err != nil {
		return c
	}
	c.Metrics = map[string]any{"pending": pending}
	c.State = StateOK
	if pending > 0 {
		c.State = StateWarn
	}
	return c
}

// mailTelegramComponents 一次读两个渠道的投递计数。
func (s *Service) mailTelegramComponents(ctx context.Context, now time.Time) (Component, Component) {
	mail := Component{Key: "mail", State: StateUnknown, Metrics: map[string]any{}}
	telegram := Component{Key: "telegram", State: StateUnknown, Metrics: map[string]any{}}
	channels, err := s.deps.Notices.DeliveryCountsByChannel(ctx, now)
	if err != nil {
		return mail, telegram
	}
	mail = deliveryChannelComponent("mail", "email", channels, now)
	telegram = deliveryChannelComponent("telegram", "telegram", channels, now)
	return mail, telegram
}

// 非营销通知最老一条排了这么久：告警 / 判不可用（重试退避合计约 15 分钟，再久就是派发停了或发信一直失败）。
const (
	deliveryWarnWait = 30 * time.Minute
	deliveryDownWait = 2 * time.Hour
)

// deliveryChannelComponent 非营销通知最老一条排了 2 小时为 down、30 分钟为 warn，有正在重试的为 warn；
// failed_total、failed_24h 只展示不参与判定（地址写错的永久失败也在里面）；渠道从没投递过为 ok、计数全 0、等待与耗时为 null。
func deliveryChannelComponent(key, channel string, channels map[string]notifysvc.ChannelDeliveryCounts, now time.Time) Component {
	d := channels[channel]
	c := Component{
		Key:   key,
		State: StateOK,
		Metrics: map[string]any{
			"queued":              d.Queued,
			"retrying":            d.Retrying,
			"failed_total":        d.Failed,
			"failed_24h":          d.Failed24h,
			"sent_24h":            d.Sent24h,
			"oldest_wait_minutes": nil,
			"sent_p50_seconds":    roundSeconds(d.SentP50),
			"sent_p95_seconds":    roundSeconds(d.SentP95),
		},
	}
	var wait time.Duration
	if d.OldestQueuedAt != nil {
		wait = max(0, now.Sub(*d.OldestQueuedAt))
		c.Metrics["oldest_wait_minutes"] = int(wait / time.Minute)
	}
	switch {
	case wait >= deliveryDownWait:
		c.State, c.Message = StateDown, fmt.Sprintf("最老一条通知已排队 %d 分钟没发出去，检查 worker 与发信设置", int(wait/time.Minute))
	case wait >= deliveryWarnWait:
		c.State, c.Message = StateWarn, fmt.Sprintf("最老一条通知已排队 %d 分钟", int(wait/time.Minute))
	case d.Retrying > 0:
		c.State = StateWarn
	}
	return c
}

// roundSeconds 把秒数取整；nil 原样（JSON 里是 null）。
func roundSeconds(v *float64) any {
	if v == nil {
		return nil
	}
	return int64(math.Round(*v))
}

// millis 把耗时换成毫秒（保留微秒精度）。
func millis(d time.Duration) *float64 {
	v := float64(d.Microseconds()) / 1000
	return &v
}

// probeBackup 直接看备份目录文件系统。
func (s *Service) probeBackup(now time.Time) BackupStatus {
	dir := s.opt.BackupDir
	st := BackupStatus{Dir: dir}

	if dir == "" {
		st.Readable = false
		st.Message = "没有配置备份目录（backup.dir）。"
		return st
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		st.Readable = false
		st.Message = "面板读不到备份目录（" + dir + "）。可能是权限或 systemd 沙箱限制，不代表备份没在跑；用 systemctl status pandora-backup.service 直接确认。"
		return st
	}
	st.Readable = true

	checksums := map[string]bool{}
	seals := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".sha256") {
			checksums[strings.TrimSuffix(name, ".sha256")] = true
		}
		if strings.HasSuffix(name, ".seal") {
			seals[strings.TrimSuffix(name, ".seal")] = true
		}
	}

	files := []BackupFile{}
	var total int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".dump.age") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		total += info.Size()
		files = append(files, BackupFile{
			Name:        e.Name(),
			Size:        info.Size(),
			ModTime:     info.ModTime(),
			HasChecksum: checksums[e.Name()],
			HasSeal:     seals[e.Name()],
		})
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].ModTime.After(files[j].ModTime)
	})

	st.Count = len(files)
	st.TotalBytes = total

	var missingChecksum, missingSeal int
	if len(files) > 0 {
		for _, f := range files {
			if !f.HasChecksum {
				missingChecksum++
			}
			if !f.HasSeal {
				missingSeal++
			}
		}
		st.MissingChecksum = &missingChecksum
		st.MissingSeal = &missingSeal
	}

	// 顶层只有每天的核心备份（全量在 full/、升级前备份在 pre-upgrade/，都是 root 独占的子目录，面板不列）
	var latest, previous *BackupFile
	for i := range files {
		if !files[i].HasChecksum || !files[i].HasSeal {
			continue
		}
		if latest == nil {
			latest = &files[i]
		} else {
			previous = &files[i]
			break
		}
	}
	if latest != nil {
		st.Latest = latest
		ageH := max(0, int(now.Sub(latest.ModTime).Hours())) // 文件时间比面板时钟还新时按 0 算
		st.LatestAgeHours = &ageH
		st.Stale = now.Sub(latest.ModTime) > backupStaleAfter
	} else {
		st.Stale = true
	}
	if latest != nil && previous != nil && previous.Size > 0 &&
		latest.Size-previous.Size >= sizeJumpMinBytes && latest.Size*100 > previous.Size*(100+sizeJumpPercent) {
		st.SizeJump = fmt.Sprintf("最新一份备份比上一份大了 %d%%（%s → %s）。看看是不是哪张表突然变大了（后台「设置 › 数据保留」列出各类占用）",
			(latest.Size-previous.Size)*100/previous.Size, mb(previous.Size), mb(latest.Size))
	}
	var short []string
	if fi, err := os.Stat(filepath.Join(dir, spaceShortMarker)); err == nil && (latest == nil || fi.ModTime().After(latest.ModTime)) {
		short = append(short, "最近一次备份没有开始：备份目录的空闲空间不到预估大小的 1.5 倍（"+
			fi.ModTime().UTC().Format("2006-01-02 15:04")+" UTC）。腾出空间后手动跑一次 backup-postgres.sh")
	}
	if fi, err := os.Stat(filepath.Join(dir, fullSpaceShortMarker)); err == nil {
		short = append(short, "每周全量备份没有做：full/ 的空闲空间不到预估大小的 1.5 倍（"+
			fi.ModTime().UTC().Format("2006-01-02 15:04")+" UTC），每天的核心备份不受影响。腾出空间后手动跑一次 backup-postgres.sh --full")
	}
	st.SpaceShort = strings.Join(short, "；")

	st.Recent = files[:min(backupRecent, len(files))]

	probeOffsite(&st, dir, now)
	return st
}

// probeOffsite 看异地备份：没配是正常状态，不算问题。配了时，从「配上的时刻」（配置文件的修改时间）与最近一次传成里
// 取较晚的一个，超过 offsiteStaleAfter 还没有新的一次传成就算出了问题，按有没有失败记录分成两种说法。
func probeOffsite(st *BackupStatus, dir string, now time.Time) {
	var since time.Time
	for _, p := range offsiteConfigPaths {
		if fi, err := os.Stat(p); err == nil {
			st.OffsiteConfigured = true
			if since.IsZero() || fi.ModTime().Before(since) {
				since = fi.ModTime()
			}
		}
	}
	markerTime := func(name string) time.Time {
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return fi.ModTime()
		}
		return time.Time{}
	}
	lastOK, lastFailed := markerTime(offsiteOKMarker), markerTime(offsiteFailedMarker)
	if !lastOK.IsZero() {
		st.OffsiteLastOK = &lastOK
	}
	if !st.OffsiteConfigured {
		return
	}
	from := since
	if lastOK.After(from) {
		from = lastOK
	}
	if now.Sub(from) <= offsiteStaleAfter {
		return
	}
	days := int(now.Sub(from).Hours() / 24)
	okText := "还没有成功过"
	if !lastOK.IsZero() {
		okText = "上次传成在 " + lastOK.UTC().Format("2006-01-02 15:04") + "（UTC）"
	}
	if lastFailed.After(from) {
		st.OffsiteProblem = fmt.Sprintf("异地备份连续 %d 天没传成：%s，之后每次都失败。看 journalctl -u pandora-backup.service", days, okText)
		return
	}
	st.OffsiteProblem = fmt.Sprintf("异地备份停了：配了异地，但 %d 天没有上传（%s）。看备份定时器与 deploy.env 里的远端设置", days, okText)
}

func mb(n int64) string { return fmt.Sprintf("%.1f MB", float64(n)/1e6) }

// backupComponent 由备份目录探测结果派生 backup 组件。
func backupComponent(backup BackupStatus) Component {
	bk := Component{Key: "backup", State: StateUnknown, Metrics: map[string]any{}}
	if !backup.Readable {
		if backup.Message != "" {
			bk.Message = backup.Message
		}
		return bk
	}

	var age any
	if backup.LatestAgeHours != nil {
		age = *backup.LatestAgeHours
	}
	missing := 0
	if backup.MissingChecksum != nil {
		missing = *backup.MissingChecksum
	}
	unsealed := 0
	if backup.MissingSeal != nil {
		unsealed = *backup.MissingSeal
	}
	bk.Metrics = map[string]any{
		"latest_age_hours":   age,
		"stale":              backup.Stale,
		"offsite_configured": backup.OffsiteConfigured,
	}
	bk.State = StateOK
	// 没配异地不算问题（异地是可选的）；配了却停了或连续几天没传成才算，另外单独进告警中心（system_alerts.go）
	if backup.Stale || missing > 0 || unsealed > 0 {
		bk.State = StateWarn
	}
	for _, p := range backup.Problems() {
		if p.Message != "" {
			bk.State = StateWarn
			bk.Message = p.Message
			break
		}
	}
	return bk
}

// TableSize 是一张表的总占用（含索引与 TOAST）。
type TableSize struct {
	Name  string
	Bytes int64
}

// TableSizes 给后台「设置 › 数据保留」看各类数据占多少：只查系统目录，不读别人的表；现查，不缓存（只在打开那一页时读）。
func (s *Service) TableSizes(ctx context.Context) ([]TableSize, error) {
	rows, err := s.repo.TableSizes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]TableSize, len(rows))
	for i, r := range rows {
		out[i] = TableSize(r)
	}
	return out, nil
}
