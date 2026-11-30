package render

// Pandora 专属客户端的扩展节点（合同 docs/protocols/integration.md 第 4 节）：hy3、fless、fraw 只有我们的
// Pandora 内核（mihomo 分支）能执行，只在订阅请求头 X-Pandora-Core-Types 声明了该类型时，写进 Clash Meta 的 proxies；
// 写法与 pdnd clientinput 的 Mihomo 单节点导入同形，内核加载订阅时逐个交给它导入。

import (
	"net"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// PandoraCoreTypesHeader 是客户端声明自己能执行哪些自研协议的请求头。
const PandoraCoreTypesHeader = "X-Pandora-Core-Types"

// pandoraTypes 是只给声明了能力的客户端输出的自研协议。
var pandoraTypes = []string{"fless", "fraw", "hy3"}

// pandoraModes 是协议之外要单独声明的模式能力：fraw-media 表示客户端能跑 Fraw 媒体模式（docs/protocols/fraw.md 5.2），
// 没声明的客户端拿不到媒体模式节点（旧版核心会整个拒绝这条节点）。
var pandoraModes = []string{"fraw-media"}

// ParsePandoraTypes 解析 X-Pandora-Core-Types：逗号分隔、不分大小写，只留认识的协议与模式能力，去重排序；不认识的项忽略。
func ParsePandoraTypes(header string) []string {
	if len(header) > 200 {
		return nil
	}
	var out []string
	for _, part := range strings.Split(header, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		if (slices.Contains(pandoraTypes, name) || slices.Contains(pandoraModes, name)) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// isPandoraType 报告节点是不是只有专属客户端能执行的自研协议。
func isPandoraType(t string) bool { return slices.Contains(pandoraTypes, t) }

// nodeToPandora 把自研协议节点写成 Clash Meta 扩展节点；写不出返回原因。uid 是这份订阅的节点用户号，declared 是客户端声明的协议与模式能力。
func nodeToPandora(n Node, uuid string, uid int64, declared []string) (map[string]any, string) {
	uuid = n.takeCredential(uuid)
	switch n.Type {
	case "hy3":
		return hy3Proxy(n, uuid)
	case "fless":
		return flessProxy(n, uuid, uid)
	case "fraw":
		return frawProxy(n, uuid, uid, slices.Contains(declared, "fraw-media"))
	}
	return nil, n.Type + " 不是自研协议"
}

func hy3Proxy(n Node, uuid string) (map[string]any, string) {
	switch strings.ToLower(cfgStr(n.Config, "hy3_mode", "")) {
	case "", "turbo", "auto":
	default:
		return nil, "专属客户端没有实现 MASQUE"
	}
	hints := parseTLSHints(n.Config)
	if hints.Insecure && hints.CertPin == "" {
		// 客户端扩展只认证书钉扎，不支持笼统跳过校验
		return nil, "HY3 不支持跳过证书校验，请用自签证书（按指纹钉扎）或受信证书"
	}
	p := map[string]any{"name": n.Name, "type": "hy3", "server": n.Host, "port": n.Port, "password": uuid, "udp": true}
	if hints.SNI != "" {
		p["sni"] = hints.SNI
	}
	ext := map[string]any{}
	if hints.CertPin != "" {
		ext["certificate_sha256"] = hints.CertPin
	}
	caps := hy3ClientCaps(cfgStr(n.Config, "hy3_caps", ""))
	if obfs, ok := n.Config["obfs"].(map[string]any); ok {
		typ, _ := obfs["type"].(string)
		password, _ := obfs["password"].(string)
		if !strings.EqualFold(typ, "obfs2") || password == "" {
			return nil, "专属客户端只认 obfs2 混淆"
		}
		ext["obfs"] = "obfs2"
		ext["obfs_password"] = password
		caps = append(caps, "obfs2")
	}
	// caps 里的 tcp-fallback 只表示节点能回落：客户端先走 UDP，UDP 不通才改走 TCP。不写 tcp_fallback（那是强制
	// 只走 TCP，逐包套 TLS，实测吞吐约减半、服务端 CPU 约三倍，见 docs/perf/2026-11-16-client-protocol-comparison.md）。
	if len(caps) > 0 {
		ext["caps"] = strings.Join(caps, ",")
	}
	if len(ext) > 0 {
		p["pandora"] = ext
	}
	return p, ""
}

// hy3ClientCaps 取节点能力里客户端实现了的那几项（fec、tcp-fallback），其余由服务端自行协商。
func hy3ClientCaps(caps string) []string {
	var out []string
	for _, part := range strings.Split(caps, ",") {
		switch name := strings.TrimSpace(part); name {
		case "fec", "tcp-fallback":
			out = append(out, name)
		}
	}
	return out
}

func flessProxy(n Node, uuid string, uid int64) (map[string]any, string) {
	names := asStrings(n.Config["server_names"])
	shorts := asStrings(n.Config["short_ids"])
	pub := cfgStr(n.Config, "public_key", "")
	carrier := cfgStr(n.Config, "carrier", "")
	if len(names) == 0 || len(shorts) == 0 || pub == "" || carrier == "" {
		return nil, "Fless 缺 REALITY 参数"
	}
	settings := map[string]any{
		"server": n.Host, "server_port": n.Port, "password": uuid, "server_name": names[0],
		"public_key": pub, "short_id": shorts[0], "carrier": carrier, "wire_version": 1,
	}
	if cfgStr(n.Config, "topology", "") == "asymmetric" {
		listeners, _ := n.Config["additional_listeners"].([]any)
		scope := cfgStr(n.Config, "scope", "")
		if len(listeners) == 0 || scope == "" || uid <= 0 {
			return nil, "非对称 Fless 缺下行入口或 scope"
		}
		first, _ := listeners[0].(map[string]any)
		listen := cfgStr(first, "listen", "")
		if listen == "" {
			return nil, "非对称 Fless 缺下行入口"
		}
		down := map[string]any{"server": listen, "server_port": 443, "server_name": names[0],
			"public_key": pub, "short_id": shorts[0], "carrier": cfgStr(first, "carrier", carrier)}
		settings["topology"] = "asymmetric"
		settings["scope"] = scope
		settings["user_id"] = int(uid) // yamlWriter 只把 int 写成数字
		settings["downlink"] = down
	}
	return map[string]any{"name": n.Name, "type": "fless", "pandora": map[string]any{"version": 1, "settings": settings}}, ""
}

func frawProxy(n Node, uuid string, uid int64, mediaOK bool) (map[string]any, string) {
	if uid <= 0 {
		return nil, "Fraw 缺用户号"
	}
	mode := "datachannel"
	if strings.EqualFold(cfgStr(n.Config, "mode", ""), "media") {
		if !mediaOK {
			return nil, "客户端没声明 Fraw 媒体模式"
		}
		mode = "media"
	}
	ips := asStrings(n.Config["candidate_ips"])
	if len(ips) == 0 {
		return nil, "Fraw 缺候选 IP"
	}
	hints := parseTLSHints(n.Config)
	if hints.Insecure && hints.CertPin == "" {
		return nil, "Fraw 不支持跳过证书校验，请用自签证书（按指纹钉扎）或受信证书"
	}
	endpoint := url.URL{Scheme: "https", Host: net.JoinHostPort(n.Host, strconv.Itoa(n.Port))}
	settings := map[string]any{
		"endpoint": endpoint.String(), "user": strconv.FormatInt(uid, 10), "password": uuid,
		"candidate_ips": ips, "mode": mode, "signaling": "https", "wire_version": 1,
	}
	if hints.SNI != "" {
		settings["server_name"] = hints.SNI
	}
	if hints.CertPin != "" {
		settings["certificate_sha256"] = hints.CertPin
	}
	return map[string]any{"name": n.Name, "type": "fraw", "pandora": map[string]any{"version": 1, "settings": settings}}, ""
}

// asStrings 取字符串或字符串数组。
func asStrings(v any) []string {
	switch x := v.(type) {
	case string:
		if x == "" {
			return nil
		}
		return []string{x}
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
