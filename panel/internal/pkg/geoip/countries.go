package geoip

// 按国家导出网段：节点分流的 geoip 条件由面板展开成规则集下发（node/service/rule_sets.go），节点不带库。
// 数据来自外部城市库（DB-IP Lite，CC BY 4.0，来源与更新见 panel/deploy/update-geoip.sh）。

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
	"go.uber.org/zap"
	"go4.org/netipx"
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
	// scan 是整库遍历（测试换成假的）；retry 是失败后多久回调一次
	scan  func(path string, codes map[string]bool) (map[string][]netip.Prefix, int64, error)
	retry time.Duration

	mu      sync.Mutex
	version int64                     // sets 对应的库构建时间（unix 秒）；0 = 还没算过
	sets    map[string][]netip.Prefix // 已算好的国家（键在即算过，值可以为空）
	want    map[string]bool           // 被问到过的国家
	running bool
	ready   []func()
	// failErr 是最近一轮整库遍历的错误（成功一轮即清空）；还没有结果的国家据此报错，而不是一直「准备中」
	failErr error
}

// ErrNoCityDB 表示面板还没有城市库：用了「国家/地区」条件的节点跳过并写原因；库放上、被接上后自动重算。
var ErrNoCityDB = errors.New("面板没有放城市库（外部 GeoIP 数据，见 deploy/update-geoip.sh），不能用「国家/地区」分流条件；放上后几分钟内自动生效")

// NewCountrySets 用外部库的城市库按国家导出网段。ext 为 nil 时返回 nil；城市库可以之后才放上（External 接上后回调重算）。
func NewCountrySets(ext *External, log *zap.Logger) *CountrySets {
	if ext == nil {
		return nil
	}
	if log == nil {
		log = zap.NewNop()
	}
	c := &CountrySets{ext: ext, log: log, scan: scanCountries, retry: countryRetryDelay,
		sets: map[string][]netip.Prefix{}, want: map[string]bool{}}
	ext.mu.Lock()
	ext.onCity = append(ext.onCity, c.cityChanged)
	ext.mu.Unlock()
	return c
}

// cityChanged 是城市库接上或换新后的回调：问到过国家就重算一轮（算完 notify，调用方随即重算配置）。
func (c *CountrySets) cityChanged() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.want) > 0 {
		c.kickLocked()
	}
}

// OnReady 登记「后台算完一轮或一轮失败过了重试间隔」的回调（装配时调）；回调在后台 goroutine 里执行，不持锁。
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
	path, built := c.ext.cityFile()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.want[code] = true // 没有城市库时也记下：库接上后 cityChanged 按它算
	p, ok := c.sets[code]
	if !ok && path == "" {
		return nil, 0, false, ErrNoCityDB
	}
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
		// 过一会儿回调：调用方重算时再问一次，就会起下一轮
		time.AfterFunc(c.retry, c.notify)
		return
	}
	c.sets, c.version, c.failErr = sets, version, nil
	_, built := c.ext.cityFile()
	if len(c.want) > len(codes) || built.Unix() > version {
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

// scanCountries 整库遍历一次城市库，把 codes 里各国的网段合并成最少的 CIDR（v4 在前，各自按地址升序）；
// codes 里的国家即使没有网段也在结果里（空切片）。同一条记录（偏移相同）只解一次国家码。
func scanCountries(path string, codes map[string]bool) (map[string][]netip.Prefix, int64, error) {
	r, err := maxminddb.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = r.Close() }()
	version := int64(r.Metadata.BuildEpoch) //nolint:gosec // 构建时间戳，不会溢出
	byOffset := map[uintptr]string{}
	builders := make(map[string]*netipx.IPSetBuilder, len(codes))
	for res := range r.Networks() {
		if err := res.Err(); err != nil {
			return nil, 0, err
		}
		code, seen := byOffset[res.Offset()]
		if !seen {
			var iso string
			if err := res.DecodePath(&iso, "country", "iso_code"); err != nil {
				return nil, 0, err
			}
			code = strings.ToLower(iso)
			byOffset[res.Offset()] = code
		}
		if !codes[code] {
			continue
		}
		b := builders[code]
		if b == nil {
			b = &netipx.IPSetBuilder{}
			builders[code] = b
		}
		b.AddPrefix(res.Prefix())
	}
	out := make(map[string][]netip.Prefix, len(codes))
	for code := range codes {
		out[code] = []netip.Prefix{}
		if b := builders[code]; b != nil {
			set, err := b.IPSet()
			if err != nil {
				return nil, 0, err
			}
			out[code] = set.Prefixes()
		}
	}
	return out, version, nil
}
