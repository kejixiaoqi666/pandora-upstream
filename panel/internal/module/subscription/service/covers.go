package service

// 订阅伪装域名与私有 DoH：订阅里节点 server 写伪装域名，真实入口地址（IPv4、IPv6）只由订阅链接下的 DoH 解析出来。
//
//   - 链接形状 <订阅链接>/dns-query：令牌就是订阅令牌，不另发密钥，换链接即吊销，认证与拉取同一条路径（authenticate）。
//   - 只回答这份订阅自己线路对应的伪装域名：别的套餐的入口地址不会经这里泄露。
//   - 伪装域名表属 node 模块，经 NodeSource.CoverHosts 取，本进程快照 30 秒。

import (
	"context"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

const (
	coverTTL = 30 * time.Second
	// DefaultDoHLimitPerHour 是每份凭据每小时的 DoH 查询上限缺省值：客户端每次连节点域名最多查 A 与 AAAA 两条，解析结果会按 TTL 缓存。
	// 多人共用一份凭据（如把令牌写进第三方面板的模板）时不够用，可经配置 subscription.doh_limit_per_hour 放宽。
	DefaultDoHLimitPerHour = 1800
	// dohMaxMsg 是一条 DNS 查询报文的上限（字节）；正常查询几十字节。
	dohMaxMsg = 512
	dohPath   = "/dns-query"
)

// coverCache 是伪装域名表的进程内快照。零值可用。刷新失败时沿用旧快照，从没成功过才报错。
type coverCache struct {
	mu   sync.Mutex
	m    map[string]string
	at   time.Time
	have bool
}

func (c *coverCache) get(ctx context.Context, src NodeSource, now time.Time) (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.have && now.Sub(c.at) < coverTTL {
		return c.m, nil
	}
	m, err := src.CoverHosts(ctx)
	if err != nil {
		if c.have {
			return c.m, nil
		}
		return nil, err
	}
	c.m, c.at, c.have = m, now, true
	return m, nil
}

// dohURLFor 在有伪装域名时给出这份订阅专属的 DoH 地址；没有伪装域名返回空串。
// 配了 dohBase（配置 subscription.doh_base_url）就用它拼，订阅里不出现面板或订阅域名；没配沿用订阅链接。
func dohURLFor(dohBase, prefix, token, subscribeURL string, covers map[string]string) string {
	if len(covers) == 0 {
		return ""
	}
	if dohBase != "" {
		return linkURL(dohBase, prefix, token) + dohPath
	}
	if subscribeURL == "" {
		return ""
	}
	return subscribeURL + dohPath
}

// dohBackupURLsFor 给这份订阅的备用私有 DoH 地址：配置 subscription.doh_backup_base_urls 里每个前缀都拼上同一个订阅前缀与令牌，
// 备用入口转发到同一个面板，所以令牌通用；没有伪装域名时为空。
func dohBackupURLsFor(bases []string, prefix, token string, covers map[string]string) []string {
	if len(covers) == 0 || len(bases) == 0 {
		return nil
	}
	out := make([]string, 0, len(bases))
	for _, b := range bases {
		out = append(out, linkURL(b, prefix, token)+dohPath)
	}
	return out
}

// dnsBackupsFor 给备用明文 DNS（配置 subscription.dns_backup_servers）；没有伪装域名时为空。
// 它们没有令牌，只答伪装域名（配置里写的是只答这些名字的 DNS 服务）。
func dnsBackupsFor(servers []string, covers map[string]string) []string {
	if len(covers) == 0 {
		return nil
	}
	return servers
}

// appendAddr 去重追加；同一个地址不会因为既是线路地址又在表里而答两遍。
func appendAddr(list []netip.Addr, a netip.Addr) []netip.Addr {
	for _, x := range list {
		if x == a {
			return list
		}
	}
	return append(list, a)
}

// DoHRequest 是一次私有 DoH 查询：订阅链接的前缀与令牌，加 DNS 查询报文。
type DoHRequest struct {
	Prefix string
	Token  string
	Msg    []byte
}

// ResolveDoH 回答一次私有 DoH 查询。认证不过（含订阅已过期）一律 ErrPullDenied，由 handler 回伪装 404；
// 超限返回 errs.RateLimited；报文不合法返回错误（handler 回 400）。
func (s *Service) ResolveDoH(ctx context.Context, req DoHRequest) ([]byte, error) {
	d, err := s.needDelivery()
	if err != nil {
		return nil, err
	}
	if s.nodes == nil {
		return nil, ErrDeliveryUnavailable
	}
	// 站点级密钥（pdk- 开头）走自己的通道：不属于任何订阅，答伪装域名表全表（doh_keys.go）
	if strings.HasPrefix(req.Token, dohKeyTokenPrefix) {
		return s.resolveKeyDoH(ctx, d, req)
	}
	// 回不来的拒绝（令牌不存在、已吊销过了宽限）缓存几分钟：停用的共用令牌每小时被问几千次，不必次次查库（doh_denied.go）
	if s.dohDenied.has(req.Token) {
		return nil, ErrPullDenied
	}
	auth, err := s.authenticate(ctx, d, req.Prefix, req.Token, render.UAFamily(reqmeta.From(ctx).UserAgent), FetchViaDoH)
	if err != nil {
		if auth.gone {
			s.dohDenied.add(req.Token)
		}
		return nil, err
	}
	if auth.verdict != pullLive && auth.verdict != pullGrantOnly {
		return nil, ErrPullDenied
	}
	// 报文不合法放在认证之后：没有有效令牌的探测者不论发什么都只得到「路径不存在」
	if len(req.Msg) == 0 || len(req.Msg) > dohMaxMsg {
		return nil, ErrBadDNS
	}
	limit := d.DoHLimitPerHour
	if limit <= 0 {
		limit = DefaultDoHLimitPerHour
	}
	if err := d.Limiter.Allow(ctx, ratelimit.FixedWindow("sub_doh", limit, time.Hour), auth.row.CredentialID.String()); err != nil {
		return nil, err
	}
	covers, err := s.covers.get(ctx, s.nodes, s.clock())
	if err != nil {
		return nil, err
	}
	nodes, err := s.deliverableNodes(ctx, auth.row, auth.owner, auth.verdict == pullGrantOnly)
	if err != nil {
		return nil, err
	}
	hit := make(map[string]struct{})
	for _, n := range nodes {
		if cover := covers[n.Host]; cover != "" {
			hit[cover] = struct{}{}
		}
	}
	// 同一个伪装域名在表里挂的另一族地址（IPv6）也答出去：只补这份订阅已命中的域名，不泄露别的条目；
	// 地址写成域名的条目在这里现解析（doh_resolve.go）
	byName, short := s.coverAnswers(ctx, covers, hit)
	return answerCover(req.Msg, byName, dohTTLFor(short))
}
