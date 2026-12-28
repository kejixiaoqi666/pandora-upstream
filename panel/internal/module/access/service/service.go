// Package service 是 access 模块的业务层：节点访问留证（特性 access_v1）的入账。
//
// 节点只如实上报事实：窗口里的桶不合并、不省略，记不全的地方是缺口。面板在这里按（服务器，窗口起止）幂等入账，
// 合并成日汇总；判断与报告在面板的后续功能里做，不在入账时丢东西。
package service

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/access/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 校验上限。
const (
	// MaxBuckets 是一份上报的桶数上限；节点端一个窗口至多 10000 个桶，一份只装整数个窗口。
	MaxBuckets = 20000
	// MaxWindows 是一份上报的窗口数上限。
	MaxWindows = 64
	// maxWindowLen 是一个窗口的最长时长（节点端窗口最长 1 小时）。
	maxWindowLen = 2 * time.Hour
	// maxAge 是接受窗口的最大年龄（按结束时间）：窗口登记只保留这么久，更旧的重发无法再去重，所以只丢这些窗口、其余照收。
	maxAge = WindowRetentionDays * 24 * time.Hour
	// maxSkew 是允许窗口结束时间比面板时钟快多少。
	maxSkew = 10 * time.Minute
	// 文本字段上限（与库里 CHECK 一致）。
	maxInbound = 64
	maxDst     = 255
	maxReason  = 32
	// maxGapsPerWindow 是一个窗口最多留几种缺口原因。正常的节点每窗至多三四种；节点上报按不可信处理，
	// 不封顶的话一份报告能带几十万条各不相同的原因，全写进库留 90 天。多出来的并进 gapReasonOther，丢失数照加。
	maxGapsPerWindow = 16
	gapReasonOther   = "other"
	// gapLostMax 是丢失数的上限（clamp 的口径）
	gapLostMax = int64(1) << 62
)

// ErrReportInvalid 表示报告本身不合规（节点端缺陷或伪造）：不入账，也不必重发。
var ErrReportInvalid = errors.New("access: 访问留证上报不合规")

// Bucket 是窗口里一个 (账号, 来源, 入站, 目标, 端口, 网络) 的连接累计。
type Bucket struct {
	NodeUID     int64
	Src         netip.Addr
	Inbound     string
	Dst         string
	Port        uint32
	Network     string
	Conns, Fail uint32
	First, Last time.Time
}

// Gap 说明一个窗口记录不完整。
type Gap struct {
	Reason string
	Lost   uint64
}

// Window 是节点封存的一个时间窗。
type Window struct {
	Start, End time.Time
	Buckets    []Bucket
	Gaps       []Gap
}

// Stats 是节点记录器自进程启动起的累计计数。
type Stats struct {
	Queued, LostQueueFull, LostDisk, WindowsWritten, WriteErrors uint64
	PendingBuckets                                               int64
}

// Report 是一份上报；Stats 为 nil 表示这份没带。
type Report struct {
	Windows []Window
	Stats   *Stats
}

type txRunner interface {
	Do(ctx context.Context, fn func(ctx context.Context) error) error
}

// Service 是 access 模块对外的入口。
type Service struct {
	repo *repo.Repo
	tx   txRunner
	now  func() time.Time
	// 健康告警的端口（可选，health.go 的 UseHealthAlerts）
	alerts AlertSender
	names  ServerNamer
	// 自家中转合并（relay.go）：登记查询端口（可选）与查询缓存
	own      OwnAddr
	ownCache ownCache
	// 总开关（switch.go）：没接上按关处理
	switches SwitchReader
	// 后台「数据保留」设置（retention.go 的 UseRetention）；没接上（单测）按缺省值
	retention settingssvc.RetentionSource
	// 站点时区（sites.go）：网站汇总按它切天
	site SiteReader
}

// New 构造 Service。
func New(r *repo.Repo, tx txRunner) *Service {
	return &Service{repo: r, tx: tx, now: time.Now}
}

type dailyKey struct {
	uid               int64
	day               string
	src, inbound, dst string
	port              int
	network           string
}

// IngestAccess 校验、合并并幂等入账一份上报：已登记过的窗口整个跳过，新窗口的桶累加进日汇总。
// 返回被跳过的无效桶数（桶本身不合规：用户号、来源、连接数、网络取值不对）；整份结构不合规返回 ErrReportInvalid。
// 结束时间早于 maxAge 的窗口单独丢掉（记 Warn）、其余照收：节点积压了旧窗口时，新窗口不被一起拒掉。
// 访问留证关着（switch.go）时整份丢弃、什么都不写，返回 nil 让会话回 ack：节点推进游标，不会一直重发这一份。
// 读开关出错返回错误：会话不回 ack，节点稍后按同一游标重发，不在没读到开关时丢掉留证。
func (s *Service) IngestAccess(ctx context.Context, serverID uuid.UUID, r Report) (skipped int, err error) {
	on, err := s.Enabled(ctx)
	if err != nil {
		return 0, err
	}
	if !on {
		// Debug：关掉开关后还没重连的节点会把积压一份接一份发完，逐份记 Info 会刷屏
		plog.From(ctx).Debug("访问留证关着，丢弃节点发来的上报", zap.String("server_id", serverID.String()), zap.Int("windows", len(r.Windows)))
		return 0, nil
	}
	now := s.now().UTC()
	if len(r.Windows) > MaxWindows {
		return 0, ErrReportInvalid
	}
	total := 0
	windows := r.Windows[:0:0]
	for _, w := range r.Windows {
		total += len(w.Buckets)
		if w.Start.IsZero() || !w.End.After(w.Start) || w.End.Sub(w.Start) > maxWindowLen || w.End.After(now.Add(maxSkew)) {
			return 0, ErrReportInvalid
		}
		if w.End.Before(now.Add(-maxAge)) {
			continue
		}
		windows = append(windows, w)
	}
	if total > MaxBuckets {
		return 0, ErrReportInvalid
	}
	if stale := len(r.Windows) - len(windows); stale > 0 {
		plog.From(ctx).Warn("访问留证：丢弃超过窗口登记保留期的旧窗口", zap.String("server_id", serverID.String()),
			zap.Int("stale_windows", stale), zap.Int("kept_windows", len(windows)))
	}
	r.Windows = windows
	received := now.Truncate(time.Microsecond)
	relays := s.relaySet(ctx, r) // 事务外先算好：登记查询要读库，不占着事务
	var sample skippedBucket
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		skipped = 0
		merged := map[dailyKey]*repo.DailyRow{}
		marks := map[dailyKey]*bitmap{}
		relayRows := map[relayKey]*repo.RelayRow{}
		relayMarks := map[relayKey]*bitmap{}
		for _, w := range r.Windows {
			fresh, err := s.repo.InsertWindow(ctx, serverID, w.Start.UTC(), w.End.UTC(), received, len(w.Buckets))
			if err != nil {
				return err
			}
			if !fresh {
				continue
			}
			// 按窗口结束前一纳秒所在的 UTC 日归档，与节点端文件同口径。
			day := w.End.Add(-time.Nanosecond).UTC().Format(time.DateOnly)
			for _, b := range w.Buckets {
				realSrc, isRelay := b.Src, relays[srcAddr(b.Src)]
				if isRelay {
					b.Src = RelaySrc // 自家中转：来源并成占位地址，行数不随中转机数量膨胀
				}
				row, why := cleanBucket(b, day)
				if why != "" {
					if skipped == 0 {
						sample = skippedBucket{why, clip(b.Inbound, maxInbound), clip(b.Network, 16)}
					}
					skipped++
					continue
				}
				if isRelay {
					addRelay(relayRows, relayMarks, realSrc, row)
				}
				k := dailyKey{row.NodeUID, row.Day, row.Src, row.Inbound, row.Dst, row.Port, row.Network}
				if marks[k] == nil {
					marks[k] = &bitmap{}
				}
				marks[k].markBucket(row.Day, row.FirstAt, row.LastAt)
				if have := merged[k]; have != nil {
					have.Conns += row.Conns
					have.Fail += row.Fail
					if row.FirstAt.Before(have.FirstAt) {
						have.FirstAt = row.FirstAt
					}
					if row.LastAt.After(have.LastAt) {
						have.LastAt = row.LastAt
					}
					continue
				}
				merged[k] = &row
			}
			if err := s.repo.InsertGaps(ctx, serverID, w.Start.UTC(), w.End.UTC(), cleanGaps(w.Gaps)); err != nil {
				return err
			}
		}
		rows := make([]repo.DailyRow, 0, len(merged))
		for k, row := range merged {
			row.Minutes = marks[k].list()
			rows = append(rows, *row)
		}
		if err := s.repo.UpsertDaily(ctx, serverID, rows); err != nil {
			return err
		}
		if err := s.repo.UpsertRelay(ctx, serverID, relayList(relayRows, relayMarks)); err != nil {
			return err
		}
		if st := r.Stats; st != nil {
			return s.repo.UpsertStatus(ctx, repo.StatusRow{
				ServerID: serverID, ReportedAt: received, Queued: clamp(st.Queued), LostQueueFull: clamp(st.LostQueueFull),
				LostDisk: clamp(st.LostDisk), WindowsWritten: clamp(st.WindowsWritten), WriteErrors: clamp(st.WriteErrors),
				PendingBuckets: max(st.PendingBuckets, 0),
			})
		}
		return nil
	})
	if err == nil && skipped > 0 {
		plog.From(ctx).Info("访问留证跳过的桶", zap.Int("skipped", skipped), zap.String("reason", sample.reason),
			zap.String("inbound", sample.inbound), zap.String("network", sample.network))
	}
	return skipped, err
}

// srcAddr 把节点报来的来源地址整理成库里 inet 列收得下的样子：IPv4 映射地址还原成 IPv4，去掉 IPv6 的 zone。
// zone 必须去：经链路本地地址（fe80::…%eth0）连进来的来源，节点原样报上来，PostgreSQL 的 inet 不收带 zone 的写法，
// 整份上报的事务会回滚、不回 ack，节点每两分钟重发同一份，后面的窗口全堵在它后面直到本地文件过期。
func srcAddr(a netip.Addr) netip.Addr { return a.Unmap().WithZone("") }

// storableTime 报告时间能不能原样写进 JSON 与 timestamptz（年份 1–9999）。越界的只会来自节点端缺陷或伪造，
// 放进去的话 json.Marshal 报错，和上面的 zone 一样让整份上报永远入不了库。
func storableTime(t time.Time) bool {
	y := t.Year()
	return y >= 1 && y <= 9999
}

// cleanBucket 把一个桶整理成日汇总的一行；不合规的桶返回不合规的原因（skip*，非空），合规的返回空串。
// 能修的不丢：文本截断到库里的上限，失败数不超过连接数，首末时间排好序。
func cleanBucket(b Bucket, day string) (repo.DailyRow, string) {
	dst := strings.ToLower(clip(strings.TrimSpace(b.Dst), maxDst))
	switch {
	case b.NodeUID <= 0:
		return repo.DailyRow{}, skipUID
	case !b.Src.IsValid():
		return repo.DailyRow{}, skipSrc
	case b.Conns == 0:
		return repo.DailyRow{}, skipConns
	case dst == "":
		return repo.DailyRow{}, skipDst
	case b.Port > 65535:
		return repo.DailyRow{}, skipPort
	case b.Network != "tcp" && b.Network != "udp":
		return repo.DailyRow{}, skipNetwork
	}
	conns := int64(b.Conns)
	fail := min(int64(b.Fail), conns)
	first, last := b.First.UTC(), b.Last.UTC()
	if !storableTime(first) || !storableTime(last) {
		return repo.DailyRow{}, skipTime
	}
	if last.Before(first) {
		first, last = last, first
	}
	return repo.DailyRow{
		NodeUID: b.NodeUID, Day: day, Src: srcAddr(b.Src).String(), Inbound: clip(b.Inbound, maxInbound), Dst: dst,
		Port: int(b.Port), Network: b.Network, Conns: conns, Fail: fail, FirstAt: first, LastAt: last,
	}, ""
}

// 桶不合规的原因，进日志「访问留证跳过的桶」，用来找出是节点端哪条路径报的坏桶。
const (
	skipUID     = "uid"
	skipSrc     = "src"
	skipConns   = "conns"
	skipDst     = "dst"
	skipPort    = "port"
	skipNetwork = "network"
	skipTime    = "time"
)

// skippedBucket 是一份上报里第一个不合规的桶的样子：只有原因、入站标签与网络取值，
// 不带账号、来源与目标（留证的原文不进日志）。
type skippedBucket struct{ reason, inbound, network string }

// cleanGaps 把一个窗口的缺口说明整理成能入库的行：同一个原因并成一行（丢失数相加），最多 maxGapsPerWindow 种原因，
// 再多的并进 gapReasonOther。顺序按节点报来的先后，结果稳定。
func cleanGaps(gs []Gap) []repo.GapRow {
	out := make([]repo.GapRow, 0, min(len(gs), maxGapsPerWindow+1))
	at := map[string]int{}
	add := func(reason string, lost int64) {
		if i, ok := at[reason]; ok {
			out[i].Lost = min(out[i].Lost, gapLostMax-lost) + lost // 两边都不超过上限，这样加不会溢出，结果封顶在上限
			return
		}
		at[reason] = len(out)
		out = append(out, repo.GapRow{Reason: reason, Lost: lost})
	}
	for _, g := range gs {
		reason := clip(strings.TrimSpace(g.Reason), maxReason)
		if reason == "" {
			reason = "unknown"
		}
		if _, seen := at[reason]; !seen && len(at) >= maxGapsPerWindow {
			reason = gapReasonOther
		}
		add(reason, clamp(g.Lost))
	}
	return out
}

// clip 把节点上报的文本整理成能入库的样子：去掉非法 UTF-8，空字节换成可见的 `\x00`，再截断到 n 字节。
// 空字节必须处理：入账把整批行编成 JSON 交给 jsonb，PG 的 jsonb 不收 \u0000（22P05），
// 一个带空字节的目标（用户可控）会让整份上报永远入不了库。换成转义而不是删掉，免得两个不同的目标被并成一条。
func clip(s string, n int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", `\x00`)
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "")
	}
	return s
}

func clamp(v uint64) int64 {
	if v > 1<<62 {
		return 1 << 62
	}
	return int64(v) //nolint:gosec // 已封顶到 1<<62
}
