package render

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"unsafe"
)

const configDigestVersion = "pandora-render-cfg-v2"

// builtinAssetsDigest 在包初始化时对全部内置模板与规则常量算固定摘要：
// 即使在无注入版本号且 vcs.revision 缺失的构建环境下改动内置规则或模板，ETag 仍会变化。
var builtinAssetsDigest = computeBuiltinAssetsDigest()

func computeBuiltinAssetsDigest() [32]byte {
	h := sha256.New()
	var num [8]byte
	addStr := func(s string) {
		binary.LittleEndian.PutUint64(num[:], uint64(len(s)))
		_, _ = h.Write(num[:])
		if len(s) > 0 {
			_, _ = h.Write([]byte(s))
		}
	}
	addStrs := func(xs []string) {
		binary.LittleEndian.PutUint64(num[:], uint64(len(xs)))
		_, _ = h.Write(num[:])
		for _, s := range xs {
			addStr(s)
		}
	}

	addStr(configDigestVersion)
	for _, s := range []string{
		defaultClashTemplate,
		defaultClashMetaTemplate,
		clashMetaDNSCore,
		clashMetaDoH,
		clashMetaFakeIPDNSCore,
		clashMetaDefaultNameserver,
		clashMetaForeignDoH,
		clashMetaFakeIPFilter,
		clashMetaRulesHead,
		clashMetaRulesTail,
		clashMetaRulesMatch,
		claudeRuleData,
		clashMetaAIRules,
		clashMetaStreamRules,
		probeGstatic,
		coverLogLevelLine,
		defaultSurgeTemplate,
		defaultLoonTemplate,
		defaultSurfboardTemplate,
		defaultShadowrocketConfigTemplate,
		antigravityGroup,
		antigravityDomainRegex,
		claudeProcessRegex,
		DefaultSingboxGeositeURLPrefix,
		DefaultSingboxGeoIPURLPrefix,
		singboxTunTag,
		singboxDNSRemoteTag,
		singboxDNSDirectTag,
		singboxDNSRemoteServer,
		singboxDNSDirectServer,
		singboxRuleSetHTTPClient,
		infoMethod,
		expiredPlaceholderHost,
	} {
		addStr(s)
	}
	addStrs(antigravitySingboxFieldOrder)
	addStrs(claudeProcessPatterns)
	addStrs(ReservedGroupNames)
	addStrs(singboxFieldOrder)

	if b, err := json.Marshal(protocolPrefixes); err == nil {
		addStr(string(b))
	}
	if b, err := json.Marshal(typeAliases); err == nil {
		addStr(string(b))
	}
	if b, err := json.Marshal(clashClientParams); err == nil {
		addStr(string(b))
	}

	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}

// ConfigDigest 对一次订阅渲染的配置决定因子、构建版本（buildTag）与内置规则模板算确定性 SHA-256 摘要，用于 HTTP 弱 ETag。
// 有意排除随流量与时间变化的 InfoLines（以及非 Shadowrocket / SIP008 格式的 Status），
// 使流量消耗不破坏客户端 304 缓存，同时避免为了计算 ETag 重新完整渲染整份订阅；
// 并通过 buildTag 与 builtinAssetsDigest 保证服务发版改动渲染代码或内置规则时客户端不会卡在旧配置 304。
// stableLines 是 InfoLines 里不随流量与时间变的那几行（分销订阅的自定义线路），由调用方单独传进来计入：改了线路 ETag 要变。
func ConfigDigest(r Request, stableLines []string, wmMark, buildTag string) [32]byte {
	h := sha256.New()
	var num [8]byte
	writeU64 := func(v uint64) {
		binary.LittleEndian.PutUint64(num[:], v)
		_, _ = h.Write(num[:])
	}
	writeStr := func(s string) {
		writeU64(uint64(len(s)))
		if len(s) > 0 {
			_, _ = h.Write(unsafe.Slice(unsafe.StringData(s), len(s))) //nolint:gosec // G103：只读借用字符串底层字节喂给哈希，不保留、不修改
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

	_, _ = h.Write(builtinAssetsDigest[:])
	writeStr(buildTag)
	writeStr(string(r.Format))
	writeStr(r.ProxyUUID)
	if r.Format == FormatSingbox {
		// sing-box 模板方言与特征开关看 UA 与 Options.Singbox
		writeStr(r.UA)
		writeStr(r.Options.Singbox.GeositeURLPrefix)
		writeStr(r.Options.Singbox.GeoIPURLPrefix)
		writeBool(r.Options.Singbox.BlockAds)
	}
	writeStrSlice(r.Types)
	writeStrSlice(r.Keywords)
	writeBool(r.ProtocolPrefix)
	if r.Format == FormatClash {
		writeBool(r.ClashFakeIP)
		writeStr(r.ClashMetaDNS)
	}
	if r.Format == FormatSurge || r.Format == FormatSurfboard {
		writeStr(r.SubscribeURL)
	}
	writeSortedMapStr(r.Covers)
	writeStr(r.DoHURL)
	writeSortedMapStr(r.HostRewrites)
	writeStrSlice(r.DoHBackups)
	writeStrSlice(r.DNSBackups)
	writeStrSlice(r.PandoraTypes)
	writeU64(uint64(r.NodeUID)) //nolint:gosec // G115：只取位模式参与摘要，负数也不会碰撞
	writeStr(wmMark)
	writeStrSlice(stableLines)

	if r.Format == FormatShadowrocket || r.Format == FormatShadowrocketConfig || r.Format == FormatSIP008 {
		writeU64(uint64(r.Status.Upload))   //nolint:gosec // G115：只取位模式参与摘要
		writeU64(uint64(r.Status.Download)) //nolint:gosec // G115：只取位模式参与摘要
		writeU64(uint64(r.Status.Total))    //nolint:gosec // G115：只取位模式参与摘要
		if r.Format == FormatShadowrocket || r.Format == FormatShadowrocketConfig {
			if !r.Status.Expire.IsZero() {
				writeU64(uint64(r.Status.Expire.UnixNano()))
			} else {
				writeU64(0)
			}
			locName := "UTC"
			if r.Status.Loc != nil {
				locName = r.Status.Loc.String()
			}
			writeStr(locName)
		}
	}

	groups := r.clientRuleGroups()
	writeU64(uint64(len(groups)))
	for _, g := range groups {
		writeStr(g.Name)
		writeStrSlice(g.Rules)
		writeStrSlice(g.ExcludeCountries)
		writeStr(g.Preset)
	}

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
			writeU64(uint64(x)) //nolint:gosec // G115：长度非负
		case int64:
			_, _ = h.Write([]byte{'I'})
			writeU64(uint64(x)) //nolint:gosec // G115：只取位模式参与摘要
		case float64:
			_, _ = h.Write([]byte{'f'})
			writeU64(math.Float64bits(x))
		case json.Number:
			_, _ = h.Write([]byte{'N'})
			writeStr(string(x))
		case []string:
			_, _ = h.Write([]byte{'S'})
			writeStrSlice(x)
		case map[string]string:
			_, _ = h.Write([]byte{'M'})
			writeSortedMapStr(x)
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
				ks := make([]string, 0, len(x))
				for k := range x {
					ks = append(ks, k)
				}
				slices.Sort(ks)
				for _, k := range ks {
					writeStr(k)
					hashAny(x[k])
				}
			}
		default:
			_, _ = h.Write([]byte{'?'})
			writeStr(fmt.Sprintf("%T", v))
			if b, err := json.Marshal(v); err == nil {
				writeU64(uint64(len(b)))
				_, _ = h.Write(b)
			} else {
				writeStr(fmt.Sprintf("%#v", v))
			}
		}
	}

	writeU64(uint64(len(r.Nodes)))
	for _, n := range r.Nodes {
		writeStr(n.Name)
		writeStr(n.Type)
		writeStr(n.Host)
		writeU64(uint64(n.Port)) //nolint:gosec // G115：长度非负
		writeU64(math.Float64bits(n.TrafficRate))
		writeU64(uint64(len(n.ECHConfigList)))
		_, _ = h.Write(n.ECHConfigList)
		writeStrSlice(n.Tags)
		writeStr(n.CountryCode)
		writeBool(n.RealitySIDMark)
		writeStr(n.ChainGroup)
		writeU64(uint64(n.ChainCode)) //nolint:gosec // G115：长度非负
		hashAny(n.Config)
	}

	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}
