package service

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// 系统状态里「运维看板」类的四个组件：磁盘、后台作业、订阅拉取、对外证书。
// 它们回答的都是「面板没坏、但再不管就要坏了」：盘快满了、定时任务停了、没人拉订阅了、证书快过期了。
// 告警就在面板里：仪表盘「系统状态」卡把非 ok 的组件排在前面，不另发外部通知。

// 阈值。
const (
	diskWarnPercent = 80
	diskDownPercent = 90
	// 数据巡检每 30 分钟跑一次（report:integrity），它是后台定时作业是否还在跑的最便宜的探针：
	// 超过 90 分钟没有新结果多半是 worker 或调度停了；超过 6 小时按不可用算。
	jobsWarnAfter = 90 * time.Minute
	jobsDownAfter = 6 * time.Hour
	// 订阅拉取日志最近一条超过这么久，订阅入口多半坏了（或者真的没人用）；只告警，不判不可用。
	pullWarnAfter = 12 * time.Hour
	// 证书离到期不足这么多天告警 / 判不可用。
	certWarnDays = 14
	certDownDays = 3
	// 证书探测的拨号超时与结果缓存时间：TLS 握手比别的探测慢，且证书一小时内不会变。
	certDialTimeout = 4 * time.Second
	certCacheTTL    = time.Hour
	certMaxDomains  = 12
)

// statfs 可被测试替换。
var statfs = unix.Statfs

// PanelDomains 列出面板对外用的域名（官网、订阅域名分组、通信域名），由 app 装配；可以返回带 scheme 的地址。
type PanelDomains interface {
	PanelDomains(ctx context.Context) []string
}

// diskComponent 看根分区和备份目录所在分区的用量，取最紧的一个。读不到的路径跳过；全读不到为 unknown。
func (s *Service) diskComponent() Component {
	c := Component{Key: "disk", State: StateUnknown, Metrics: map[string]any{}}
	paths := []string{"/"}
	if s.opt.BackupDir != "" {
		paths = append(paths, s.opt.BackupDir)
	}
	worst := -1
	var free uint64
	for _, p := range paths {
		var st unix.Statfs_t
		if err := statfs(p, &st); err != nil || st.Blocks == 0 {
			continue
		}
		total := uint64(st.Blocks) * uint64(st.Bsize) //nolint:gosec // 块大小恒为正
		avail := uint64(st.Bavail) * uint64(st.Bsize) //nolint:gosec // 块大小恒为正
		used := int((total - avail) * 100 / total)    //nolint:gosec // 百分比，必在 0–100
		if used > worst {
			worst, free = used, avail
		}
	}
	if worst < 0 {
		c.Message = "读不到磁盘用量"
		return c
	}
	c.Metrics["used_percent"] = worst
	c.Metrics["free_bytes"] = free
	switch {
	case worst >= diskDownPercent:
		c.State, c.Message = StateDown, fmt.Sprintf("磁盘已用 %d%%，快写满了", worst)
	case worst >= diskWarnPercent:
		c.State, c.Message = StateWarn, fmt.Sprintf("磁盘已用 %d%%", worst)
	default:
		c.State = StateOK
	}
	return c
}

// jobsComponent 用数据巡检最近一次的时间判断后台定时作业还在不在跑。
func (s *Service) jobsComponent(ctx context.Context, now time.Time) Component {
	c := Component{Key: "jobs", State: StateUnknown, Metrics: map[string]any{}}
	items, err := s.integrityItems(ctx)
	if err != nil {
		c.Message = "读不到数据巡检记录"
		return c
	}
	var latest time.Time
	for _, it := range items {
		if it.CheckedAt.After(latest) {
			latest = it.CheckedAt
		}
	}
	if latest.IsZero() {
		c.Message = "数据巡检还没有跑过"
		return c
	}
	age := now.Sub(latest)
	c.Metrics["last_run_minutes"] = int(age / time.Minute)
	switch {
	case age >= jobsDownAfter:
		c.State, c.Message = StateDown, "后台定时作业超过 6 小时没有运行，检查 worker"
	case age >= jobsWarnAfter:
		c.State, c.Message = StateWarn, "后台定时作业超过 90 分钟没有运行，检查 worker"
	default:
		c.State = StateOK
	}
	return c
}

// pullComponent 看订阅拉取日志最近一条有多久：用户的客户端会定时更新订阅，长时间一条都没有说明入口出了问题。
func (s *Service) pullComponent(ctx context.Context, now time.Time) Component {
	c := Component{Key: "subscription_pull", State: StateUnknown, Metrics: map[string]any{}}
	at, err := s.deps.Subscriptions.LatestFetchAt(ctx)
	if err != nil {
		c.Message = "读不到订阅拉取记录"
		return c
	}
	if at == nil {
		c.Message = "还没有订阅拉取记录"
		return c
	}
	age := now.Sub(*at)
	c.Metrics["last_pull_minutes"] = int(age / time.Minute)
	if age >= pullWarnAfter {
		c.State, c.Message = StateWarn, fmt.Sprintf("订阅已经 %d 小时没有人拉取，检查订阅入口", int(age/time.Hour))
		return c
	}
	c.State = StateOK
	return c
}

// certCache 缓存证书探测结果（进程内，一小时）。
type certCache struct {
	mu   sync.Mutex
	at   time.Time
	comp Component
}

// certComponent 逐个域名握手一次，看用户实际会看到的证书还有几天到期（挡在前面的 CDN 证书也算：用户看到的就是它）。
// 域名取自官网、订阅域名分组、通信域名；握手失败的域名单独记，不影响别的。
func (s *Service) certComponent(ctx context.Context, now time.Time) Component {
	s.certs.mu.Lock()
	defer s.certs.mu.Unlock()
	if !s.certs.at.IsZero() && now.Sub(s.certs.at) < certCacheTTL {
		return s.certs.comp
	}
	c := Component{Key: "tls_certs", State: StateUnknown, Metrics: map[string]any{}}
	if s.deps.Domains == nil {
		c.Message = "没有接入域名清单"
		return c
	}
	hosts := hostsOf(s.deps.Domains.PanelDomains(ctx))
	if len(hosts) == 0 {
		c.Message = "没有配置对外域名"
		return c
	}
	results := make([]hostProbe, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = probeHost(ctx, h, now)
		}()
	}
	wg.Wait()
	minDays, bad, unresolved := 1<<30, []string{}, []string{}
	list := make([]map[string]any, 0, len(results))
	for i, r := range results {
		row := map[string]any{"host": hosts[i], "addresses": r.addrs, "days_left": nil, "error": ""}
		list = append(list, row)
		switch {
		case r.resolveErr != nil:
			row["error"] = "解析不到"
			unresolved = append(unresolved, hosts[i])
		case r.dialErr != nil:
			row["error"] = "连不上或证书无效"
			bad = append(bad, hosts[i])
		default:
			row["days_left"] = r.days
			minDays = min(minDays, r.days)
			if r.days < certWarnDays {
				bad = append(bad, fmt.Sprintf("%s（剩 %d 天）", hosts[i], r.days))
			}
		}
	}
	c.Metrics["domains"] = len(hosts)
	c.Metrics["hosts"] = list
	if minDays != 1<<30 {
		c.Metrics["min_days_left"] = minDays
	}
	switch {
	case len(unresolved) > 0:
		c.State, c.Message = StateDown, "域名解析不到："+strings.Join(unresolved, "、")
	case len(bad) == 0:
		c.State = StateOK
	case minDays < certDownDays:
		c.State, c.Message = StateDown, "证书快过期或连不上："+strings.Join(bad, "、")
	default:
		c.State, c.Message = StateWarn, "证书需要关注："+strings.Join(bad, "、")
	}
	s.certs.at, s.certs.comp = now, c
	return c
}

// hostProbe 是一个域名的探测结果：解析到的地址（排好序），解析失败、握手失败，叶子证书剩几天。
type hostProbe struct {
	addrs      []string
	resolveErr error
	dialErr    error
	days       int
}

// probeHost 先解析再握手；解析不到就不握手。测试替换。
var probeHost = func(ctx context.Context, host string, now time.Time) hostProbe {
	var p hostProbe
	if ip := net.ParseIP(host); ip != nil {
		p.addrs = []string{ip.String()}
	} else {
		lctx, cancel := context.WithTimeout(ctx, certDialTimeout)
		addrs, err := net.DefaultResolver.LookupHost(lctx, host)
		cancel()
		if err != nil || len(addrs) == 0 {
			p.addrs, p.resolveErr = []string{}, fmt.Errorf("解析 %s: %w", host, err)
			return p
		}
		sort.Strings(addrs)
		p.addrs = addrs
	}
	p.days, p.dialErr = certDaysLeft(ctx, host, now)
	return p
}

// hostsOf 把地址清单规整成去重、排序、有上限的主机名。IP 字面量和带端口的也收（取主机名，端口默认 443）。
func hostsOf(raw []string) []string {
	seen := map[string]struct{}{}
	for _, r := range raw {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if !strings.Contains(r, "://") {
			r = "https://" + r
		}
		u, err := url.Parse(r)
		if err != nil || u.Hostname() == "" {
			continue
		}
		seen[u.Hostname()] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for h := range seen {
		out = append(out, h)
	}
	sort.Strings(out)
	if len(out) > certMaxDomains {
		out = out[:certMaxDomains]
	}
	return out
}

// certDaysLeft 握手取叶子证书的到期时间。校验证书链由握手完成（不跳过校验），过期或不被信任的证书握手失败，按错误返回。
func certDaysLeft(ctx context.Context, host string, now time.Time) (int, error) {
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: certDialTimeout}, Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}
	ctx, cancel := context.WithTimeout(ctx, certDialTimeout)
	defer cancel()
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, "443"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return 0, fmt.Errorf("没有拿到证书")
	}
	return int(certs[0].NotAfter.Sub(now).Hours() / 24), nil
}

// AccessHealth 列出此刻成立的节点访问留证健康问题（久未上报、记不全）的服务器名，由 app 装配（属主是 access 模块）。
type AccessHealth interface {
	AccessIssues(ctx context.Context) (stale, lossy []string, err error)
}

// accessComponent：节点访问留证记录器的健康。告警就在这里（不另发外部通知）；只会是 ok / warn，不判不可用。
func (s *Service) accessComponent(ctx context.Context) Component {
	c := Component{Key: "node_access", State: StateUnknown, Metrics: map[string]any{}}
	if s.deps.Access == nil {
		c.Message = "没有接入节点访问留证"
		return c
	}
	stale, lossy, err := s.deps.Access.AccessIssues(ctx)
	if err != nil {
		c.Message = "读不到节点访问留证状态"
		return c
	}
	c.Metrics["stale"], c.Metrics["lossy"] = len(stale), len(lossy)
	if len(stale)+len(lossy) == 0 {
		c.State = StateOK
		return c
	}
	c.State = StateWarn
	parts := []string{}
	if len(stale) > 0 {
		parts = append(parts, "很久没上报："+strings.Join(stale, "、"))
	}
	if len(lossy) > 0 {
		parts = append(parts, "记不全："+strings.Join(lossy, "、"))
	}
	c.Message = "节点访问留证需要关注（" + strings.Join(parts, "；") + "）"
	return c
}
