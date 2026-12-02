package geoip

// 按国家导出网段：节点分流的 geoip 条件由面板展开成规则集下发（pdnd 批 1c），节点不带库。

import (
	"encoding/binary"
	"math/bits"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang"
	"go.uber.org/zap"
)

// countryRetryDelay 是整库遍历失败后多久再让调用方来问一次（回调 OnReady，调用方重算时会再触发遍历）。
const countryRetryDelay = time.Minute

// CountrySets 按国家给出合并后的网段。整库遍历一次要秒级（DB-IP 城市库实测约 8 秒），所以只算被问到过的国家、
// 在后台算：没算好时 CountryPrefixes 返回 ready=false，算好后调 OnReady 登记的回调。
// 库换新后先照旧返回上一版的结果，同时后台重算，算完再回调：换库不会出现「没算好」。
// 遍历另开一个只读 reader，不占 External 的锁（遍历期间查询与换库照常）。
type CountrySets struct {
	ext *External
	log *zap.Logger
	// scan 是整库遍历（测试换成假的）
	scan func(path string, codes map[string]bool) (map[string][]netip.Prefix, int64, error)

	mu      sync.Mutex
	version int64                     // sets 对应的库构建时间（unix 秒）；0 = 还没算过
	sets    map[string][]netip.Prefix // 已算好的国家（键在即算过，值可以为空）
	want    map[string]bool           // 被问到过的国家
	running bool
	ready   []func()
	// failErr 是最近一轮整库遍历的错误（成功一轮即清空）；还没有结果的国家据此报错，而不是一直「准备中」
	failErr error
}

// NewCountrySets 用外部库的城市库按国家导出网段。ext 没有城市库时返回 nil。
func NewCountrySets(ext *External, log *zap.Logger) *CountrySets {
	if ext == nil {
		return nil
	}
	if path, _ := ext.cityFile(); path == "" {
		return nil
	}
	if log == nil {
		log = zap.NewNop()
	}
	return &CountrySets{ext: ext, log: log, scan: scanCountries, sets: map[string][]netip.Prefix{}, want: map[string]bool{}}
}

// OnReady 登记「后台算完一轮」的回调（装配时调）；回调在后台 goroutine 里执行，不持锁。
func (c *CountrySets) OnReady(fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ready = append(c.ready, fn)
}

// CountryPrefixes 返回一个国家（两位码，大小写不限）合并后的网段与对应的库版本（构建时间 unix 秒）。
// ready=false：还没算好，已在后台算；err 非空：这个国家还没有结果且最近一轮遍历失败（后台会重试）。
// 返回的切片被所有调用方共享，只读。
func (c *CountrySets) CountryPrefixes(code string) ([]netip.Prefix, int64, bool, error) {
	code = strings.ToLower(strings.TrimSpace(code))
	_, built := c.ext.cityFile()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.want[code] = true
	p, ok := c.sets[code]
	// 只在库比结果新时重算：文件已换、External 还没换上时遍历读到的是新文件，结果反而比 External 新，不能来回重算
	if !ok || built.Unix() > c.version {
		c.kickLocked()
	}
	if !ok {
		return nil, 0, false, c.failErr
	}
	return p, c.version, true, nil
}

// kickLocked 没在算就起一轮后台遍历（调用方持锁）。
func (c *CountrySets) kickLocked() {
	if c.running {
		return
	}
	path, _ := c.ext.cityFile()
	if path == "" {
		return
	}
	c.running = true
	codes := make(map[string]bool, len(c.want))
	for k := range c.want {
		codes[k] = true
	}
	go c.compute(path, codes)
}

func (c *CountrySets) compute(path string, codes map[string]bool) {
	start := time.Now()
	sets, version, err := c.scan(path, codes)
	c.mu.Lock()
	c.running = false
	if err != nil {
		c.failErr = err
		c.mu.Unlock()
		c.log.Warn("按国家导出网段失败，稍后重试", zap.String("path", path), zap.Error(err))
		time.AfterFunc(countryRetryDelay, c.notify)
		return
	}
	c.sets, c.version, c.failErr = sets, version, nil
	more := len(c.want) > len(codes)
	_, built := c.ext.cityFile()
	if more || built.Unix() > version {
		// 算的时候又有新国家被问到，或库又换了：接着算下一轮，这一轮的结果先用着
		c.kickLocked()
	}
	c.mu.Unlock()
	c.log.Info("按国家导出网段完成", zap.Int("countries", len(codes)), zap.Duration("took", time.Since(start)))
	c.notify()
}

func (c *CountrySets) notify() {
	c.mu.Lock()
	fns := slices.Clone(c.ready)
	c.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// cityFile 返回城市库的路径与构建时间；没有城市库时路径为空。
func (e *External) cityFile() (string, time.Time) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.city == nil {
		return "", time.Time{}
	}
	return e.city.path, e.city.built
}

type countryRec struct {
	Country struct {
		ISO string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
}

// scanCountries 整库遍历一次城市库，把 codes 里各国的网段合并成最少的 CIDR；codes 里的国家即使没有网段也在结果里（空切片）。
func scanCountries(path string, codes map[string]bool) (map[string][]netip.Prefix, int64, error) {
	r, err := maxminddb.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = r.Close() }()
	version := int64(r.Metadata.BuildEpoch) //nolint:gosec // 构建时间戳，不会溢出
	ranges := make(map[string][]addrRange, len(codes))
	nets := r.Networks(maxminddb.SkipAliasedNetworks)
	for nets.Next() {
		var rec countryRec
		subnet, err := nets.Network(&rec)
		if err != nil {
			return nil, 0, err
		}
		code := strings.ToLower(rec.Country.ISO)
		if !codes[code] {
			continue
		}
		if ar, ok := rangeOfIPNet(subnet); ok {
			ranges[code] = append(ranges[code], ar)
		}
	}
	if err := nets.Err(); err != nil {
		return nil, 0, err
	}
	out := make(map[string][]netip.Prefix, len(codes))
	for code := range codes {
		out[code] = rangesToPrefixes(ranges[code])
	}
	return out, version, nil
}

// addrRange 是一段闭区间地址；v4 的值放在 lo 的低 32 位。
type addrRange struct {
	v6     bool
	lo, hi u128
}

type u128 struct{ hi, lo uint64 }

func (a u128) less(b u128) bool { return a.hi < b.hi || (a.hi == b.hi && a.lo < b.lo) }

func (a u128) addOne() (u128, bool) {
	lo, carry := bits.Add64(a.lo, 1, 0)
	hi, over := bits.Add64(a.hi, 0, carry)
	return u128{hi, lo}, over != 0
}

// trailingZeros 是值末尾 0 的位数（全 0 时为 128）。
func (a u128) trailingZeros() int {
	if a.lo != 0 {
		return bits.TrailingZeros64(a.lo)
	}
	if a.hi != 0 {
		return 64 + bits.TrailingZeros64(a.hi)
	}
	return 128
}

// lastOf 是以 a 起、主机位 k 位的块的最后一个地址。
func (a u128) lastOf(k int) u128 {
	switch {
	case k == 0:
		return a
	case k < 64:
		return u128{a.hi, a.lo | (uint64(1)<<k - 1)}
	case k == 64:
		return u128{a.hi, ^uint64(0)}
	case k < 128:
		return u128{a.hi | (uint64(1)<<(k-64) - 1), ^uint64(0)}
	default:
		return u128{^uint64(0), ^uint64(0)}
	}
}

func rangeOfIPNet(n *net.IPNet) (addrRange, bool) {
	ones, size := n.Mask.Size()
	if size == 0 {
		return addrRange{}, false
	}
	if v4 := n.IP.To4(); v4 != nil {
		if size == 128 {
			ones -= 96
		}
		if ones < 0 {
			return addrRange{}, false
		}
		start := u128{lo: uint64(binary.BigEndian.Uint32(v4))}
		return addrRange{lo: start, hi: start.lastOf(32 - ones)}, true
	}
	if len(n.IP) != 16 {
		return addrRange{}, false
	}
	start := u128{binary.BigEndian.Uint64(n.IP[:8]), binary.BigEndian.Uint64(n.IP[8:])}
	return addrRange{v6: true, lo: start, hi: start.lastOf(128 - ones)}, true
}

// rangesToPrefixes 合并重叠与相邻的区间，再拆成最少的 CIDR（v4 在前，各自按地址升序）。
func rangesToPrefixes(rs []addrRange) []netip.Prefix {
	if len(rs) == 0 {
		return []netip.Prefix{}
	}
	rs = slices.Clone(rs)
	slices.SortFunc(rs, func(a, b addrRange) int {
		switch {
		case a.v6 != b.v6:
			if b.v6 {
				return -1
			}
			return 1
		case a.lo.less(b.lo):
			return -1
		case b.lo.less(a.lo):
			return 1
		}
		return 0
	})
	merged := rs[:1]
	for _, r := range rs[1:] {
		last := &merged[len(merged)-1]
		next, over := last.hi.addOne()
		if r.v6 == last.v6 && (over || !next.less(r.lo)) {
			if last.hi.less(r.hi) {
				last.hi = r.hi
			}
			continue
		}
		merged = append(merged, r)
	}
	var out []netip.Prefix
	for _, r := range merged {
		width := 32
		if r.v6 {
			width = 128
		}
		cur := r.lo
		for {
			k := min(cur.trailingZeros(), width)
			for r.hi.less(cur.lastOf(k)) {
				k--
			}
			out = append(out, prefixOf(cur, width, k))
			last := cur.lastOf(k)
			if last == r.hi {
				break
			}
			cur, _ = last.addOne()
		}
	}
	return out
}

func prefixOf(a u128, width, hostBits int) netip.Prefix {
	if width == 32 {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], uint32(a.lo)) //nolint:gosec // v4 的值只在低 32 位
		return netip.PrefixFrom(netip.AddrFrom4(b), 32-hostBits)
	}
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], a.hi)
	binary.BigEndian.PutUint64(b[8:], a.lo)
	return netip.PrefixFrom(netip.AddrFrom16(b), 128-hostBits)
}
