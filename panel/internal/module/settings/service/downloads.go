// 客户端下载（downloads 组）设置：按系统列出 App 的官方下载地址，用户端「添加到 App」里给下载入口。
package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 客户端下载这一组的键与审计动作。
const (
	keyDownloadsApps     = "downloads.apps" // []DownloadApp，最多 DownloadsMax 条，缺省空（用户端不给下载入口）
	auditDownloadsChange = "downloads.settings_changed"
)

// 下载地址列表的上限（按字符数）。
const (
	DownloadsMax        = 24
	DownloadNameMax     = 40
	DownloadURLMax      = 500
	downloadPlatformMsg = "系统要选 iPhone / iPad、安卓、Mac、Windows 之一"
)

// 下载地址对应的系统；与用户端 `Device`（customer/screens/common/clients.ts）同值。
const (
	DownloadPlatformIOS     = "ios"
	DownloadPlatformAndroid = "android"
	DownloadPlatformMac     = "mac"
	DownloadPlatformWindows = "windows"
)

var downloadPlatforms = []string{DownloadPlatformIOS, DownloadPlatformAndroid, DownloadPlatformMac, DownloadPlatformWindows}

// DownloadApp 是一条下载地址：某个系统上某个 App 的官方下载页。库里按 JSON 数组存（[{"platform":…,"name":…,"url":…}]）。
type DownloadApp struct {
	Platform string `json:"platform"`
	Name     string `json:"name"`
	URL      string `json:"url"`
}

// Downloads 是客户端下载设置。Apps 永不为 nil。
type Downloads struct {
	Apps []DownloadApp
}

// decodeDownloads 按缺省值（空列表）解出下载设置。
func decodeDownloads(vals map[string]json.RawMessage) (Downloads, error) {
	apps, err := decodeOr(vals, keyDownloadsApps, []DownloadApp{})
	if err != nil {
		return Downloads{}, err
	}
	if apps == nil {
		apps = []DownloadApp{}
	}
	return Downloads{Apps: apps}, nil
}

// Downloads 读取客户端下载设置（后台页面用，库里的值解不开就按内部错误返回）。
func (s *Service) Downloads(ctx context.Context) (Downloads, error) {
	vals, err := s.store.Values(ctx, []string{keyDownloadsApps})
	if err != nil {
		return Downloads{}, err
	}
	return decodeDownloads(vals)
}

// PublicDownloads 是给用户端的读法：每条再按写入时的规则过一遍，不合规的（库里被手工改过、或规则收紧前存的）丢掉，
// 不让一条坏地址变成用户端上的链接。
func (s *Service) PublicDownloads(ctx context.Context) (Downloads, error) {
	d, err := s.Downloads(ctx)
	if err != nil {
		return Downloads{}, err
	}
	out := make([]DownloadApp, 0, len(d.Apps))
	for _, a := range d.Apps {
		a = normalizeDownloadApp(a)
		if len(validateDownloadApp(a)) == 0 {
			out = append(out, a)
		}
	}
	return Downloads{Apps: out}, nil
}

// SetDownloads 在锁住本组各行的事务里整份替换下载地址列表；没变不写、不审计。
func (s *Service) SetDownloads(ctx context.Context, apps []DownloadApp) error {
	next := make([]DownloadApp, len(apps))
	for i, a := range apps {
		next[i] = normalizeDownloadApp(a)
	}
	if err := validateDownloads(next); err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		vals, err := s.store.LockValues(ctx, []string{keyDownloadsApps})
		if err != nil {
			return err
		}
		old, err := decodeDownloads(vals)
		if err != nil {
			return err
		}
		if slices.Equal(old.Apps, next) {
			return nil
		}
		if err := s.writeChanges(ctx, []change{{key: keyDownloadsApps, value: next}}); err != nil {
			return err
		}
		// 整份最长约 24 条 × 600 字符，前后两份加起来可能超过审计 data 的 16KB 上限：只记条数、「系统:名称」清单与摘要
		if err := s.writeAudit(ctx, auditDownloadsChange, auditResourceSettings, map[string]any{
			"group": "downloads",
			"before": map[string]any{
				keyDownloadsApps + "_count":  len(old.Apps),
				keyDownloadsApps + "_apps":   downloadLabels(old.Apps),
				keyDownloadsApps + "_sha256": downloadsDigest(old.Apps),
			},
			"after": map[string]any{
				keyDownloadsApps + "_count":  len(next),
				keyDownloadsApps + "_apps":   downloadLabels(next),
				keyDownloadsApps + "_sha256": downloadsDigest(next),
			},
		}); err != nil {
			return err
		}
		// 用户端首页的「下载 App」一节随首页快照缓存（app/customer_home_extras.go），提交后同首页设置一样失效
		s.homeChanged(ctx)
		return nil
	})
}

func normalizeDownloadApp(a DownloadApp) DownloadApp {
	return DownloadApp{
		Platform: strings.TrimSpace(a.Platform),
		Name:     strings.TrimSpace(a.Name),
		URL:      strings.TrimSpace(a.URL),
	}
}

// downloadLabels 是「系统:名称」清单，审计里看出加了、删了哪些 App。
func downloadLabels(apps []DownloadApp) []string {
	out := make([]string, len(apps))
	for i, a := range apps {
		out[i] = a.Platform + ":" + a.Name
	}
	return out
}

// downloadsDigest 是整份列表的 JSON 的 SHA-256（小写 hex），审计里用来看出改没改（改地址不改名称时清单不变）。
func downloadsDigest(apps []DownloadApp) string {
	b, _ := json.Marshal(apps) // 只有字符串字段，不会失败
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// validateDownloadApp 校验一条，返回 字段名 → 提示（字段名是条目内的 platform / name / url）。
func validateDownloadApp(a DownloadApp) map[string]string {
	fields := map[string]string{}
	if !slices.Contains(downloadPlatforms, a.Platform) {
		fields["platform"] = downloadPlatformMsg
	}
	switch {
	case a.Name == "":
		fields["name"] = "App 名称必填"
	case utf8.RuneCountInString(a.Name) > DownloadNameMax:
		fields["name"] = "App 名称最多 40 个字"
	case hasControl(a.Name):
		fields["name"] = "App 名称不能包含换行或控制字符"
	}
	if msg := downloadURLProblem(a.URL); msg != "" {
		fields["url"] = msg
	}
	return fields
}

// downloadURLProblem 只放行 https 的网页地址：不带用户名密码，不含空白与控制字符。
// 用户端把它渲染成链接，所以 javascript:、data:、http: 一律不要。
func downloadURLProblem(raw string) string {
	if raw == "" {
		return "下载地址必填"
	}
	if utf8.RuneCountInString(raw) > DownloadURLMax {
		return "下载地址最多 500 个字符"
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "下载地址不能含空格、换行或控制字符"
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "下载地址格式不对，要写成 https://… 的完整网址"
	}
	if u.Scheme != "https" {
		return "下载地址要以 https:// 开头"
	}
	if u.User != nil {
		return "下载地址不能带用户名或密码"
	}
	return ""
}

func validateDownloads(apps []DownloadApp) error {
	fields := map[string]string{}
	if len(apps) > DownloadsMax {
		fields["apps"] = "下载地址最多 24 条"
	}
	seen := map[string]bool{}
	for i, a := range apps {
		prefix := "apps." + strconv.Itoa(i) + "."
		for k, msg := range validateDownloadApp(a) {
			fields[prefix+k] = msg
		}
		key := a.Platform + "\x00" + strings.ToLower(a.Name)
		if a.Name != "" && seen[key] {
			if _, bad := fields[prefix+"name"]; !bad {
				fields[prefix+"name"] = "同一个系统下这个 App 已经有一条了"
			}
		}
		seen[key] = true
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	return nil
}
