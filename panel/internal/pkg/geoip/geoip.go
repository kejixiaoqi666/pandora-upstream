// Package geoip 把 IP 解析成风控看得懂的画像：地理位置、运营商、网络性质。
//
// # 为什么用离线库而不是在线接口
//
// 风控要给每一条登录、注册、订阅拉取都标上归属地。走在线接口意味着每条
// 日志一次外部请求——延迟、限流、对方挂了我们跟着挂，而且等于把用户的
// 真实 IP 持续送给第三方。离线库一次加载常驻内存，查询是纳秒级的纯计算。
//
// # 精度边界（重要，别当成绝对真相）
//
// 中国 IP 的「省 + 市 + 运营商」基本可靠，实测北京电信、教育网都对得上。
// 但云厂商的 IP 段城市经常不准——机房归属变更频繁，各家库的更新节奏不
// 一样。所以判断「是不是机房 IP」不看城市，看 ISP 名字里的厂商关键词，
// 那个比地理位置稳定得多。
package geoip

import (
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/lionsoul2014/ip2region/binding/golang/xdb"
	"go.uber.org/zap"
)

// NetworkKind 是这个 IP 的网络性质。风控关心的往往不是「在哪」，而是
// 「这是什么样的网络」——家宽换 IP 很正常，机房 IP 登录用户账号就可疑。
type NetworkKind string

const (
	KindUnknown     NetworkKind = ""            // 判不出来
	KindResidential NetworkKind = "residential" // 住宅宽带
	KindDatacenter  NetworkKind = "datacenter"  // 机房 / 云厂商
	KindEducation   NetworkKind = "education"   // 教育网
	KindMobile      NetworkKind = "mobile"      // 移动数据网络
	KindLoopback    NetworkKind = "loopback"    // 本机
	KindPrivate     NetworkKind = "private"     // 内网
)

// Location 是一次解析的结果。
type Location struct {
	Country string      `json:"country,omitempty"`
	Region  string      `json:"region,omitempty"` // 省 / 州
	City    string      `json:"city,omitempty"`
	ISP     string      `json:"isp,omitempty"`
	Kind    NetworkKind `json:"kind,omitempty"`
	// Display 是给后台直接展示的一行文本，例如「中国 北京 北京市 电信」。
	// 各字段拼接的规则放在这里而不是前端：同一份数据会出现在后台列表、
	// 导出的 CSV 和告警通知里，散在三处迟早拼得不一样。
	Display string `json:"display,omitempty"`
	// CountryNote 在三路国家有分歧时记一行各路结论与表决结果，给后台对账；一致时为空。
	CountryNote string `json:"country_note,omitempty"`
}

// Resolver 解析 IP。零值不可用，用 Open 构造。
type Resolver struct {
	ipv4Searcher *xdb.Searcher
	ipv6Searcher *xdb.Searcher
	ipv4SearchMu sync.Mutex
	ipv6SearchMu sync.Mutex
	cache        *expirable.LRU[netip.Addr, Location]
	ipv6WarnOnce sync.Once
	logger       *zap.Logger

	// 兜底库与热换：xdb 文件月更，由更新脚本原子替换；Lookup 顺带每隔 reloadInterval 看一次文件，变了就换。
	ext        extSource // 外部兜底库，没接为 nil
	extFull    *External
	qq         AreaLookup // 纯真库，没接为 nil；只参与国家表决
	v4File     xdbFile
	v6File     xdbFile
	nextReload atomic.Int64 // 下次检查的 unix 纳秒；谁用 CAS 抢到谁去做，其余查询不等
	reloadMu   sync.Mutex   // 同一时刻只有一次换库在改 v4File / v6File
	v4Built    atomic.Int64 // xdb 文件头里的生成时间（unix 秒），状态页显示「库日期」用
	v6Built    atomic.Int64
	now        func() time.Time
}

// xdbFile 记着打开时的路径与文件状态，用来判断有没有被换过。
type xdbFile struct {
	path  string
	mtime time.Time
	size  int64
}

func statXdb(path string) xdbFile {
	f := xdbFile{path: path}
	if st, err := os.Stat(path); err == nil {
		f.mtime, f.size = st.ModTime(), st.Size()
	}
	return f
}

func (f xdbFile) changed() bool {
	if f.path == "" {
		return false
	}
	st, err := os.Stat(f.path)
	return err == nil && (!st.ModTime().Equal(f.mtime) || st.Size() != f.size)
}

// reloadInterval 是检查库文件有没有被换新的间隔。
const reloadInterval = 5 * time.Minute

// ErrNoDatabase 表示没有配置数据库文件。调用方据此决定是降级（不标注
// 归属地照样记日志）还是直接报错——风控日志本身比归属地重要，不该因为
// 缺一个数据文件就不记了。
var ErrNoDatabase = errors.New("geoip: 未配置 ip2region 数据库")

// Open 加载 ip2region 的 xdb 文件；ipv6Path 可空，空则 IPv6 地址不标归属地。
// log 为 nil 时使用 zap.NewNop()。
func Open(path, ipv6Path string, log *zap.Logger) (*Resolver, error) {
	if strings.TrimSpace(path) == "" {
		return nil, ErrNoDatabase
	}
	ipv4Searcher, err := xdb.NewWithFileOnly(xdb.IPv4, path)
	if err != nil {
		return nil, err
	}

	if log == nil {
		log = zap.NewNop()
	}

	// ttl 为 0：归属地由离线库算出，库文件不变结果就不变，不需要过期；库也不会起清理 goroutine。
	r := &Resolver{
		ipv4Searcher: ipv4Searcher,
		cache:        expirable.NewLRU[netip.Addr, Location](maxCacheEntries, nil, 0),
		logger:       log,
		v4File:       statXdb(path),
		now:          time.Now,
	}
	r.v4Built.Store(xdbBuilt(path))
	if ipv6Path = strings.TrimSpace(ipv6Path); ipv6Path != "" {
		// IPv6 库打不开只记警告、保留 IPv4：缺一半总比整个归属地都没有强
		if r.ipv6Searcher, err = xdb.NewWithFileOnly(xdb.IPv6, ipv6Path); err != nil {
			r.ipv6Searcher = nil
			log.Warn("打开 IPv6 GeoIP 数据库失败，IPv6 地址不标归属地", zap.String("path", ipv6Path), zap.Error(err))
		} else {
			r.v6File = statXdb(ipv6Path)
			r.v6Built.Store(xdbBuilt(ipv6Path))
		}
	}
	return r, nil
}

// UseExternal 接上外部 MMDB 兜底库（可选）：ip2region 缺项时补国家、省、城市和运营商。
// 只在装配时调一次，之后 Resolver 负责它的换新与关闭。
func (r *Resolver) UseExternal(e *External) {
	if r != nil && e != nil {
		r.ext, r.extFull = e, e
	}
}

// External 返回接上的兜底库，没接为 nil。
func (r *Resolver) External() *External {
	if r == nil {
		return nil
	}
	return r.extFull
}

// maybeReload 每隔 reloadInterval 看一次库文件：xdb 或 MMDB 被更新脚本换过就换新，并清掉查询缓存
// （缓存里是旧库的结果）。只有抢到检查名额的那次查询做这件事，其余不等。
func (r *Resolver) maybeReload() {
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	next := r.nextReload.Load()
	if now.UnixNano() < next || !r.nextReload.CompareAndSwap(next, now.Add(reloadInterval).UnixNano()) {
		return
	}
	// 换库慢过一个检查间隔时，别让两次换库同时改 v4File / v6File
	if !r.reloadMu.TryLock() {
		return
	}
	defer r.reloadMu.Unlock()
	changed := r.ext != nil && r.ext.Reload()
	if r.v4File.changed() {
		if s, err := xdb.NewWithFileOnly(xdb.IPv4, r.v4File.path); err != nil {
			r.logger.Warn("ip2region IPv4 库换新失败，继续用旧库", zap.String("path", r.v4File.path), zap.Error(err))
		} else {
			r.ipv4SearchMu.Lock()
			old := r.ipv4Searcher
			r.ipv4Searcher = s
			r.ipv4SearchMu.Unlock()
			old.Close()
			r.v4File = statXdb(r.v4File.path)
			r.v4Built.Store(xdbBuilt(r.v4File.path))
			changed = true
		}
	}
	if r.v6File.path != "" && r.v6File.changed() { // v6File 只在 IPv6 库打开成功时才记路径
		if s, err := xdb.NewWithFileOnly(xdb.IPv6, r.v6File.path); err != nil {
			r.logger.Warn("ip2region IPv6 库换新失败，继续用旧库", zap.String("path", r.v6File.path), zap.Error(err))
		} else {
			r.ipv6SearchMu.Lock()
			old := r.ipv6Searcher
			r.ipv6Searcher = s
			r.ipv6SearchMu.Unlock()
			old.Close()
			r.v6File = statXdb(r.v6File.path)
			r.v6Built.Store(xdbBuilt(r.v6File.path))
			changed = true
		}
	}
	if changed {
		r.cache.Purge()
		if r.logger != nil {
			r.logger.Info("IP 归属地库已换新")
		}
	}
}

func (r *Resolver) Close() {
	if r == nil {
		return
	}
	if r.ext != nil {
		r.ext.Close()
	}
	r.ipv4SearchMu.Lock()
	if r.ipv4Searcher != nil {
		r.ipv4Searcher.Close()
	}
	r.ipv4SearchMu.Unlock()
	r.ipv6SearchMu.Lock()
	if r.ipv6Searcher != nil {
		r.ipv6Searcher.Close()
	}
	r.ipv6SearchMu.Unlock()
}

// Lookup 解析一个 IP。nil Resolver 返回空结果而不是 panic：归属地是锦上
// 添花，没有它日志照记。
func (r *Resolver) Lookup(ip string) Location {
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return Location{}
	}
	// 本机和内网先短路：查库只会得到一条无意义的记录，而这两类在风控里
	// 有明确含义（本机通常是服务端自己发起的请求）。
	if addr.IsLoopback() {
		return Location{Kind: KindLoopback, Display: "本机回环地址"}
	}
	if addr.IsPrivate() || addr.IsLinkLocalUnicast() {
		return Location{Kind: KindPrivate, Display: "内网地址"}
	}
	if r == nil {
		return Location{}
	}

	r.maybeReload()
	if cached, ok := r.cache.Get(addr); ok {
		return cached
	}

	var loc Location
	raw, found := r.search(addr)
	if found {
		loc = parseRegion(raw)
	}
	i2r := CountryKey(loc.Country)
	loc = r.fillFromExternal(addr, loc)
	loc = r.arbitrate(addr, loc, i2r)
	if !found && loc == (Location{}) {
		return loc // 查询没有结果就不缓存空值：可能是这一族没有库或库刚换
	}

	// 到上限按最近最少使用淘汰，扫描类的大量随机 IP 撑不爆内存。
	r.cache.Add(addr, loc)
	return loc
}

// search 在对应族的 xdb 里查一个地址；没有这一族的库或查询出错返回 false。
// 搜索器在锁内取：热换会在同一把锁里替换并关闭旧搜索器，锁外取到的指针可能已被关掉。
func (r *Resolver) search(addr netip.Addr) (string, bool) {
	mu, pick := &r.ipv4SearchMu, func() *xdb.Searcher { return r.ipv4Searcher }
	if !addr.Is4() {
		mu, pick = &r.ipv6SearchMu, func() *xdb.Searcher { return r.ipv6Searcher }
	}
	// xdb 的 file-only Searcher 共享 Seek 状态，不支持并发 Search。查询锁与
	// 缓存锁分离，避免一次磁盘查询阻塞其他 IP 的缓存命中。
	// nil 判断也在锁内：热换在同一把锁里替换指针，锁外读是数据竞争。
	raw, ok, loaded := func() (string, bool, bool) {
		mu.Lock()
		defer mu.Unlock()
		s := pick()
		if s == nil {
			return "", false, false
		}
		raw, err := s.Search(addr.String())
		return raw, err == nil, true
	}()
	if !loaded && !addr.Is4() && r.ext == nil {
		r.ipv6WarnOnce.Do(func() {
			logger := r.logger
			if logger == nil {
				logger = zap.NewNop()
			}
			logger.Warn("未配置 IPv6 GeoIP 数据库，IPv6 归属地查询将降级为空",
				zap.String("config", "geoip.ipv6_db"))
		})
	}
	return raw, ok
}

// fillFromExternal 用外部库补 ip2region 缺的项：国家、省、城市、运营商各自缺才补，已有的不动。
// 运营商用 AS 组织名（英文），补完按名字重新判网络性质，展示串也重拼。外部库没接或没有补任何东西时原样返回。
func (r *Resolver) fillFromExternal(addr netip.Addr, loc Location) Location {
	if r.ext == nil || (loc.Country != "" && loc.Region != "" && loc.City != "" && loc.ISP != "") {
		return loc
	}
	x := r.ext.Lookup(addr)
	filled := false
	fill := func(dst *string, v string) {
		if *dst == "" && v != "" {
			*dst, filled = v, true
		}
	}
	// 国家取中文名；ip2region 已有国家时，省、城市也不混入外部库的英文，避免「中国 Beijing」这种拼法
	if loc.Country == "" {
		fill(&loc.Country, x.Country)
		fill(&loc.Region, x.Region)
		fill(&loc.City, x.City)
	} else if loc.Region == "" && loc.City == "" && !isChinese(loc.Country) {
		fill(&loc.Region, x.Region)
		fill(&loc.City, x.City)
	}
	fill(&loc.ISP, x.Org)
	if !filled {
		return loc
	}
	loc.Kind = classify(loc.ISP)
	loc.Display = joinDisplay(loc)
	return loc
}

func isChinese(s string) bool { return strings.HasPrefix(s, "中国") }

func joinDisplay(loc Location) string {
	segs := make([]string, 0, 4)
	for _, s := range []string{loc.Country, loc.Region, loc.City, loc.ISP} {
		if s != "" {
			segs = append(segs, s)
		}
	}
	return strings.Join(segs, " ")
}

const maxCacheEntries = 50000

// parseRegion 拆 ip2region 新版的「国家|省份|城市|ISP|ISO」格式（取前四段）。
// 缺失的段是字面量 "0"，不是空串——直接展示会变成一串没意义的零。
func parseRegion(raw string) Location {
	parts := strings.Split(raw, "|")
	get := func(i int) string {
		if i >= len(parts) {
			return ""
		}
		v := strings.TrimSpace(parts[i])
		if v == "0" || v == "内网IP" {
			return ""
		}
		return v
	}
	loc := Location{Country: get(0), Region: get(1), City: get(2), ISP: get(3)}
	loc.Kind = classify(loc.ISP)
	segs := make([]string, 0, 4)
	for _, s := range []string{loc.Country, loc.Region, loc.City, loc.ISP} {
		if s != "" {
			segs = append(segs, s)
		}
	}
	loc.Display = strings.Join(segs, " ")
	return loc
}

// classify 从 ISP 名字判断网络性质。
//
// 为什么按名字而不按 ASN：ASN 到网络性质需要另一份持续维护的映射表，而
// 云厂商在 ISP 字段里的名字相当稳定（"阿里云"就是"阿里云"）。名字匹配
// 覆盖不到的会落到 unknown，那是诚实的结果，比用一份过期的 ASN 表硬猜好。
func classify(isp string) NetworkKind {
	if isp == "" {
		return KindUnknown
	}
	lower := strings.ToLower(isp)
	for _, kw := range datacenterKeywords {
		if strings.Contains(lower, kw) {
			return KindDatacenter
		}
	}
	for _, kw := range educationKeywords {
		if strings.Contains(lower, kw) {
			return KindEducation
		}
	}
	for _, kw := range mobileKeywords {
		if strings.Contains(lower, kw) {
			return KindMobile
		}
	}
	for _, kw := range residentialKeywords {
		if strings.Contains(lower, kw) {
			return KindResidential
		}
	}
	return KindUnknown
}

// 关键词都用小写匹配。机房这一类放在最前面判断：云厂商也会带「电信」
// 之类的字样（例如「电信云计算」），先判机房才不会被误归成住宅。
var (
	datacenterKeywords = []string{
		"阿里", "腾讯", "netcup", "华为云", "百度云", "京东云", "ucloud", "青云",
		"aliyun", "alibaba", "tencent", "huawei cloud", "amazon", "aws",
		"google", "microsoft", "azure", "digitalocean", "linode", "vultr",
		"hetzner", "ovh", "cloudflare", "oracle", "idc", "数据中心",
		// 骨干网与主机托管商：它们的地址段基本都是机房出口，实测生产日志里
		// 的订阅拉取就来自 Cogent。漏掉这类会让机房流量被标成「判不出」。
		"cogent", "level3", "lumen", "zenlayer", "leaseweb", "choopa",
		"contabo", "scaleway", "colocation", "colo", "vps",
		"云计算", "服务器", "hosting", "datacenter", "data center",
	}
	educationKeywords   = []string{"教育网", "cernet", "education", "university", "大学", "学院"}
	mobileKeywords      = []string{"移动", "联通3g", "4g", "5g", "mobile", "cellular", "gprs"}
	residentialKeywords = []string{
		"电信", "联通", "铁通", "长城宽带", "广电", "有线通", "鹏博士",
		"telecom", "unicom", "broadband", "residential", "cable", "dsl",
	}
)

// xdbBuilt 读 ip2region xdb 文件头里的生成时间（第 4～7 字节，小端 unix 秒）；读不到返回 0。
func xdbBuilt(path string) int64 {
	f, err := os.Open(path) //nolint:gosec // 路径来自管理员配置，不来自请求
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	var hdr [8]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return 0
	}
	return int64(binary.LittleEndian.Uint32(hdr[4:8]))
}

// DBVersion 是一份已加载库的名字与库日期（零值表示库里读不到日期）。
type DBVersion struct {
	Name    string
	BuiltAt time.Time
}

// Versions 列出此刻加载的 ip2region 与外部库的库日期，给系统状态页用。
func (r *Resolver) Versions() []DBVersion {
	if r == nil {
		return nil
	}
	at := func(sec int64) time.Time {
		if sec <= 0 {
			return time.Time{}
		}
		return time.Unix(sec, 0).UTC()
	}
	out := []DBVersion{{Name: "ip2region IPv4 库", BuiltAt: at(r.v4Built.Load())}}
	r.ipv6SearchMu.Lock()
	hasV6 := r.ipv6Searcher != nil
	r.ipv6SearchMu.Unlock()
	if hasV6 {
		out = append(out, DBVersion{Name: "ip2region IPv6 库", BuiltAt: at(r.v6Built.Load())})
	}
	info := r.extFull.Info()
	if !info.CityBuilt.IsZero() {
		out = append(out, DBVersion{Name: "DB-IP 城市库", BuiltAt: info.CityBuilt})
	}
	if !info.ASNBuilt.IsZero() {
		out = append(out, DBVersion{Name: "DB-IP ASN 库", BuiltAt: info.ASNBuilt})
	}
	return out
}
