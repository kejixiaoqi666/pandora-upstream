// Package crowdsec 是 CrowdSec 本地 API（LAPI）的拦截器（bouncer）兼容客户端（DEF-602，docs/node-defense/DESIGN.md §9）：
// 只做一件事——把 LAPI 的决定流（GET /v1/decisions/stream）读进来，映射成灰名单条目。
//
// 灰名单语义是「只降级、不封禁」：无论 LAPI 给的决定类型是什么（ban、captcha、throttle……），映射结果的级别只会是 L2 或 L3，
// 永远没有 L4 及以上；国家与 AS 范围的决定无法落到具体前缀，一律忽略；过宽的网段忽略。这条上限由 TestMapNeverExceedsL3 守着。
// LAPI 的内容来自外部（社区黑名单会混进误报与共享出口），所以它只能影响「未认证来源在节点上的限制强度」，不能删人、不能封人。
//
// API 密钥只放在请求头里，不进错误信息、不进日志。
package crowdsec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// 映射出的灰名单级别（与节点 defrules 的 LevelDegrade / LevelTarpit 一致）。
const (
	LevelDegrade uint8 = 2
	LevelTarpit  uint8 = 3
)

// 上限。决定流来自外部，条数与字节数都要卡。
const (
	MaxBodyBytes   int64 = 32 << 20
	MaxStreamItems       = 200_000
	MaxStoredGrey        = 100_000
	MinRemaining         = time.Minute    // 剩余不到这么久的决定不值得下发
	MaxRemaining         = 24 * time.Hour // 映射出的灰名单最长挂这么久（面板每次编译重新断言）
	minBits4             = 16             // 范围决定的前缀下限：IPv4 /16
	minBits6             = 32             // IPv6 /32
	userAgent            = "pandora-panel-crowdsec/1"
)

// Decision 是 LAPI 返回的一条决定（只取需要的字段）。
type Decision struct {
	Origin    string `json:"origin"`
	Scenario  string `json:"scenario"`
	Scope     string `json:"scope"`
	Type      string `json:"type"`
	Value     string `json:"value"`
	Duration  string `json:"duration"`
	Simulated bool   `json:"simulated"`
}

// Stream 是一次 stream 响应：新增与撤销。
type Stream struct {
	New     []Decision `json:"new"`
	Deleted []Decision `json:"deleted"`
}

// Client 是 LAPI 客户端。
type Client struct {
	base *url.URL
	key  string
	hc   *http.Client
}

// ErrBadResponse 表示 LAPI 的响应不合规。信息里不含密钥。
var ErrBadResponse = errors.New("crowdsec: 响应不合规")

// New 校验地址与密钥并建客户端。地址必须是 http / https、没有用户信息、查询与片段；密钥不能为空、不能含空白与控制字符。
func New(baseURL, apiKey string, hc *http.Client) (*Client, error) {
	baseURL = strings.TrimSpace(baseURL)
	u, err := url.Parse(baseURL)
	if err != nil || strings.ContainsAny(baseURL, " \t\r\n\x00") || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("crowdsec: 地址必须是 http(s)://主机[:端口][/路径]，不带用户信息、查询与片段")
	}
	if apiKey == "" || len(apiKey) > 256 || strings.ContainsAny(apiKey, " \t\r\n\x00") {
		return nil, errors.New("crowdsec: API 密钥为空或含非法字符")
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return &Client{base: u, key: apiKey, hc: hc}, nil
}

// Stream 取决定流。startup 为真时 LAPI 返回当前全部有效决定，否则只返回自上次调用以来的增量（由 LAPI 按密钥记状态）。
func (c *Client) Stream(ctx context.Context, startup bool) (Stream, error) {
	u := *c.base
	u.Path += "/v1/decisions/stream"
	q := url.Values{}
	q.Set("startup", fmt.Sprint(startup))
	q.Set("scopes", "ip,range")
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Stream{}, err
	}
	req.Header.Set("X-Api-Key", c.key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.hc.Do(req)
	if err != nil {
		return Stream{}, fmt.Errorf("crowdsec: 请求失败: %s", scrub(err, c.key))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return Stream{}, fmt.Errorf("crowdsec: LAPI 返回 %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBodyBytes+1))
	if err != nil {
		return Stream{}, fmt.Errorf("crowdsec: 读取响应失败: %s", scrub(err, c.key))
	}
	if int64(len(body)) > MaxBodyBytes {
		return Stream{}, fmt.Errorf("%w: 超过 %d 字节", ErrBadResponse, MaxBodyBytes)
	}
	var st Stream
	if err := json.Unmarshal(body, &st); err != nil {
		return Stream{}, fmt.Errorf("%w: 不是合法的 JSON", ErrBadResponse)
	}
	if len(st.New)+len(st.Deleted) > MaxStreamItems {
		return Stream{}, fmt.Errorf("%w: 决定条数超过 %d", ErrBadResponse, MaxStreamItems)
	}
	return st, nil
}

// scrub 去掉错误文本里可能出现的密钥。
func scrub(err error, key string) string {
	return strings.ReplaceAll(err.Error(), key, "***")
}

// Grey 是一条映射后的灰名单条目。
type Grey struct {
	Prefix netip.Prefix
	Level  uint8
	Until  time.Time
}

// SkipReason 是决定没有被映射的原因。
type SkipReason string

const (
	SkipNone      SkipReason = ""
	SkipSimulated SkipReason = "simulated" // 模拟模式的决定不执行
	SkipScope     SkipReason = "scope"     // 不是 ip / range（国家、AS 等落不到具体前缀）
	SkipValue     SkipReason = "value"     // 值解析不出
	SkipTooWide   SkipReason = "too_wide"  // 范围太宽
	SkipDuration  SkipReason = "duration"  // 时长解析不出
	SkipExpired   SkipReason = "expired"   // 剩余不足
)

// Map 把一条决定映射成灰名单条目。级别只会是 L2 或 L3：ban 且场景像扫描 / 探测（scenario 含 scan、prob（probe、probing）、crawl、enumerat）是 L3，
// 其余（别的 ban、captcha、throttle……）一律 L2。
func Map(d Decision, now time.Time) (Grey, SkipReason) {
	if d.Simulated {
		return Grey{}, SkipSimulated
	}
	scope := strings.ToLower(d.Scope)
	if scope != "ip" && scope != "range" {
		return Grey{}, SkipScope
	}
	p, ok := parseValue(scope, d.Value)
	if !ok {
		return Grey{}, SkipValue
	}
	if scope == "range" && (p.Addr().Is4() && p.Bits() < minBits4 || p.Addr().Is6() && p.Bits() < minBits6) {
		return Grey{}, SkipTooWide
	}
	dur, err := time.ParseDuration(strings.TrimSpace(d.Duration))
	if err != nil {
		return Grey{}, SkipDuration
	}
	if dur < MinRemaining {
		return Grey{}, SkipExpired
	}
	if dur > MaxRemaining {
		dur = MaxRemaining
	}
	return Grey{Prefix: p, Level: levelFor(d), Until: now.Add(dur)}, SkipNone
}

func parseValue(scope, v string) (netip.Prefix, bool) {
	v = strings.TrimSpace(v)
	if scope == "ip" {
		a, err := netip.ParseAddr(v)
		if err != nil {
			return netip.Prefix{}, false
		}
		a = a.Unmap().WithZone("")
		return netip.PrefixFrom(a, a.BitLen()), true
	}
	p, err := netip.ParsePrefix(v)
	if err != nil {
		return netip.Prefix{}, false
	}
	a := p.Addr()
	bits := p.Bits()
	if a.Is4In6() {
		bits -= 96 // 小于 96 的写法没覆盖到 IPv4 部分，得到负数，PrefixFrom 给无效前缀，下面的 IsValid 拒绝
	}
	q := netip.PrefixFrom(a.Unmap().WithZone(""), bits).Masked()
	return q, q.IsValid()
}

func levelFor(d Decision) uint8 {
	if strings.EqualFold(d.Type, "ban") {
		s := strings.ToLower(d.Scenario)
		for _, w := range []string{"scan", "prob", "crawl", "enumerat"} {
			if strings.Contains(s, w) {
				return LevelTarpit
			}
		}
	}
	return LevelDegrade
}

// Store 是内存里的决定集合。LAPI 本身是真相：进程重启后用 startup=true 重新拿全量，所以不落库。
type Store struct {
	mu      sync.Mutex
	m       map[string]Grey
	dropped int
	synced  time.Time
}

func key(d Decision) string { return strings.ToLower(d.Scope) + "|" + strings.TrimSpace(d.Value) }

// Applied 是一次应用的结果。
type Applied struct {
	Added, Removed, Dropped int
	Skipped                 map[SkipReason]int
}

// Apply 应用一次 stream。startup 为真先清空（全量替换），否则在现有集合上加删。超过 MaxStoredGrey 的新增被丢弃并计数。
func (s *Store) Apply(st Stream, startup bool, now time.Time) Applied {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil || startup {
		s.m = map[string]Grey{}
	}
	res := Applied{Skipped: map[SkipReason]int{}}
	for _, d := range st.Deleted {
		k := key(d)
		if _, ok := s.m[k]; ok {
			delete(s.m, k)
			res.Removed++
		}
	}
	for _, d := range st.New {
		g, why := Map(d, now)
		if why != SkipNone {
			res.Skipped[why]++
			continue
		}
		k := key(d)
		if _, exists := s.m[k]; !exists && len(s.m) >= MaxStoredGrey {
			res.Dropped++
			continue
		}
		s.m[k] = g
		res.Added++
	}
	s.dropped += res.Dropped
	s.synced = now
	return res
}

// Active 返回此刻仍有至少 MinRemaining 剩余的条目：同前缀合并（留较高级别，同级留到期更晚的），按前缀排序，结果确定。
func (s *Store) Active(now time.Time) []Grey {
	s.mu.Lock()
	defer s.mu.Unlock()
	merged := map[netip.Prefix]Grey{}
	for _, g := range s.m {
		if g.Until.Sub(now) < MinRemaining {
			continue
		}
		if old, ok := merged[g.Prefix]; !ok || g.Level > old.Level || g.Level == old.Level && g.Until.After(old.Until) {
			merged[g.Prefix] = g
		}
	}
	out := make([]Grey, 0, len(merged))
	for _, g := range merged {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Prefix, out[j].Prefix
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c < 0
		}
		return a.Bits() < b.Bits()
	})
	return out
}

// Status 是同步状态，给后台与告警用。
type Status struct {
	Entries  int
	Dropped  int // 累计因容量被丢弃的新增
	SyncedAt time.Time
}

// Status 返回当前状态。
func (s *Store) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Status{Entries: len(s.m), Dropped: s.dropped, SyncedAt: s.synced}
}
