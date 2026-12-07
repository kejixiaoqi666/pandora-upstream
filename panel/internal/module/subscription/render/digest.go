package render

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"slices"
	"strconv"
	"unsafe"
)

const configDigestVersion = "pandora-render-cfg-v1"

// ConfigDigest 对一次订阅渲染的配置决定因子算确定性 SHA-256 摘要，用于 HTTP 弱 ETag。
// 有意排除随流量与时间变化的 InfoLines（以及非 Shadowrocket / SIP008 格式的 Status），
// 使流量消耗不破坏客户端 304 缓存，同时避免为了计算 ETag 重新完整渲染整份订阅。
func ConfigDigest(r Request, wmMark string) [32]byte {
	h := sha256.New()
	var num [8]byte
	writeU64 := func(v uint64) {
		binary.LittleEndian.PutUint64(num[:], v)
		_, _ = h.Write(num[:])
	}
	writeStr := func(s string) {
		writeU64(uint64(len(s)))
		if len(s) > 0 {
			_, _ = h.Write(unsafe.Slice(unsafe.StringData(s), len(s)))
		}
	}
	writeBool := func(b bool) {
		if b {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
	}
	writeStrSlice := func(xs []string) {
		writeU64(uint64(len(xs)))
		for _, s := range xs {
			writeStr(s)
		}
	}
	writeSortedMapStr := func(m map[string]string) {
		writeU64(uint64(len(m)))
		if len(m) == 0 {
			return
		}
		ks := make([]string, 0, len(m))
		for k := range m {
			ks = append(ks, k)
		}
		slices.Sort(ks)
		for _, k := range ks {
			writeStr(k)
			writeStr(m[k])
		}
	}

	writeStr(configDigestVersion)
	writeStr(string(r.Format))
	writeStr(r.ProxyUUID)
	if r.Format == FormatSingbox {
		// 仅 sing-box 模板方言与特征开关看 UA
		writeStr(r.UA)
	}
	writeStr(r.Options.Singbox.GeositeURLPrefix)
	writeStr(r.Options.Singbox.GeoIPURLPrefix)
	writeBool(r.Options.Singbox.BlockAds)
	writeStrSlice(r.Types)
	writeStrSlice(r.Keywords)
	writeBool(r.ProtocolPrefix)
	writeBool(r.ClashFakeIP)
	writeStr(r.SubscribeURL)
	writeSortedMapStr(r.Covers)
	writeStr(r.DoHURL)
	writeSortedMapStr(r.HostRewrites)
	writeStrSlice(r.DoHBackups)
	writeStrSlice(r.DNSBackups)
	writeStrSlice(r.PandoraTypes)
	writeU64(uint64(r.NodeUID))
	writeStr(wmMark)

	if r.Format == FormatShadowrocket || r.Format == FormatSIP008 {
		writeU64(uint64(r.Status.Upload))
		writeU64(uint64(r.Status.Download))
		writeU64(uint64(r.Status.Total))
		if !r.Status.Expire.IsZero() {
			writeU64(uint64(r.Status.Expire.UnixNano()))
		} else {
			writeU64(0)
		}
	}

	writeU64(uint64(len(r.RuleGroups)))
	for _, g := range r.RuleGroups {
		writeStr(g.Name)
		writeStrSlice(g.Rules)
		writeStrSlice(g.ExcludeCountries)
		writeStr(g.Preset)
	}

	var keyScratch []string
	var hashAny func(v any)
	hashAny = func(v any) {
		switch x := v.(type) {
		case nil:
			_, _ = h.Write([]byte{'n'})
		case bool:
			_, _ = h.Write([]byte{'b'})
			writeBool(x)
		case string:
			_, _ = h.Write([]byte{'s'})
			writeStr(x)
		case int:
			_, _ = h.Write([]byte{'i'})
			writeU64(uint64(x))
		case int64:
			_, _ = h.Write([]byte{'I'})
			writeU64(uint64(x))
		case float64:
			_, _ = h.Write([]byte{'f'})
			writeU64(math.Float64bits(x))
		case []string:
			_, _ = h.Write([]byte{'S'})
			writeStrSlice(x)
		case []any:
			_, _ = h.Write([]byte{'a'})
			writeU64(uint64(len(x)))
			for _, item := range x {
				hashAny(item)
			}
		case map[string]any:
			_, _ = h.Write([]byte{'m'})
			writeU64(uint64(len(x)))
			if len(x) > 0 {
				ks := keyScratch[:0]
				for k := range x {
					ks = append(ks, k)
				}
				slices.Sort(ks)
				keyScratch = ks
				// 递归内层不能复用同一底层切片
				local := slices.Clone(ks)
				for _, k := range local {
					writeStr(k)
					hashAny(x[k])
				}
			}
		default:
			_, _ = h.Write([]byte{'?'})
			writeStr(strconv.Itoa(len(r.Nodes)))
		}
	}

	writeU64(uint64(len(r.Nodes)))
	for _, n := range r.Nodes {
		writeStr(n.Name)
		writeStr(n.Type)
		writeStr(n.Host)
		writeU64(uint64(n.Port))
		writeU64(math.Float64bits(n.TrafficRate))
		writeU64(uint64(len(n.ECHConfigList)))
		_, _ = h.Write(n.ECHConfigList)
		writeStrSlice(n.Tags)
		writeStr(n.CountryCode)
		writeBool(n.RealitySIDMark)
		writeStr(n.ChainGroup)
		writeU64(uint64(n.ChainCode))
		hashAny(n.Config)
	}

	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}
