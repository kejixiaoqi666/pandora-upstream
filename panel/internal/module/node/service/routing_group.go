package service

// 出站组：type=group 的出站不自己连网，在成员（同一份生效配置里的普通出站或内建 direct）里按策略选一个，
// 成员坏了这条连接当场换下一个，节点端按主动检查判上下线（pdnd kernel/outbound_group.go）。
// 节点端报了 outbound_group_v1 才认这种类型；旧节点端见到会把整份分流当坏配置，所以下发前设门：
// 服务器不是每台在线机器都支持时跳过这个节点并写原因（存储不变，能力齐了照常下发）。
// 成员按标签引用，合并（节点私有 → 各组 → 全局）后才能确定成员是不是普通出站，保存时查本次提交能看到的，下发前再查合并结果。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/safehttp"
)

// FeatureOutboundGroup 是节点端能跑出站组的能力名，与 pdnd `panel/types.go` 同值。
const FeatureOutboundGroup = "outbound_group_v1"

// 出站组的取值范围，与 pdnd kernel/outbound_group.go 同值（两边各写一份）。
const (
	outboundGroupType      = "group"
	maxGroupMembers        = 16
	maxGroupProbeURL       = 256
	minGroupProbeIntervalS = 5
	maxGroupProbeIntervalS = 600
	// defaultGroupProbeURL 是检查地址留空时节点端用的地址（pdnd defaultProbeURL），比较两组的检查地址前先把空串换成它
	defaultGroupProbeURL = "http://cp.cloudflare.com/generate_204"
)

// nodeGroupUnsupportedMsg 是服务器不支持出站组时给后台看的原因。
const nodeGroupUnsupportedMsg = "这台服务器的节点端版本不支持出站组（要求服务器上所有在线机器都升级到支持出站组的版本）"

// nodeGroupInvalidMsg 是合并后出站组的成员不可用时给后台看的原因。
const nodeGroupInvalidMsg = "这个节点生效的出站组里有成员不可用（出站不存在、是「拦截」或本身也是出站组），或同一个成员在几个组里的检查地址不同，修好前不下发"

// groupSettings 是出站组 settings 里节点端认的全部键；多余的键拒收，免得写了以为生效。
type groupSettings struct {
	Members        []string `json:"members"`
	Strategy       string   `json:"strategy,omitempty"`
	ProbeURL       string   `json:"probe_url,omitempty"`
	ProbeIntervalS *int     `json:"probe_interval_s,omitempty"`
}

// validateGroupSettings 校验并规范化一个出站组的 settings（成员标签规范化、策略小写、空键去掉）。
func validateGroupSettings(tag string, raw json.RawMessage) (json.RawMessage, error) {
	var g groupSettings
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		return nil, fmt.Errorf("出站组 %s 的 settings 只认 members、strategy、probe_url、probe_interval_s", tag)
	}
	if len(g.Members) == 0 || len(g.Members) > maxGroupMembers {
		return nil, fmt.Errorf("出站组 %s 要有 1 到 %d 个成员", tag, maxGroupMembers)
	}
	seen := make(map[string]bool, len(g.Members))
	for i, m := range g.Members {
		m = canonicalRouteTag(m)
		switch {
		case m == "" || !tagLenOK(m):
			return nil, fmt.Errorf("出站组 %s 的第 %d 个成员不合法", tag, i+1)
		case m == "block":
			return nil, fmt.Errorf("出站组 %s 的成员不能是「拦截」", tag)
		case m == tag:
			return nil, fmt.Errorf("出站组 %s 不能把自己当成员", tag)
		case seen[m]:
			return nil, fmt.Errorf("出站组 %s 的成员 %s 重复", tag, m)
		}
		seen[m] = true
		g.Members[i] = m
	}
	g.Strategy = strings.ToLower(strings.TrimSpace(g.Strategy))
	if g.Strategy != "" && g.Strategy != "fallback" && g.Strategy != "hash" {
		return nil, fmt.Errorf("出站组 %s 的策略只能是 fallback（按顺序）或 hash（按用户固定）", tag)
	}
	g.ProbeURL = strings.TrimSpace(g.ProbeURL)
	if g.ProbeURL != "" && !groupProbeURLOK(g.ProbeURL) {
		return nil, fmt.Errorf("出站组 %s 的检查地址须是 http://主机[:端口]/路径（主机不能是 localhost，是 IP 时只能是公网地址），最长 %d 个字符", tag, maxGroupProbeURL)
	}
	if g.ProbeIntervalS != nil && (*g.ProbeIntervalS < minGroupProbeIntervalS || *g.ProbeIntervalS > maxGroupProbeIntervalS) {
		return nil, fmt.Errorf("出站组 %s 的检查间隔为 %d 到 %d 秒", tag, minGroupProbeIntervalS, maxGroupProbeIntervalS)
	}
	return json.Marshal(g)
}

// groupProbeURLOK 与节点端 parseProbeURL 同口径：只收 http，不带用户信息与片段，端口 1–65535，
// 主机是 IP 字面量时只收公网地址、主机名不能是 localhost / *.localhost（节点端照同一口径拒，面板放过去节点会把整份分流当坏配置）。
// 别的域名面板不解析（面板与节点看到的 DNS 不同）：direct 成员的检查在节点端按 core.DialPublic 的口径拨（只连公网、
// 不连本机），代理成员探的是代理那一侧的网络，设计之内（pdnd kernel/outbound_group.go 的 probeOnce）。
func groupProbeURLOK(raw string) bool {
	if len(raw) > maxGroupProbeURL {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !safehttp.IsPublicAddr(ip.Unmap()) {
		return false
	}
	// localhost、*.localhost 固定指向本机（RFC 6761）：代理成员把检查地址原样交给代理解析，到那里就是代理自己
	if host := strings.TrimSuffix(strings.ToLower(u.Hostname()), "."); host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.ParseUint(p, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	return true
}

// checkRoutingRefs 检查本次提交里规则与出站组引用的出站都存在；visible 与 checkRouteRefs 同义。
func checkRoutingRefs(in *RoutingInput, visible ...map[string]bool) error {
	if err := checkRouteRefs(in.Routes, visible...); err != nil {
		return err
	}
	return checkGroupRefs(in.Outbounds, visible...)
}

// checkGroupRefs 检查本次提交的出站组成员：本范围里的成员不能是组（组不嵌套），成员要在可见的出站里。
// 别的范围里同名出站是不是组、合并后谁覆盖谁，要到组装配置时才知道，由 docGroupState 兜住。
// memberProbe 记一个成员第一次出现在哪个组、那个组实际用的检查地址（effectiveProbeURL）。
type memberProbe struct{ group, url string }

// effectiveProbeURL 是组实际用的检查地址：留空即缺省地址，与节点端同口径。
func effectiveProbeURL(raw string) string {
	if raw == "" {
		return defaultGroupProbeURL
	}
	return raw
}

func checkGroupRefs(outbounds []RoutingOutbound, visible ...map[string]bool) error {
	isGroup := map[string]bool{}
	for _, o := range outbounds {
		if o.Type == outboundGroupType {
			isGroup[o.Tag] = true
		}
	}
	probeOf := map[string]memberProbe{}
	for _, o := range outbounds {
		if o.Type != outboundGroupType {
			continue
		}
		var g groupSettings
		if err := json.Unmarshal(o.Settings, &g); err != nil {
			return err // validateRoutingInput 已规范化过，不该到这里
		}
		for _, m := range g.Members {
			if prev, dup := probeOf[m]; dup && prev.url != effectiveProbeURL(g.ProbeURL) {
				return errs.Invalid(map[string]string{"outbounds": fmt.Sprintf("成员 %s 同时在出站组 %s 和 %s 里，两组的检查地址不同；节点上一个成员只用一个检查地址，请改成相同的", m, prev.group, o.Tag)})
			}
			probeOf[m] = memberProbe{group: o.Tag, url: effectiveProbeURL(g.ProbeURL)}
			if m == "direct" {
				continue
			}
			if isGroup[m] {
				return errs.Invalid(map[string]string{"outbounds": fmt.Sprintf("出站组 %s 的成员 %s 也是出站组，组不能嵌套", o.Tag, m)})
			}
			found := false
			for _, v := range visible {
				found = found || v[m]
			}
			if !found {
				return errs.Invalid(map[string]string{"outbounds": fmt.Sprintf("出站组 %s 的成员 %s 不存在", o.Tag, m)})
			}
		}
	}
	return nil
}

// docGroupState 报告配置文档里有没有出站组，以及合并后每个成员是不是都可用（存在、不是 block、不是组）。
// 文档是面板自己组装的，解析不了按没有组算。
func docGroupState(doc []byte) (uses, valid bool) {
	var probe struct {
		Outbounds []struct {
			Tag      string          `json:"tag"`
			Type     string          `json:"type"`
			Settings json.RawMessage `json:"settings"`
		} `json:"outbounds"`
	}
	if json.Unmarshal(doc, &probe) != nil {
		return false, true
	}
	plain := map[string]bool{"direct": true}
	for _, o := range probe.Outbounds {
		if o.Type != outboundGroupType && o.Type != "block" {
			plain[o.Tag] = true
		}
	}
	valid = true
	probeOf := map[string]string{}
	for _, o := range probe.Outbounds {
		if o.Type != outboundGroupType {
			continue
		}
		uses = true
		var g groupSettings
		if json.Unmarshal(o.Settings, &g) != nil || len(g.Members) == 0 {
			valid = false
			continue
		}
		for _, m := range g.Members {
			// 保存时只看得到本范围；不同范围的组合并后共用一个成员、检查地址又不同时，节点端只会用第一个，同样不下发
			if url, dup := probeOf[m]; !plain[m] || (dup && url != effectiveProbeURL(g.ProbeURL)) {
				valid = false
			}
			probeOf[m] = effectiveProbeURL(g.ProbeURL)
		}
	}
	return uses, valid
}
