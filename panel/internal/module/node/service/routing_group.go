package service

// 出站组（升级计划批 3a）：type=group 的出站不自己连网，在成员（同一份配置里的普通出站或内建 direct）里按策略选一个，
// 成员坏了自动换下一个。节点端报了 outbound_group_v1 才认这种类型；旧节点端见到会把整份分流当坏配置，
// 所以与规则集同口径：服务器全部在线机器都报了才下发用了组的节点，否则跳过并写原因（存储不变）。
// 组的成员按标签引用，合并（节点私有 → 各组 → 全局）后才能确定成员是不是普通出站，下发前再查一遍。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// FeatureOutboundGroup 是节点端能跑出站组的能力名，与 pdnd `panel/types.go` 同值。
const FeatureOutboundGroup = "outbound_group_v1"

const (
	outboundGroupType      = "group"
	maxGroupMembers        = 16
	maxGroupProbeURL       = 256
	minGroupProbeIntervalS = 5
	maxGroupProbeIntervalS = 600
)

// nodeGroupUnsupportedMsg 是服务器不支持出站组时给后台看的原因。
const nodeGroupUnsupportedMsg = "这台服务器的节点端版本不支持出站组（要求服务器上所有在线机器都升级到支持出站组的版本）"

// nodeGroupInvalidMsg 是合并后出站组的成员不可用（不存在、是 block 或又是一个组）时给后台看的原因。
const nodeGroupInvalidMsg = "这个节点生效的出站组里有成员不可用（出站不存在、是「拦截」或本身也是出站组），修好前不下发"

// groupSettings 是出站组 settings 里节点端认的全部键；多余的键拒收，避免写了以为生效。
type groupSettings struct {
	Members        []string `json:"members"`
	Strategy       string   `json:"strategy,omitempty"`
	ProbeURL       string   `json:"probe_url,omitempty"`
	ProbeIntervalS *int     `json:"probe_interval_s,omitempty"`
}

// validateGroupSettings 校验并规范化一个出站组的 settings；返回规范化后的 settings 与成员（成员标签已规范化）。
func validateGroupSettings(tag string, raw json.RawMessage) (json.RawMessage, []string, error) {
	var g groupSettings
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		return nil, nil, fmt.Errorf("出站组 %s 的 settings 只认 members、strategy、probe_url、probe_interval_s", tag)
	}
	if len(g.Members) == 0 || len(g.Members) > maxGroupMembers {
		return nil, nil, fmt.Errorf("出站组 %s 要有 1 到 %d 个成员", tag, maxGroupMembers)
	}
	seen := make(map[string]bool, len(g.Members))
	for i, m := range g.Members {
		m = canonicalRouteTag(m)
		switch {
		case m == "" || !tagLenOK(m):
			return nil, nil, fmt.Errorf("出站组 %s 的第 %d 个成员不合法", tag, i+1)
		case m == "block":
			return nil, nil, fmt.Errorf("出站组 %s 的成员不能是「拦截」", tag)
		case m == tag:
			return nil, nil, fmt.Errorf("出站组 %s 不能把自己当成员", tag)
		case seen[m]:
			return nil, nil, fmt.Errorf("出站组 %s 的成员 %s 重复", tag, m)
		}
		seen[m] = true
		g.Members[i] = m
	}
	g.Strategy = strings.ToLower(strings.TrimSpace(g.Strategy))
	if g.Strategy != "" && g.Strategy != "fallback" && g.Strategy != "hash" {
		return nil, nil, fmt.Errorf("出站组 %s 的策略只能是 fallback（按顺序）或 hash（按用户固定）", tag)
	}
	g.ProbeURL = strings.TrimSpace(g.ProbeURL)
	if g.ProbeURL != "" && !groupProbeURLOK(g.ProbeURL) {
		return nil, nil, fmt.Errorf("出站组 %s 的检查地址须是 http://主机[:端口]/路径，最长 %d 个字符", tag, maxGroupProbeURL)
	}
	if g.ProbeIntervalS != nil && (*g.ProbeIntervalS < minGroupProbeIntervalS || *g.ProbeIntervalS > maxGroupProbeIntervalS) {
		return nil, nil, fmt.Errorf("出站组 %s 的检查间隔为 %d 到 %d 秒", tag, minGroupProbeIntervalS, maxGroupProbeIntervalS)
	}
	out, err := json.Marshal(g)
	if err != nil {
		return nil, nil, err
	}
	return out, g.Members, nil
}

// groupProbeURLOK 与节点端 parseProbeURL 同口径：只收 http，不带用户信息，端口 1–65535。
func groupProbeURLOK(raw string) bool {
	if len(raw) > maxGroupProbeURL {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.ParseUint(p, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	return true
}

// checkRoutingRefs 检查本次提交里规则与出站组引用的出站都存在；visible 与 checkRouteRefs 同义（第一个通常是本次提交的标签）。
func checkRoutingRefs(in *RoutingInput, visible ...map[string]bool) error {
	if err := checkRouteRefs(in.Routes, visible...); err != nil {
		return err
	}
	return checkGroupRefs(in.Outbounds, visible...)
}

// checkGroupRefs 检查本次提交的出站组成员：本范围里的成员不能是组（组不能嵌套），成员要在可见的出站里。
// 别的范围里同名出站是不是组，要合并后才知道，由下发前的 docGroupState 兜住。
func checkGroupRefs(outbounds []RoutingOutbound, visible ...map[string]bool) error {
	isGroup := map[string]bool{}
	for _, o := range outbounds {
		if o.Type == outboundGroupType {
			isGroup[o.Tag] = true
		}
	}
	for _, o := range outbounds {
		if o.Type != outboundGroupType {
			continue
		}
		var g groupSettings
		if err := json.Unmarshal(o.Settings, &g); err != nil {
			return err // validateRoutingInput 已规范化过，不该到这里
		}
		if err := checkGroupMembers(o.Tag, g.Members, isGroup, visible); err != nil {
			return err
		}
	}
	return nil
}

func checkGroupMembers(tag string, members []string, isGroup map[string]bool, visible []map[string]bool) error {
	for _, m := range members {
		if m == "direct" {
			continue
		}
		if isGroup[m] {
			return errs.Invalid(map[string]string{"outbounds": fmt.Sprintf("出站组 %s 的成员 %s 也是出站组，组不能嵌套", tag, m)})
		}
		found := false
		for _, v := range visible {
			found = found || (v != nil && v[m])
		}
		if !found {
			return errs.Invalid(map[string]string{"outbounds": fmt.Sprintf("出站组 %s 的成员 %s 不存在", tag, m)})
		}
	}
	return nil
}

// docGroupState 报告配置文档里有没有出站组，以及合并后每个成员是不是都可用（存在、不是 block、不是组）。
// 解析不了按没有组算（文档是面板自己组装的）。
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
	for _, o := range probe.Outbounds {
		if o.Type != outboundGroupType {
			continue
		}
		uses = true
		var g struct {
			Members []string `json:"members"`
		}
		if json.Unmarshal(o.Settings, &g) != nil || len(g.Members) == 0 {
			valid = false
			continue
		}
		for _, m := range g.Members {
			if !plain[m] {
				valid = false
			}
		}
	}
	return uses, valid
}
