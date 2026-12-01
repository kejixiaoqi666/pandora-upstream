package geoip

import (
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
	"go.uber.org/zap"
)

// External 是外部 MMDB 兜底库：城市库（国家、省、城市）加 ASN 库（编号、组织名），
// 目前用 DB-IP Lite，格式与 MaxMind 兼容。
//
// 只给展示兜底：ip2region 或纯真缺项（海外城市、IPv6、归属单位）时补上，
// 风控与封禁判定仍只认 ipintel，这里的结果不进任何处置。
//
// 两份库文件月更：外部的更新脚本原子替换文件，进程里每隔 reloadInterval 看一次
// 文件的大小与修改时间，变了就换新库，不用重启；启动时还没有的文件（配了路径）放上后同样自动接上。
type External struct {
	log   *zap.Logger
	paths [2]string // 城市库、ASN 库的配置路径（空串 = 没配）

	mu   sync.RWMutex // 读锁保护查询，写锁换库；换掉的旧库在写锁内关闭，不会有查询落在已解除映射的文件上
	city *extFile
	asn  *extFile
	// onCity 是城市库接上或换新后的回调（CountrySets 据此重算），在 Reload 里、不持锁执行
	onCity []func()
}

type extFile struct {
	path  string
	r     *maxminddb.Reader
	mtime time.Time
	size  int64
	built time.Time // 库自带的构建时间，状态页显示「库日期」用
}

// ExtLocation 是外部库的一次查询结果；缺项为空串或零。
type ExtLocation struct {
	Country     string // 中文国家名（库里有 zh-CN 就用，否则英文）
	CountryCode string // ISO 3166-1 两位码，大写
	Region      string // 省 / 州，英文
	City        string // 英文
	ASN         uint
	Org         string // AS 组织名，英文
}

// ExternalInfo 是两份库的版本信息，给系统状态页用；没加载的那份是零值。
type ExternalInfo struct {
	CityBuilt time.Time
	ASNBuilt  time.Time
}

type extCity struct {
	Country struct {
		ISO   string            `maxminddb:"iso_code"`
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"country"`
	Subdivisions []struct {
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"subdivisions"`
	City struct {
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"city"`
}

type extASN struct {
	Number uint   `maxminddb:"autonomous_system_number"`
	Org    string `maxminddb:"autonomous_system_organization"`
}

// OpenExternal 打开两份库；任何一份路径为空或文件不在都当没有那份（文件不在的，放上后 Reload 接上），
// 两份路径都没配返回 ErrNoDatabase。文件在却打不开（损坏）返回错误。log 为 nil 时使用 zap.NewNop()。
func OpenExternal(cityPath, asnPath string, log *zap.Logger) (*External, error) {
	if log == nil {
		log = zap.NewNop()
	}
	cityPath, asnPath = strings.TrimSpace(cityPath), strings.TrimSpace(asnPath)
	if cityPath == "" && asnPath == "" {
		return nil, ErrNoDatabase
	}
	e := &External{log: log, paths: [2]string{cityPath, asnPath}}
	var err error
	if e.city, err = openExtFile(cityPath); err != nil {
		return nil, err
	}
	if e.asn, err = openExtFile(asnPath); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

// openExtFile 路径为空或文件不存在返回 (nil, nil)。
func openExtFile(path string) (*extFile, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	st, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	r, err := maxminddb.Open(path)
	if err != nil {
		return nil, err
	}
	// BuildEpoch 是库自带的 unix 秒（uint），远小于 int64 上限
	built := time.Unix(int64(r.Metadata.BuildEpoch), 0).UTC() //nolint:gosec // 构建时间戳，不会溢出
	return &extFile{path: path, r: r, mtime: st.ModTime(), size: st.Size(), built: built}, nil
}

// Close 关闭两份库。
func (e *External) Close() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, f := range []*extFile{e.city, e.asn} {
		if f != nil {
			_ = f.r.Close()
		}
	}
	e.city, e.asn = nil, nil
}

// Info 返回两份库的构建时间。
func (e *External) Info() ExternalInfo {
	var out ExternalInfo
	if e == nil {
		return out
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.city != nil {
		out.CityBuilt = e.city.built
	}
	if e.asn != nil {
		out.ASNBuilt = e.asn.built
	}
	return out
}

// Lookup 查一个地址；库里没有或没加载的部分留空。
func (e *External) Lookup(addr netip.Addr) ExtLocation {
	var out ExtLocation
	if e == nil {
		return out
	}
	// maxminddb v2 不自动拆 IPv4 映射地址（::ffff:a.b.c.d）：只含 IPv4 的库会查空，统一先拆回 IPv4
	addr = addr.Unmap()
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.city != nil {
		var c extCity
		if err := e.city.r.Lookup(addr).Decode(&c); err == nil {
			out.CountryCode = strings.ToUpper(c.Country.ISO)
			out.Country = firstName(c.Country.Names, "zh-CN", "en")
			if len(c.Subdivisions) > 0 {
				out.Region = firstName(c.Subdivisions[0].Names, "en")
			}
			out.City = firstName(c.City.Names, "en")
		}
	}
	if e.asn != nil {
		var a extASN
		if err := e.asn.r.Lookup(addr).Decode(&a); err == nil {
			out.ASN, out.Org = a.Number, strings.TrimSpace(a.Org)
		}
	}
	return out
}

func firstName(names map[string]string, langs ...string) string {
	for _, l := range langs {
		if v := strings.TrimSpace(names[l]); v != "" {
			return v
		}
	}
	return ""
}

// Reload 看两份库文件有没有被替换（大小或修改时间变了）或刚放上，是就打开新的换上，旧的关掉。
// 新文件打不开（比如更新到一半、损坏）保留旧库，记警告，下一轮再试；返回是否换过。
func (e *External) Reload() bool {
	if e == nil {
		return false
	}
	changed := false
	e.mu.RLock()
	cur := [2]*extFile{e.city, e.asn}
	e.mu.RUnlock()
	var next [2]*extFile
	for i, f := range cur {
		path := e.paths[i]
		if path == "" {
			continue
		}
		st, err := os.Stat(path)
		if err != nil || (f != nil && st.ModTime().Equal(f.mtime) && st.Size() == f.size) {
			continue
		}
		nf, err := openExtFile(path)
		if err != nil || nf == nil {
			e.log.Warn("外部 IP 库换新失败，继续用旧库", zap.String("path", path), zap.Error(err))
			continue
		}
		next[i] = nf
		changed = true
	}
	if !changed {
		return false
	}
	e.mu.Lock()
	fns := slices.Clone(e.onCity)
	defer func() {
		e.mu.Unlock()
		if next[0] != nil {
			for _, fn := range fns {
				fn()
			}
		}
	}()
	for i, nf := range next {
		if nf == nil {
			continue
		}
		old := e.city
		if i == 1 {
			old = e.asn
		}
		if i == 0 {
			e.city = nf
		} else {
			e.asn = nf
		}
		if old != nil {
			_ = old.r.Close()
		}
		e.log.Info("外部 IP 库已换新", zap.String("path", nf.path), zap.Time("built", nf.built))
	}
	return true
}

// extSource 是 Resolver 对外部库的全部要求；单元测试用假实现，不必造 MMDB 文件。
type extSource interface {
	Lookup(addr netip.Addr) ExtLocation
	Reload() bool
	Close()
}
