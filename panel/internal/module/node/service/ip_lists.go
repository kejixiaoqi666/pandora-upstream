package service

// 前缀名单（DEF-307）的拉取、校验、存取与加载：Tor 出口、AWS 与 Google Cloud 公布的地址段。
// 存取沿用 ip_intel_datasets / ip_intel_status 两张表（按 source 区分，迁移 00073），名单不是 ASN 表，所以 asns 记 0。
// 存的是规范化文本（ipintel.PrefixSet.Encode，gzip），校验和是规范化明文的 SHA-256：源文件格式换了、内容没变就不会出新版。
// 每个名单独立：一个源失败只影响它自己，旧数据保持不动；规模太小或相对旧版缩水过多的新数据被拒绝。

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
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/safehttp"
)

const (
	ipListMaxDownload  int64 = 32 << 20 // 实测 AWS 约 2.7 MB
	ipListMaxPlain     int64 = 64 << 20
	ipListStaleAfter         = 72 * time.Hour
	ipListFetchTimeout       = 2 * time.Minute
	ipListUserAgent          = "pandora-panel-iplists/1"
)

// ipListSource 描述一个名单。Short 是证据里用的短名（list:aws）；Cloud 为真表示命中算「云厂商地址段」，否则是 Tor 出口。
type ipListSource struct {
	Name      string // 库里的 source 与状态页用，≤32 字符
	Short     string
	URL       string
	Parse     func(io.Reader, ipintel.ListLimits) ([]netip.Prefix, error)
	MinRows   int     // 合并后区间数下限，低于它说明拿到的是残缺数据
	MaxShrink float64 // 相对旧版区间数允许的最大缩水比例
	Cloud     bool
	// Grey 非零表示这是灰名单（外部情报，DEF-602）：命中的来源被放在这一级（2 或 3），只降级不封禁。
	// 灰名单不是 Tor / 云名单，不参与来源分类（ListHits 跳过它）。
	Grey uint8
}

// 下限取 2026-10 实测规模（合并后 Tor 约 960 段、AWS 约 3100 段、GCP 约 190 段）的三分之一上下。
var defaultIPLists = []ipListSource{
	{Name: "list_tor_exit", Short: "tor_exit", URL: "https://check.torproject.org/torbulkexitlist", Parse: ipintel.ParsePrefixList, MinRows: 300, MaxShrink: 0.6},
	{Name: "list_aws", Short: "aws", URL: "https://ip-ranges.amazonaws.com/ip-ranges.json", Parse: ipintel.ParseAWSRanges, MinRows: 1000, MaxShrink: ipintel.MaxShrink, Cloud: true},
	{Name: "list_gcp", Short: "gcp", URL: "https://www.gstatic.com/ipranges/cloud.json", Parse: ipintel.ParseGCPRanges, MinRows: 60, MaxShrink: ipintel.MaxShrink, Cloud: true},
}

type ipListState struct {
	meta     repo.IPIntelDatasetMeta
	set      *ipintel.PrefixSet
	checked  time.Time
	fellBack bool
}

// ipListRT 是名单的运行态，零值可用。refreshMu 串行化拉取（持锁期间走网络），mu 只保护 state（持锁很短）。
type ipListRT struct {
	refreshMu sync.Mutex
	mu        sync.Mutex
	sources   []ipListSource
	http      *http.Client
	lim       ipintel.ListLimits
	state     map[string]*ipListState
	// extra 是配置里加的灰名单名单（UseGreylist），附在基础名单之后。
	extra []ipListSource
}

func (r *ipListRT) config() (srcs []ipListSource, c *http.Client, lim ipintel.ListLimits) {
	srcs, c, lim = r.sources, r.http, r.lim
	if srcs == nil {
		srcs = defaultIPLists
	}
	if len(r.extra) > 0 {
		srcs = append(append([]ipListSource(nil), srcs...), r.extra...)
	}
	if c == nil {
		base := safehttp.Client(false)
		c = &http.Client{Transport: base.Transport, CheckRedirect: base.CheckRedirect, Timeout: ipListFetchTimeout}
	}
	if lim == (ipintel.ListLimits{}) {
		lim = ipintel.DefaultListLimits
	}
	return srcs, c, lim
}

// UseIPListSources 换名单的数据源与 HTTP 客户端、解析上限（测试用；生产用缺省）。
func (s *Service) UseIPListSources(srcs []ipListSource, c *http.Client, lim ipintel.ListLimits) {
	s.lists.refreshMu.Lock()
	defer s.lists.refreshMu.Unlock()
	s.lists.mu.Lock()
	defer s.lists.mu.Unlock()
	s.lists.sources, s.lists.http, s.lists.lim = srcs, c, lim
	s.lists.state = nil
}

// RefreshIPLists 逐个拉基础名单（Tor 出口、云厂商地址段），各自在合格时替换生效版。返回换了新数据的名单数；有名单失败时返回合并后的错误（其余照常处理）。
// 基础名单归后台开关 security.ip_intel_fetch 管（app 里的 ipIntelGate 拦），灰名单另走 RefreshGreyLists。
func (s *Service) RefreshIPLists(ctx context.Context) (int, error) { return s.refreshLists(ctx, false) }

// RefreshGreyLists 同 RefreshIPLists，只拉配置里的灰名单名单：管理员填了地址才有，不归 security.ip_intel_fetch 管。
func (s *Service) RefreshGreyLists(ctx context.Context) (int, error) {
	return s.refreshLists(ctx, true)
}

func (s *Service) refreshLists(ctx context.Context, grey bool) (int, error) {
	s.lists.refreshMu.Lock()
	defer s.lists.refreshMu.Unlock()
	srcs, c, lim := s.lists.config()
	changed := 0
	var errs []error
	for _, src := range srcs {
		if (src.Grey != 0) != grey {
			continue
		}
		ok, err := s.refreshList(ctx, src, c, lim)
		if err != nil {
			reason := strings.ToValidUTF8(err.Error(), "")
			if len(reason) > ipIntelFailReasonMax {
				reason = strings.ToValidUTF8(reason[:ipIntelFailReasonMax], "")
			}
			plog.From(ctx).Warn("名单刷新失败，继续使用旧数据", zap.String("source", src.Name), zap.Error(err))
			if rerr := s.repo.RecordIPIntelFailure(context.WithoutCancel(ctx), src.Name, reason, s.now().UTC()); rerr != nil {
				plog.From(ctx).Warn("记录名单刷新失败状态出错", zap.Error(rerr))
			}
			errs = append(errs, fmt.Errorf("%s: %w", src.Name, err))
			continue
		}
		if ok {
			changed++
		}
	}
	return changed, errors.Join(errs...)
}

func (s *Service) refreshList(ctx context.Context, src ipListSource, c *http.Client, lim ipintel.ListLimits) (bool, error) {
	now := s.now().UTC()
	prev, hasPrev, err := s.repo.ActiveIPIntelMeta(ctx, src.Name)
	if err != nil {
		return false, err
	}
	got, err := fetchConditional(ctx, c, src.URL, prev, hasPrev, ipListMaxDownload, false, ipListUserAgent)
	if errors.Is(err, errIPIntelNotModified) {
		return false, s.repo.RecordIPIntelSuccess(ctx, src.Name, now)
	}
	if err != nil {
		return false, err
	}
	prefixes, err := src.Parse(bytes.NewReader(got.body), lim)
	if err != nil {
		return false, err
	}
	set := ipintel.NewPrefixSet(prefixes)
	plain := set.Encode()
	sum := sha256.Sum256(plain)
	digest := hex.EncodeToString(sum[:])
	if hasPrev && prev.SHA256 == digest {
		return false, s.repo.RecordIPIntelSuccess(ctx, src.Name, now)
	}
	var prevStats ipintel.Stats
	if hasPrev {
		prevStats = ipintel.Stats{Rows4: prev.Rows4, Rows6: prev.Rows6}
	}
	st := set.Stats()
	if err := ipintel.CheckListReplace(prevStats, st, src.MinRows, src.MaxShrink); err != nil {
		return false, err
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(plain); err != nil {
		return false, err
	}
	if err := zw.Close(); err != nil {
		return false, err
	}
	meta := repo.IPIntelDatasetMeta{
		ID: uuid.New(), Source: src.Name, FetchedAt: now, SourceETag: got.etag, SourceModified: got.modified,
		SHA256: digest, SizeBytes: gz.Len(), Rows4: st.Rows4, Rows6: st.Rows6, Addrs4: int64(st.Addrs4), Active: true, //nolint:gosec // IPv4 地址数不超过 2^32
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.repo.StoreIPIntelDataset(ctx, repo.IPIntelDatasetInsert{IPIntelDatasetMeta: meta, Data: gz.Bytes()}); err != nil {
			return err
		}
		return s.repo.RecordIPIntelSuccess(ctx, src.Name, now)
	})
	if err != nil {
		return false, err
	}
	s.lists.mu.Lock()
	if s.lists.state == nil {
		s.lists.state = map[string]*ipListState{}
	}
	s.lists.state[src.Name] = &ipListState{meta: meta, set: set, checked: now}
	s.lists.mu.Unlock()
	plog.From(ctx).Info("名单已更新", zap.String("source", src.Name), zap.Int("v4", st.Rows4), zap.Int("v6", st.Rows6))
	return true, nil
}

// ipListSet 返回某名单当前可用的集合；没有任何可用数据返回 nil（调用方按「不在名单里」处理）。
// 每隔 ipIntelRecheck 比对一次库里的生效版，别的进程换了数据这里会跟着换；读库失败时沿用手里的。
func (s *Service) ipListSet(ctx context.Context, src ipListSource) *ipintel.PrefixSet {
	now := s.now()
	s.lists.mu.Lock()
	defer s.lists.mu.Unlock()
	if st := s.lists.state[src.Name]; st != nil && now.Sub(st.checked) < ipIntelRecheck {
		return st.set
	}
	if err := s.loadListLocked(ctx, src, now); err != nil {
		plog.From(ctx).Warn("加载名单失败", zap.String("source", src.Name), zap.Error(err))
	}
	if st := s.lists.state[src.Name]; st != nil {
		return st.set
	}
	return nil
}

// loadListLocked 对照库里的生效版：没变只更新检查时间；变了或还没加载就读出来解析。生效版读不出来时依次试上一版（回滚）。
func (s *Service) loadListLocked(ctx context.Context, src ipListSource, now time.Time) error {
	cur := s.lists.state[src.Name]
	touch := func() {
		if cur != nil {
			cur.checked = now
		}
	}
	metas, err := s.repo.ListIPIntelMeta(ctx, src.Name)
	if err != nil {
		touch()
		return err
	}
	if len(metas) == 0 {
		delete(s.lists.state, src.Name)
		return nil
	}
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
	if cur != nil && !cur.fellBack && cur.meta.SHA256 == ordered[0].SHA256 {
		touch()
		return nil
	}
	_, _, lim := s.lists.config()
	var firstErr error
	for i, m := range ordered {
		set, err := s.readListDataset(ctx, src, m, lim)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("名单 %s: %w", m.ID, err)
			}
			continue
		}
		if s.lists.state == nil {
			s.lists.state = map[string]*ipListState{}
		}
		s.lists.state[src.Name] = &ipListState{meta: m, set: set, checked: now, fellBack: i > 0}
		if i > 0 {
			plog.From(ctx).Error("生效的名单读不出来，已退回上一版", zap.String("source", src.Name), zap.Error(firstErr))
		}
		return nil
	}
	touch()
	return firstErr
}

func (s *Service) readListDataset(ctx context.Context, src ipListSource, m repo.IPIntelDatasetMeta, lim ipintel.ListLimits) (*ipintel.PrefixSet, error) {
	data, err := s.repo.IPIntelData(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: 不是 gzip: %v", ipintel.ErrBadData, err)
	}
	defer zr.Close()
	plain, err := io.ReadAll(&plainLimit{r: zr, n: ipListMaxPlain})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(plain)
	if hex.EncodeToString(sum[:]) != m.SHA256 {
		return nil, fmt.Errorf("%w: 校验和不符", ipintel.ErrBadData)
	}
	prefixes, err := ipintel.ParsePrefixList(bytes.NewReader(plain), lim)
	if err != nil {
		return nil, err
	}
	set := ipintel.NewPrefixSet(prefixes)
	if err := ipintel.CheckListReplace(ipintel.Stats{}, set.Stats(), src.MinRows, 1); err != nil {
		return nil, err
	}
	return set, nil
}

// ListHits 报告地址命中了哪些名单：tor 是否在 Tor 出口名单里；cloud 是命中的云厂商名单短名（没命中为空）。
func (s *Service) ListHits(ctx context.Context, addr netip.Addr) (tor bool, cloud string) {
	srcs, _, _ := s.lists.config()
	for _, src := range srcs {
		if src.Grey != 0 || !s.ipListSet(ctx, src).Contains(addr) {
			continue
		}
		if src.Cloud {
			if cloud == "" {
				cloud = src.Short
			}
		} else {
			tor = true
		}
	}
	return tor, cloud
}

// IPListStatusView 是后台展示用的一个名单的状态。
type IPListStatusView struct {
	Name          string
	Loaded        bool
	FetchedAt     *time.Time
	Rows4, Rows6  int
	LastSuccessAt *time.Time
	LastError     string
	LastErrorAt   *time.Time
	Failures      int
	FellBack      bool
	Stale         bool
}

// IPListStatus 汇总每个名单的数据与拉取状态。
func (s *Service) IPListStatus(ctx context.Context) ([]IPListStatusView, error) {
	srcs, _, _ := s.lists.config()
	out := make([]IPListStatusView, 0, len(srcs))
	for _, src := range srcs {
		v := IPListStatusView{Name: src.Name}
		if set := s.ipListSet(ctx, src); set != nil {
			s.lists.mu.Lock()
			if st := s.lists.state[src.Name]; st != nil {
				v.Loaded = true
				f := st.meta.FetchedAt
				v.FetchedAt = &f
				v.Rows4, v.Rows6, v.FellBack = st.meta.Rows4, st.meta.Rows6, st.fellBack
			}
			s.lists.mu.Unlock()
		}
		row, ok, err := s.repo.GetIPIntelStatus(ctx, src.Name)
		if err != nil {
			return out, err
		}
		if ok {
			v.LastSuccessAt, v.LastError, v.LastErrorAt, v.Failures = row.LastSuccessAt, row.LastError, row.LastErrorAt, row.ConsecutiveFailures
		}
		ref := v.LastSuccessAt
		if ref == nil {
			ref = v.FetchedAt
		}
		v.Stale = v.Loaded && ref != nil && s.now().Sub(*ref) > ipListStaleAfter
		out = append(out, v)
	}
	return out, nil
}

// fetchConditional 条件请求一次。304 返回 errIPIntelNotModified；其它非 200、超过下载上限都是错误。
// identity 为真时要求不叠传输压缩（源文件本身就是 gzip）。
func fetchConditional(ctx context.Context, c *http.Client, url string, prev repo.IPIntelDatasetMeta, hasPrev bool, maxBytes int64, identity bool, ua string) (ipIntelFetched, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ipIntelFetched{}, err
	}
	req.Header.Set("User-Agent", ua)
	if identity {
		req.Header.Set("Accept-Encoding", "identity")
	}
	if hasPrev {
		if prev.SourceETag != "" {
			req.Header.Set("If-None-Match", prev.SourceETag)
		}
		if prev.SourceModified != "" {
			req.Header.Set("If-Modified-Since", prev.SourceModified)
		}
	}
	resp, err := c.Do(req)
	if err != nil {
		// 跳转后的地址可能带签名查询串（GitHub 附件的 ?sig=…），错误要进 last_error 与日志：只留 scheme://host
		return ipIntelFetched{}, plog.StripURL(err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return ipIntelFetched{}, errIPIntelNotModified
	case http.StatusOK:
	default:
		return ipIntelFetched{}, fmt.Errorf("数据源返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return ipIntelFetched{}, err
	}
	if int64(len(body)) > maxBytes {
		return ipIntelFetched{}, fmt.Errorf("数据源响应超过 %d MB 上限", maxBytes>>20)
	}
	return ipIntelFetched{body: body, etag: resp.Header.Get("ETag"), modified: resp.Header.Get("Last-Modified")}, nil
}
