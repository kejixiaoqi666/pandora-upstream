package service

// 分流的 geosite（域名分类）条件：v2fly 社区域名表（github.com/v2fly/domain-list-community 发布的 dlc.dat，MIT 许可）
// 由 worker 拉取、校验后存进 ip_intel_datasets（source=geosite，gzip 原文；rows4 记分类数、rows6 记条目数，asns、addrs4 记 0），
// 上一版留作回滚。只在有启用的规则用到 geosite 时才拉（RefreshGeoSite 先查），另归后台开关管（app 的 geoSiteGate）。
// 下发进程在组装配置时、第一次遇到 geosite 条件才比对库里的生效版（一条小查询），换了就重新解析；新数据入库后推进配置纪元，各进程随即重算。
// 某个分类按需展开成规则集（完整域名 / 后缀 / 关键字；正则条目节点不支持，跳过），按（值, 数据摘要）缓存。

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
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/geosite"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/safehttp"
)

const (
	geoSiteSource = "geosite"
	geoSiteDatURL = "https://github.com/v2fly/domain-list-community/releases/latest/download/dlc.dat"
	// geoSiteMaxDownload 是 dlc.dat 的大小上限（未压缩的 protobuf，2026-12 实测约 2.4 MB），解析前先按它截断。
	geoSiteMaxDownload = 16 << 20
	// geoSiteRefreshEvery 是有了数据以后多久再去比一次发布处的校验和；没数据时每次任务（10 分钟）都试。
	geoSiteRefreshEvery = 6 * time.Hour
	// 下限取 2026-11 实测（约 1500 个分类、11 万条）的三分之一上下；条目相对旧版缩水超过三成拒绝替换。
	geoSiteMinCategories = 500
	geoSiteMaxShrinkPct  = 30
	geoSiteMaxRedirects  = 5
	geoSiteUserAgent     = "pandora-panel-geosite/1"
)

// geoSiteRT 是 geosite 数据的运行态，零值可用。refreshMu 串行化拉取；mu 保护已加载的数据。
type geoSiteRT struct {
	refreshMu sync.Mutex
	datURL    string
	transport http.RoundTripper
	// maxDownload 非零时代替 geoSiteMaxDownload（测试用小上限，免得按 16 MiB 造数据）
	maxDownload int64

	mu   sync.Mutex
	sha  string
	list *geosite.List
}

// client 返回 dlc.dat 地址与拉取用的客户端。拨号沿用 safehttp 的防 SSRF 传输；GitHub 的发布附件要跳两次
// （latest → 版本 → 附件存储），所以跟跳转，但只跟 https、有次数上限（safehttp 缺省不跟跳转）。
func (g *geoSiteRT) client() (string, *http.Client) {
	url, rt := g.datURL, g.transport
	if url == "" {
		url = geoSiteDatURL
	}
	if rt == nil {
		rt = safehttp.Client(false).Transport
	}
	return url, &http.Client{Transport: rt, Timeout: ipListFetchTimeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		// via 是已经发出的请求：第 n 次跳转时 len(via) == n，所以 > 才是「最多 geoSiteMaxRedirects 次」
		if len(via) > geoSiteMaxRedirects || req.URL.Scheme != "https" {
			return fmt.Errorf("域名表下载的跳转不合规（第 %d 次，%s）", len(via), req.URL.Scheme)
		}
		return nil
	}}
}

// limit 是 dlc.dat 的大小上限。
func (g *geoSiteRT) limit() int64 {
	if g.maxDownload > 0 {
		return g.maxDownload
	}
	return geoSiteMaxDownload
}

// UseGeoSiteSource 换 dlc.dat 的地址与传输层（测试用；生产用缺省）。校验和文件地址是 dat 地址加 .sha256sum。
func (s *Service) UseGeoSiteSource(datURL string, rt http.RoundTripper) {
	s.geoSite.refreshMu.Lock()
	defer s.geoSite.refreshMu.Unlock()
	s.geoSite.datURL, s.geoSite.transport = datURL, rt
}

// RefreshGeoSite 在有启用的规则用到 geosite 时拉一次域名表，合格才替换生效版：没有规则用到、或有数据且离上次尝试不到
// geoSiteRefreshEvery 就什么都不做（不出网）。先取发布处的校验和，与生效版相同就不下载；下载后核对校验和、完整解析、
// 检查规模，入库后推进配置纪元。返回是否换了新数据；失败时旧数据不动，失败原因记进 ip_intel_status。
func (s *Service) RefreshGeoSite(ctx context.Context) (bool, error) {
	s.geoSite.refreshMu.Lock()
	defer s.geoSite.refreshMu.Unlock()
	used, err := s.repo.RoutesUseGeoSite(ctx)
	if err != nil || !used {
		return false, err
	}
	prev, hasPrev, err := s.repo.ActiveIPIntelMeta(ctx, geoSiteSource)
	if err != nil {
		return false, err
	}
	if hasPrev {
		st, ok, err := s.repo.GetIPIntelStatus(ctx, geoSiteSource)
		if err != nil {
			return false, err
		}
		if ok && st.LastAttemptAt != nil && s.now().Sub(*st.LastAttemptAt) < geoSiteRefreshEvery {
			return false, nil
		}
	}
	changed, err := s.refreshGeoSite(ctx, prev, hasPrev)
	if err != nil {
		reason := strings.ToValidUTF8(err.Error(), "")
		if len(reason) > ipIntelFailReasonMax {
			reason = strings.ToValidUTF8(reason[:ipIntelFailReasonMax], "")
		}
		plog.From(ctx).Warn("geosite 域名表刷新失败，继续使用旧数据", zap.Error(err))
		if rerr := s.repo.RecordIPIntelFailure(context.WithoutCancel(ctx), geoSiteSource, reason, s.now().UTC()); rerr != nil {
			plog.From(ctx).Warn("记录 geosite 刷新失败状态出错", zap.Error(rerr))
		}
	}
	return changed, err
}

func (s *Service) refreshGeoSite(ctx context.Context, prev repo.IPIntelDatasetMeta, hasPrev bool) (bool, error) {
	now := s.now().UTC()
	url, c := s.geoSite.client()
	sumFile, err := fetchConditional(ctx, c, url+".sha256sum", repo.IPIntelDatasetMeta{}, false, 4<<10, false, geoSiteUserAgent)
	if err != nil {
		return false, fmt.Errorf("取校验和: %w", err)
	}
	want, _, _ := strings.Cut(strings.TrimSpace(string(sumFile.body)), " ")
	want = strings.ToLower(want)
	if len(want) != 64 || strings.Trim(want, "0123456789abcdef") != "" {
		return false, errors.New("校验和文件格式不对")
	}
	if hasPrev && prev.SHA256 == want {
		return false, s.repo.RecordIPIntelSuccess(ctx, geoSiteSource, now)
	}
	got, err := fetchConditional(ctx, c, url, repo.IPIntelDatasetMeta{}, false, s.geoSite.limit(), true, geoSiteUserAgent)
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(got.body)
	if hex.EncodeToString(sum[:]) != want {
		return false, errors.New("dlc.dat 与发布的校验和不符（可能下载不完整或两次请求之间换了版本，下次再试）")
	}
	list, err := geosite.Parse(got.body)
	if err != nil {
		return false, err
	}
	if list.Categories() < geoSiteMinCategories {
		return false, fmt.Errorf("分类只有 %d 个（下限 %d），像是残缺数据", list.Categories(), geoSiteMinCategories)
	}
	// 整数比较：缩水正好三成照收，多一条就拒（浮点 0.7 在边界上会差一条）
	if hasPrev && prev.Rows6 > 0 && list.Entries()*100 < prev.Rows6*(100-geoSiteMaxShrinkPct) {
		return false, fmt.Errorf("条目从 %d 降到 %d，缩水超过 %d%%，不替换", prev.Rows6, list.Entries(), geoSiteMaxShrinkPct)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(got.body); err != nil {
		return false, err
	}
	if err := zw.Close(); err != nil {
		return false, err
	}
	meta := repo.IPIntelDatasetMeta{
		ID: uuid.New(), Source: geoSiteSource, FetchedAt: now, SourceETag: got.etag, SourceModified: got.modified,
		SHA256: want, SizeBytes: gz.Len(), Rows4: list.Categories(), Rows6: list.Entries(), Active: true,
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.repo.StoreIPIntelDataset(ctx, repo.IPIntelDatasetInsert{IPIntelDatasetMeta: meta, Data: gz.Bytes()}); err != nil {
			return err
		}
		if err := s.repo.RecordIPIntelSuccess(ctx, geoSiteSource, now); err != nil {
			return err
		}
		s.MarkConfigChanged(ctx)
		return nil
	})
	if err != nil {
		return false, err
	}
	s.geoSite.mu.Lock()
	s.geoSite.sha, s.geoSite.list = want, list
	s.geoSite.mu.Unlock()
	plog.From(ctx).Info("geosite 域名表已更新", zap.Int("categories", list.Categories()), zap.Int("entries", list.Entries()))
	return true, nil
}

// syncGeoSite 比对库里的生效版，换了就读出来解析；生效版读不出来时退回上一版。读库失败沿用手里的。
func (s *Service) syncGeoSite(ctx context.Context) {
	metas, err := s.repo.ListIPIntelMeta(ctx, geoSiteSource)
	if err != nil {
		plog.From(ctx).Warn("读 geosite 数据状态失败，沿用已加载的", zap.Error(err))
		return
	}
	// 生效版在前，其余按入库时间新到旧（ListIPIntelMeta 的顺序）
	ordered := make([]repo.IPIntelDatasetMeta, 0, len(metas))
	for _, active := range []bool{true, false} {
		for _, m := range metas {
			if m.Active == active {
				ordered = append(ordered, m)
			}
		}
	}
	s.geoSite.mu.Lock()
	cur := s.geoSite.sha
	s.geoSite.mu.Unlock()
	for i, m := range ordered {
		if m.SHA256 == cur {
			return // 已是这一版（生效版读不出来时已退在这一版上，不反复重读）
		}
		list, err := s.readGeoSite(ctx, m)
		if err != nil {
			plog.From(ctx).Error("geosite 数据读不出来", zap.String("id", m.ID.String()), zap.Bool("fallback", i > 0), zap.Error(err))
			continue
		}
		s.geoSite.mu.Lock()
		s.geoSite.sha, s.geoSite.list = m.SHA256, list
		s.geoSite.mu.Unlock()
		return
	}
}

func (s *Service) readGeoSite(ctx context.Context, m repo.IPIntelDatasetMeta) (*geosite.List, error) {
	data, err := s.repo.IPIntelData(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("不是 gzip: %w", err)
	}
	defer zr.Close()
	plain, err := io.ReadAll(&plainLimit{r: zr, n: s.geoSite.limit()})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(plain)
	if hex.EncodeToString(sum[:]) != m.SHA256 {
		return nil, errors.New("校验和不符")
	}
	return geosite.Parse(plain)
}

// geoSiteRuleSet 返回一个 geosite 值（分类名，可带 @属性）的规则集。还没有数据时暂缓（errRuleSetPending）：
// 节点照旧跑现有配置，worker 拉到数据推进配置纪元后自动下发。
func (s *Service) geoSiteRuleSet(value string) (RuleSetData, error) {
	s.geoSite.mu.Lock()
	sha, list := s.geoSite.sha, s.geoSite.list
	s.geoSite.mu.Unlock()
	if list == nil {
		return RuleSetData{}, fmt.Errorf("%w：域名表还没拿到（面板发现有启用的规则用到它后，10 分钟内会去下载 v2fly 域名表；后台开关「暂停下载域名分类数据」开着时不下载）", errRuleSetPending)
	}
	return s.ruleSets.load("geosite:"+value, sha, func() (RuleSetData, error) {
		name, attr, _ := strings.Cut(value, "@")
		e, ok := list.Expand(name, attr)
		if !ok {
			return RuleSetData{}, fmt.Errorf("域名分类里没有 %q", name)
		}
		if e.Empty() {
			return RuleSetData{}, fmt.Errorf("域名分类 %s 展开后没有可用条目（正则条目节点不支持）", value)
		}
		return encodeRuleSet("geosite "+value, domainRuleSet{Domain: e.Domain, DomainSuffix: e.Suffix, DomainKeyword: e.Keyword})
	})
}
