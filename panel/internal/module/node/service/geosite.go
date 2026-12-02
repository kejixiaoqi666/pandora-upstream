package service

// 分流的 geosite 条件（pdnd 批 1c-2）：v2fly 社区域名表（dlc.dat）由 worker 定时拉取、校验后存进 ip_intel_datasets
// （source=geosite，gzip 原文；rows4 记分类数、rows6 记条目数，其余计数记 0），上一版留作回滚。
// 下发进程在组装配置时、第一次遇到 geosite 条件才比对库里的生效版（一条小查询），换了就重新解析；新数据入库后推进配置纪元，各进程随即重算。
// 某个分类按需展开成规则集（完整域名 / 后缀 / 关键字；正则节点不支持，跳过），按（值, 数据摘要）缓存。

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/geosite"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/safehttp"
)

const (
	geoSiteSource      = "geosite"
	geoSiteDatURL      = "https://github.com/v2fly/domain-list-community/releases/latest/download/dlc.dat"
	geoSiteMaxDownload = 32 << 20 // 实测 2026-11 约 2.4 MB
	geoSiteMaxPlain    = 64 << 20
	// 下限取 2026-11 实测（1558 个分类、11.4 万条）的三分之一上下；条目相对旧版缩水超过三成拒绝替换。
	geoSiteMinCategories = 500
	geoSiteMaxShrink     = 0.3
	geoSiteUserAgent     = "pandora-panel-geosite/1"
	geoSiteMaxRedirects  = 5
)

// geoSiteRT 是 geosite 数据的运行态，零值可用。refreshMu 串行化拉取；mu 保护已加载的数据。
type geoSiteRT struct {
	refreshMu sync.Mutex
	datURL    string
	http      *http.Client

	mu   sync.Mutex
	sha  string
	list *geosite.List
}

func (g *geoSiteRT) client() (string, *http.Client) {
	url, c := g.datURL, g.http
	if url == "" {
		url = geoSiteDatURL
	}
	if c == nil {
		base := safehttp.Client(false)
		c = &http.Client{Transport: base.Transport, CheckRedirect: geoSiteRedirect, Timeout: ipListFetchTimeout}
	}
	return url, c
}

// geoSiteRedirect 放行 GitHub 发布地址的跳转（releases/latest/download 固定先 302 到资源域名）：
// 只跟 https、最多 geoSiteMaxRedirects 次；拨号仍走 safehttp 的防 SSRF 检查，跳到内网照样拦。
func geoSiteRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= geoSiteMaxRedirects {
		return fmt.Errorf("跳转超过 %d 次", geoSiteMaxRedirects)
	}
	if req.URL.Scheme != "https" {
		return fmt.Errorf("跳转到非 https 地址（%s）", req.URL.Scheme)
	}
	return nil
}

// UseGeoSiteSource 换 dlc.dat 的地址与 HTTP 客户端（测试用；生产用缺省）。校验和文件地址是 dat 地址加 .sha256sum。
func (s *Service) UseGeoSiteSource(datURL string, c *http.Client) {
	s.geoSite.refreshMu.Lock()
	defer s.geoSite.refreshMu.Unlock()
	s.geoSite.datURL, s.geoSite.http = datURL, c
}

// RefreshGeoSite 拉一次域名表并在合格时替换生效版：先取发布方的校验和，与生效版相同就不下载；
// 下载后核对校验和、完整解析、检查规模，入库后推进配置纪元。返回是否换了新数据；失败时旧数据不动。
func (s *Service) RefreshGeoSite(ctx context.Context) (bool, error) {
	s.geoSite.refreshMu.Lock()
	defer s.geoSite.refreshMu.Unlock()
	changed, err := s.refreshGeoSite(ctx)
	if err != nil {
		reason := strings.ToValidUTF8(err.Error(), "")
		if len(reason) > ipIntelFailReasonMax {
			reason = strings.ToValidUTF8(reason[:ipIntelFailReasonMax], "")
		}
		plog.From(ctx).Warn("geosite 刷新失败，继续使用旧数据", zap.Error(err))
		if rerr := s.repo.RecordIPIntelFailure(context.WithoutCancel(ctx), geoSiteSource, reason, s.now().UTC()); rerr != nil {
			plog.From(ctx).Warn("记录 geosite 刷新失败状态出错", zap.Error(rerr))
		}
	}
	return changed, err
}

func (s *Service) refreshGeoSite(ctx context.Context) (bool, error) {
	now := s.now().UTC()
	url, c := s.geoSite.client()
	prev, hasPrev, err := s.repo.ActiveIPIntelMeta(ctx, geoSiteSource)
	if err != nil {
		return false, err
	}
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
	got, err := fetchConditional(ctx, c, url, repo.IPIntelDatasetMeta{}, false, geoSiteMaxDownload, true, geoSiteUserAgent)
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
	if hasPrev && prev.Rows6 > 0 && float64(list.Domains()) < float64(prev.Rows6)*(1-geoSiteMaxShrink) {
		return false, fmt.Errorf("条目从 %d 降到 %d，缩水超过 %.0f%%，不替换", prev.Rows6, list.Domains(), geoSiteMaxShrink*100)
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
		SHA256: want, SizeBytes: gz.Len(), Rows4: list.Categories(), Rows6: list.Domains(), Active: true,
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
	plog.From(ctx).Info("geosite 已更新", zap.Int("categories", list.Categories()), zap.Int("domains", list.Domains()))
	return true, nil
}

// syncGeoSite 比对库里的生效版，换了就读出来解析；生效版读不出来时退回上一版。读库失败沿用手里的。
func (s *Service) syncGeoSite(ctx context.Context) {
	metas, err := s.repo.ListIPIntelMeta(ctx, geoSiteSource)
	if err != nil {
		plog.From(ctx).Warn("读 geosite 数据状态失败，沿用已加载的", zap.Error(err))
		return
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
	if len(ordered) == 0 {
		return
	}
	s.geoSite.mu.Lock()
	cur := s.geoSite.sha
	s.geoSite.mu.Unlock()
	if cur == ordered[0].SHA256 {
		return
	}
	for i, m := range ordered {
		if m.SHA256 == cur {
			return // 生效版读不出来、已退在这一版上，不反复重读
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
	plain, err := io.ReadAll(&plainLimit{r: zr, n: geoSiteMaxPlain})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(plain)
	if hex.EncodeToString(sum[:]) != m.SHA256 {
		return nil, errors.New("校验和不符")
	}
	return geosite.Parse(plain)
}

// geoSiteRuleSet 返回一个 geosite 值（分类名，可带 @属性）的规则集。
func (s *Service) geoSiteRuleSet(value string) (RuleSetData, error) {
	s.geoSite.mu.Lock()
	sha, list := s.geoSite.sha, s.geoSite.list
	s.geoSite.mu.Unlock()
	if list == nil {
		return RuleSetData{}, errors.New("面板还没有 geosite 数据（worker 每 6 小时拉一次 v2fly 域名表，首次拉到后可用）")
	}
	key := "geosite:" + value
	if hit, ok := s.ruleSets.get(key, sha); ok {
		return hit.data, hit.err
	}
	name, attr, _ := strings.Cut(value, "@")
	data, err := encodeGeoSite(list, name, attr, value)
	s.ruleSets.put(key, cachedRuleSet{version: sha, data: data, err: err})
	return data, err
}

func encodeGeoSite(list *geosite.List, name, attr, value string) (RuleSetData, error) {
	e, ok := list.Expand(name, attr)
	if !ok {
		return RuleSetData{}, fmt.Errorf("geosite 没有分类 %q", name)
	}
	if e.Empty() {
		return RuleSetData{}, fmt.Errorf("geosite %s 展开后没有可用条目（正则条目节点不支持）", value)
	}
	body, err := json.Marshal(struct {
		Domain        []string `json:"domain,omitempty"`
		DomainSuffix  []string `json:"domain_suffix,omitempty"`
		DomainKeyword []string `json:"domain_keyword,omitempty"`
	}{e.Domain, e.Suffix, e.Keyword})
	if err != nil {
		return RuleSetData{}, err
	}
	if len(body) > maxRuleSetBytes {
		return RuleSetData{}, fmt.Errorf("geosite %s 的条目太多（%d 字节，上限 %d 字节），不能用作分流条件", value, len(body), maxRuleSetBytes)
	}
	sum := sha256.Sum256(body)
	return RuleSetData{SHA256: hex.EncodeToString(sum[:]), Content: body}, nil
}
