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

	"github.com/aegispanel/aegis/internal/module/access/repo"
)

// 校验上限。
const (
	// MaxBuckets 是一份上报的桶数上限；节点端一个窗口至多 10000 个桶，一份只装整数个窗口。
	MaxBuckets = 20000
	// MaxWindows 是一份上报的窗口数上限。
	MaxWindows = 64
	// maxWindowLen 是一个窗口的最长时长（节点端窗口最长 1 小时）。
	maxWindowLen = 2 * time.Hour
	// maxAge 是接受窗口的最大年龄（按结束时间）：窗口登记只保留这么久，更旧的重发无法再去重，所以拒收。节点本地只留 30 天。
	maxAge = 35 * 24 * time.Hour
	// maxSkew 是允许窗口结束时间比面板时钟快多少。
	maxSkew = 10 * time.Minute
	// 文本字段上限（与库里 CHECK 一致）。
	maxInbound = 64
	maxDst     = 255
	maxReason  = 32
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
func (s *Service) IngestAccess(ctx context.Context, serverID uuid.UUID, r Report) (skipped int, err error) {
	now := s.now().UTC()
	if len(r.Windows) > MaxWindows {
		return 0, ErrReportInvalid
	}
	total := 0
	for _, w := range r.Windows {
		total += len(w.Buckets)
		if w.Start.IsZero() || !w.End.After(w.Start) || w.End.Sub(w.Start) > maxWindowLen ||
			w.End.Before(now.Add(-maxAge)) || w.End.After(now.Add(maxSkew)) {
			return 0, ErrReportInvalid
		}
	}
	if total > MaxBuckets {
		return 0, ErrReportInvalid
	}
	received := now.Truncate(time.Microsecond)
	relays := s.relaySet(ctx, r) // 事务外先算好：登记查询要读库，不占着事务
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
				realSrc, isRelay := b.Src, relays[b.Src.Unmap()]
				if isRelay {
					b.Src = RelaySrc // 自家中转：来源并成占位地址，行数不随中转机数量膨胀
				}
				row, ok := cleanBucket(b, day)
				if !ok {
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
	return skipped, err
}

// cleanBucket 把一个桶整理成日汇总的一行；不合规（没有用户号、来源不是 IP、没有连接、网络取值不对）的桶返回 false。
// 能修的不丢：文本截断到库里的上限，失败数不超过连接数，首末时间排好序。
func cleanBucket(b Bucket, day string) (repo.DailyRow, bool) {
	dst := strings.ToLower(clip(strings.TrimSpace(b.Dst), maxDst))
	if b.NodeUID <= 0 || !b.Src.IsValid() || b.Conns == 0 || dst == "" || b.Port > 65535 || (b.Network != "tcp" && b.Network != "udp") {
		return repo.DailyRow{}, false
	}
	conns := int64(b.Conns)
	fail := min(int64(b.Fail), conns)
	first, last := b.First.UTC(), b.Last.UTC()
	if last.Before(first) {
		first, last = last, first
	}
	return repo.DailyRow{
		NodeUID: b.NodeUID, Day: day, Src: b.Src.Unmap().String(), Inbound: clip(b.Inbound, maxInbound), Dst: dst,
		Port: int(b.Port), Network: b.Network, Conns: conns, Fail: fail, FirstAt: first, LastAt: last,
	}, true
}

func cleanGaps(gs []Gap) []repo.GapRow {
	out := make([]repo.GapRow, 0, len(gs))
	for _, g := range gs {
		reason := clip(strings.TrimSpace(g.Reason), maxReason)
		if reason == "" {
			reason = "unknown"
		}
		out = append(out, repo.GapRow{Reason: reason, Lost: clamp(g.Lost)})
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
