package service

// 订阅节点地址替换映射（settings 键 subscription.host_rewrites）：像「查找替换」一样，
// 把某个入口地址（域名或 IP）在指定客户端格式的订阅里换成另一个地址。只换节点的 server，不动规则、分组与 SNI。

import (
	"net/netip"
	"regexp"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	keySubscriptionHostRewrites = "subscription.host_rewrites" // []HostRewrite，缺省空

	// MaxHostRewrites 是替换映射条数上限。
	MaxHostRewrites       = 100
	maxHostRewriteNoteLen = 100
)

// HostRewriteFormats 是替换映射可选的订阅格式，与 subscription/render 的 Format 取值一致（改那边时同步）。
var HostRewriteFormats = []string{
	"clash", "clash-premium", "stash", "singbox", "uri", "shadowrocket",
	"loon", "surfboard", "sip008", "surge", "quantumultx",
}

var hostRewriteHostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// HostRewrite 是一条替换：Formats 里任一格式的订阅，节点地址等于 Find 时换成 Replace。
type HostRewrite struct {
	Find    string   `json:"find"`
	Replace string   `json:"replace"`
	Formats []string `json:"formats"`
	Enabled bool     `json:"enabled"`
	Note    string   `json:"note"`
}

// hostRewriteHost 校验并规范一个地址：IPv4、IPv6 字面量或至少两段的域名（转小写）。
func hostRewriteHost(field, raw string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(raw))
	if a, err := netip.ParseAddr(h); err == nil {
		if a.Zone() != "" {
			return "", errs.Invalid(map[string]string{field: "地址不能带区域标识"})
		}
		return a.Unmap().String(), nil
	}
	if len(h) > 253 || !hostRewriteHostRe.MatchString(h) {
		return "", errs.Invalid(map[string]string{field: "要写成 IP 地址或 a.example.com 这样的域名，不带协议和端口"})
	}
	return h, nil
}

// normalizeHostRewrites 校验整张表并规范化（地址转小写、格式去重）；同一地址同一格式只能有一条启用的规则。
func normalizeHostRewrites(in []HostRewrite) ([]HostRewrite, error) {
	if len(in) > MaxHostRewrites {
		return nil, errs.Invalid(map[string]string{"host_rewrites": "替换映射最多 100 条"})
	}
	allowed := make(map[string]bool, len(HostRewriteFormats))
	for _, f := range HostRewriteFormats {
		allowed[f] = true
	}
	out := make([]HostRewrite, 0, len(in))
	used := map[string]bool{}
	for _, r := range in {
		find, err := hostRewriteHost("host_rewrites", r.Find)
		if err != nil {
			return nil, err
		}
		repl, err := hostRewriteHost("host_rewrites", r.Replace)
		if err != nil {
			return nil, err
		}
		if find == repl {
			return nil, errs.Invalid(map[string]string{"host_rewrites": "查找和替换成的地址不能相同：" + find})
		}
		note := strings.TrimSpace(r.Note)
		if len([]rune(note)) > maxHostRewriteNoteLen {
			return nil, errs.Invalid(map[string]string{"host_rewrites": "备注最多 100 个字"})
		}
		if len(r.Formats) == 0 {
			return nil, errs.Invalid(map[string]string{"host_rewrites": "每条替换至少选一种客户端：" + find})
		}
		seen := map[string]bool{}
		formats := make([]string, 0, len(r.Formats))
		for _, f := range r.Formats {
			if !allowed[f] {
				return nil, errs.Invalid(map[string]string{"host_rewrites": "不认识的客户端格式：" + f})
			}
			if seen[f] {
				continue
			}
			seen[f] = true
			formats = append(formats, f)
			if r.Enabled {
				key := find + "|" + f
				if used[key] {
					return nil, errs.Invalid(map[string]string{"host_rewrites": "同一个地址在同一种客户端上只能有一条启用的替换：" + find})
				}
				used[key] = true
			}
		}
		out = append(out, HostRewrite{Find: find, Replace: repl, Formats: formats, Enabled: r.Enabled, Note: note})
	}
	return out, nil
}
