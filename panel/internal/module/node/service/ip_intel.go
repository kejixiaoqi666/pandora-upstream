package service

// IP 情报数据集的拉取、校验、存取与加载（迁移 00073；纯计算部分在 internal/pkg/ipintel）。
//
// 数据流：定时任务 RefreshIPIntel 条件请求拉源 → 校验 gzip 与解析 → CheckReplace 骤降守卫 → 事务里存成生效版（上一版留作回滚）→ 本进程立刻换表。
// 其它进程（web、worker 各自一份）靠 IPIntelTable 里按间隔比对库里生效版的 sha256，变了就重新加载。
// 任何一步失败都保留旧数据并记失败状态，绝不用残缺数据替换好数据。

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/safehttp"
)

// 下载与解压后的字节上限，测试里会调小。
var (
	ipIntelMaxDownload int64 = 64 << 20  // 压缩后；实测约 9 MB
	ipIntelMaxPlain    int64 = 256 << 20 // 解压后；实测约 45 MB
)

const (
	// IPIntelSource 是数据集的来源标识（库里 source 列）。
	IPIntelSource = "iptoasn"
	// ipIntelURL 是 iptoasn 的合并文件（v4 + v6，公有领域，约每小时更新）。
	ipIntelURL = "https://iptoasn.com/data/ip2asn-combined.tsv.gz"

	ipIntelFetchTimeout  = 3 * time.Minute
	ipIntelRecheck       = 5 * time.Minute // 进程里多久比对一次库里的生效版
	ipIntelStaleAfter    = 48 * time.Hour  // 超过这么久没成功就在状态里标过期
	ipIntelUserAgent     = "pandora-panel-ipintel/1"
	ipIntelFailReasonMax = 500
)

// ipIntelState 是进程里当前使用的一份数据集。
type ipIntelState struct {
	meta  repo.IPIntelDatasetMeta
	table *ipintel.Table
	// checkedAt 是最近一次与库比对的时间（unix 纳秒）；快路径不持锁读它，所以用原子量。
	checkedAt atomic.Int64
	// fellBack 为真表示库里的生效版读不出来，退回用了上一版。
	fellBack bool
}

func newIPIntelState(m repo.IPIntelDatasetMeta, t *ipintel.Table, now time.Time, fellBack bool) *ipIntelState {
	st := &ipIntelState{meta: m, table: t, fellBack: fellBack}
	st.touch(now)
	return st
}

func (st *ipIntelState) touch(now time.Time) { st.checkedAt.Store(now.UnixNano()) }

func (st *ipIntelState) checked() time.Time { return time.Unix(0, st.checkedAt.Load()) }

// ipIntelRT 是 Service 里 IP 情报的运行态，零值可用。
type ipIntelRT struct {
	mu    sync.Mutex // 串行化加载与拉取
	state *ipIntelState
	url   string
	http  *http.Client
	floor ipintel.Floor
	lim   ipintel.ParseLimits
}

func (r *ipIntelRT) config() (url string, c *http.Client, floor ipintel.Floor, lim ipintel.ParseLimits) {
	url, c, floor, lim = r.url, r.http, r.floor, r.lim
	if url == "" {
		url = ipIntelURL
	}
	if c == nil {
		// 沿用 safehttp 的防 SSRF 拨号与不跟随跳转，只把总超时放宽到足够下载 9 MB。
		base := safehttp.Client(false)
		c = &http.Client{Transport: base.Transport, CheckRedirect: base.CheckRedirect, Timeout: ipIntelFetchTimeout}
	}
	if floor == (ipintel.Floor{}) {
		floor = ipintel.DefaultFloor
	}
	if lim == (ipintel.ParseLimits{}) {
		lim = ipintel.DefaultParseLimits
	}
	return url, c, floor, lim
}

// UseIPIntelSource 换数据源地址与 HTTP 客户端、下限与解析上限（测试用；生产用缺省）。
func (s *Service) UseIPIntelSource(url string, c *http.Client, floor ipintel.Floor, lim ipintel.ParseLimits) {
	s.intel.mu.Lock()
	defer s.intel.mu.Unlock()
	s.intel.url, s.intel.http, s.intel.floor, s.intel.lim = url, c, floor, lim
}

var errIPIntelNotModified = errors.New("ipintel: 源未变化")

type ipIntelFetched struct {
	body     []byte
	etag     string
	modified string
}

// fetchIPIntel 条件请求一次。304 返回 errIPIntelNotModified；其它非 200、超过下载上限都是错误。
func (s *Service) fetchIPIntel(ctx context.Context, prev repo.IPIntelDatasetMeta, hasPrev bool) (ipIntelFetched, error) {
	url, c, _, _ := s.intel.config()
	// 文件本身就是 gzip，别叠一层传输压缩
	return fetchConditional(ctx, c, url, prev, hasPrev, ipIntelMaxDownload, true, ipIntelUserAgent)
}

// plainLimit 在解压后字节数超限时报错，防 gzip 炸弹。
type plainLimit struct {
	r io.Reader
	n int64
}

func (l *plainLimit) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	l.n -= int64(n)
	if l.n < 0 {
		return n, fmt.Errorf("%w: 解压后超过上限", ipintel.ErrBadData)
	}
	return n, err
}

// parseIPIntelGzip 解压并解析 gzip 原文。
func (s *Service) parseIPIntelGzip(data []byte) (*ipintel.Table, error) {
	_, _, _, lim := s.intel.config()
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: 不是 gzip: %v", ipintel.ErrBadData, err)
	}
	defer zr.Close()
	return ipintel.ParseIP2ASN(&plainLimit{r: zr, n: ipIntelMaxPlain}, lim)
}

// RefreshIPIntel 拉一次数据源并在合格时替换生效版。返回是否换了新数据；源没变或被守卫拒绝时返回 false。
// 守卫拒绝、解析失败、网络错误都返回错误（任务据此告警），旧数据保持不动。
func (s *Service) RefreshIPIntel(ctx context.Context) (bool, error) {
	s.intel.mu.Lock()
	defer s.intel.mu.Unlock()
	changed, err := s.refreshIPIntelLocked(ctx)
	if err != nil {
		reason := strings.ToValidUTF8(err.Error(), "")
		if len(reason) > ipIntelFailReasonMax {
			reason = strings.ToValidUTF8(reason[:ipIntelFailReasonMax], "")
		}
		plog.From(ctx).Warn("IP 情报数据刷新失败，继续使用旧数据", zap.String("source", IPIntelSource), zap.Error(err))
		if rerr := s.repo.RecordIPIntelFailure(context.WithoutCancel(ctx), IPIntelSource, reason, s.now().UTC()); rerr != nil {
			plog.From(ctx).Warn("记录 IP 情报刷新失败状态出错", zap.Error(rerr))
		}
		return false, err
	}
	return changed, nil
}

func (s *Service) refreshIPIntelLocked(ctx context.Context) (bool, error) {
	_, _, floor, _ := s.intel.config()
	now := s.now().UTC()
	prev, hasPrev, err := s.repo.ActiveIPIntelMeta(ctx, IPIntelSource)
	if err != nil {
		return false, err
	}
	got, err := s.fetchIPIntel(ctx, prev, hasPrev)
	if errors.Is(err, errIPIntelNotModified) {
		return false, s.repo.RecordIPIntelSuccess(ctx, IPIntelSource, now)
	}
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(got.body)
	digest := hex.EncodeToString(sum[:])
	if hasPrev && prev.SHA256 == digest {
		return false, s.repo.RecordIPIntelSuccess(ctx, IPIntelSource, now)
	}
	table, err := s.parseIPIntelGzip(got.body)
	if err != nil {
		return false, err
	}
	var prevStats ipintel.Stats
	if hasPrev {
		prevStats = ipintel.Stats{Rows4: prev.Rows4, Rows6: prev.Rows6, ASNs: prev.ASNs, Addrs4: uint64(max(prev.Addrs4, 0))} //nolint:gosec // max(…, 0) 后非负
	}
	st := table.Stats()
	if err := ipintel.CheckReplace(prevStats, st, floor); err != nil {
		return false, err
	}
	meta := repo.IPIntelDatasetMeta{
		ID: uuid.New(), Source: IPIntelSource, FetchedAt: now, SourceETag: got.etag, SourceModified: got.modified,
		SHA256: digest, SizeBytes: len(got.body), Rows4: st.Rows4, Rows6: st.Rows6, ASNs: st.ASNs, Addrs4: int64(st.Addrs4), Active: true, //nolint:gosec // IPv4 地址数不超过 2^32
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.repo.StoreIPIntelDataset(ctx, repo.IPIntelDatasetInsert{IPIntelDatasetMeta: meta, Data: got.body}); err != nil {
			return err
		}
		return s.repo.RecordIPIntelSuccess(ctx, IPIntelSource, now)
	})
	if err != nil {
		return false, err
	}
	s.intel.state = newIPIntelState(meta, table, now, false)
	plog.From(ctx).Info("IP 情报数据已更新", zap.String("source", IPIntelSource), zap.Int("v4", st.Rows4), zap.Int("v6", st.Rows6), zap.Int("asn", st.ASNs))
	return true, nil
}

// IPIntelTable 返回当前可用的 ASN 表；没有任何可用数据返回 nil（调用方按「查不到」处理，不报错）。
// 每隔 ipIntelRecheck 比对一次库里的生效版，别的进程换了数据这里会跟着换；比对本身读库失败时沿用手里的表。
func (s *Service) IPIntelTable(ctx context.Context) *ipintel.Table {
	now := s.now()
	if st := s.intelState(); st != nil && now.Sub(st.checked()) < ipIntelRecheck {
		return st.table
	}
	s.intel.mu.Lock()
	defer s.intel.mu.Unlock()
	if st := s.intel.state; st != nil && now.Sub(st.checked()) < ipIntelRecheck {
		return st.table
	}
	if err := s.loadIPIntelLocked(ctx, now); err != nil {
		plog.From(ctx).Warn("加载 IP 情报数据失败", zap.Error(err))
	}
	if st := s.intel.state; st != nil {
		return st.table
	}
	return nil
}

func (s *Service) intelState() *ipIntelState {
	s.intel.mu.Lock()
	defer s.intel.mu.Unlock()
	return s.intel.state
}

// loadIPIntelLocked 对照库里的生效版：没变就只更新检查时间；变了或还没加载就读出来解析。
// 生效版读不出来（损坏、校验和不符）时依次试上一版，这就是回滚：状态里会标 fellBack。
func (s *Service) loadIPIntelLocked(ctx context.Context, now time.Time) error {
	_, _, floor, _ := s.intel.config()
	metas, err := s.repo.ListIPIntelMeta(ctx, IPIntelSource)
	if err != nil {
		if s.intel.state != nil {
			s.intel.state.touch(now) // 库暂时读不了：沿用手里的，过一个间隔再试
		}
		return err
	}
	if len(metas) == 0 {
		s.intel.state = nil
		return nil
	}
	// 生效版排最前，其后按新到旧。
	ordered := make([]repo.IPIntelDatasetMeta, 0, len(metas))
	for _, m := range metas {
		if m.Active {
			ordered = append(ordered, m)
		}
	}
	for _, m := range metas {
		if !m.Active {
			ordered = append(ordered, m)
		}
	}
	if cur := s.intel.state; cur != nil && !cur.fellBack && cur.meta.SHA256 == ordered[0].SHA256 {
		cur.touch(now)
		return nil
	}
	var firstErr error
	for i, m := range ordered {
		table, err := s.readIPIntelDataset(ctx, m, floor)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("数据集 %s: %w", m.ID, err)
			}
			continue
		}
		s.intel.state = newIPIntelState(m, table, now, i > 0)
		if i > 0 {
			plog.From(ctx).Error("生效的 IP 情报数据读不出来，已退回上一版", zap.Error(firstErr))
		}
		return nil
	}
	if s.intel.state != nil {
		s.intel.state.touch(now)
	}
	return firstErr
}

func (s *Service) readIPIntelDataset(ctx context.Context, m repo.IPIntelDatasetMeta, floor ipintel.Floor) (*ipintel.Table, error) {
	data, err := s.repo.IPIntelData(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != m.SHA256 {
		return nil, fmt.Errorf("%w: 校验和不符", ipintel.ErrBadData)
	}
	table, err := s.parseIPIntelGzip(data)
	if err != nil {
		return nil, err
	}
	if err := ipintel.CheckReplace(ipintel.Stats{}, table.Stats(), floor); err != nil {
		return nil, err
	}
	return table, nil
}

// IPIntelStatusView 是后台展示用的数据集状态。
type IPIntelStatusView struct {
	Source        string
	Loaded        bool // 进程里有可用数据
	FetchedAt     *time.Time
	Rows4, Rows6  int
	ASNs          int
	LastSuccessAt *time.Time
	LastError     string
	LastErrorAt   *time.Time
	Failures      int
	FellBack      bool
	Stale         bool
}

// IPIntelStatus 汇总数据集与拉取状态；还没拉过任何数据时 Loaded 为假。
func (s *Service) IPIntelStatus(ctx context.Context) (IPIntelStatusView, error) {
	out := IPIntelStatusView{Source: IPIntelSource}
	tbl := s.IPIntelTable(ctx)
	if st := s.intelState(); st != nil && tbl != nil {
		out.Loaded = true
		f := st.meta.FetchedAt
		out.FetchedAt = &f
		out.Rows4, out.Rows6, out.ASNs = st.meta.Rows4, st.meta.Rows6, st.meta.ASNs
		out.FellBack = st.fellBack
	}
	row, ok, err := s.repo.GetIPIntelStatus(ctx, IPIntelSource)
	if err != nil {
		return out, err
	}
	if ok {
		out.LastSuccessAt, out.LastError, out.LastErrorAt, out.Failures = row.LastSuccessAt, row.LastError, row.LastErrorAt, row.ConsecutiveFailures
	}
	ref := out.LastSuccessAt
	if ref == nil {
		ref = out.FetchedAt
	}
	out.Stale = out.Loaded && ref != nil && s.now().Sub(*ref) > ipIntelStaleAfter
	return out, nil
}

// ClassifySource 给一个来源地址归类：ASN 表 + ip2region（有就用）。没有 ASN 数据时只靠 ip2region，两样都没有就是 unknown。
func (s *Service) ClassifySource(ctx context.Context, addr netip.Addr) ipintel.Class {
	in := ipintel.Input{}
	if info, ok := s.IPIntelTable(ctx).Lookup(addr); ok {
		in.Found, in.ASN, in.ASName, in.Country = true, info.ASN, info.Name, info.Country
	}
	if s.geo != nil {
		loc := s.geo.Lookup(addr.String())
		in.GeoKind, in.GeoCountry, in.GeoRegion = string(loc.Kind), loc.Country, loc.Region
	}
	in.Tor, in.CloudList = s.ListHits(ctx, addr)
	return ipintel.Classify(in)
}
