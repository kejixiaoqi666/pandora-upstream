package service

// 链式组每个落地可勾选所选路由组里的规则（迁移 00182，2026-12-01 用户定「组内规则可勾选，我们组里每一个落地都可以配置路由来保证单独解锁成功」）：
// 成员存「关掉的规则键」，缺省全开；路由组后来新加的规则对各落地默认开。
// 规则键 = 出站名 + 规范化匹配条件（JSON 解码再编码，键排好序）的 sha256 前 16 位十六进制：
// 路由组整体保存时规则行会删了重建，键只看内容，内容不变键就不变；改了条件或出站，等于换了一条新规则（默认开）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// routeRuleKeyLen 是规则键的长度（十六进制字符数）。
const routeRuleKeyLen = 16

// maxRulesOff 是一个落地最多关掉的规则数（防超大请求，路由组的规则远少于此）。
const maxRulesOff = 500

// RouteRuleKey 算一条路由规则的键。matcher 解不开时按原文算（这种规则注入时本来就会失败）。
func RouteRuleKey(outboundTag string, matcher []byte) string {
	canon := matcher
	var v any
	if err := json.Unmarshal(matcher, &v); err == nil {
		if b, err := json.Marshal(v); err == nil {
			canon = b
		}
	}
	h := sha256.New()
	h.Write([]byte(outboundTag))
	h.Write([]byte{0})
	h.Write(canon)
	return hex.EncodeToString(h.Sum(nil))[:routeRuleKeyLen]
}

// splitRulesOff 把库里逗号分隔的规则键拆开；空串为空（非 nil）。
func splitRulesOff(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(s, ",")
}

// rulesOffSet 把逗号分隔的规则键变成集合。
func rulesOffSet(s string) map[string]bool {
	keys := splitRulesOff(s)
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out
}

func isRouteRuleKey(k string) bool {
	if len(k) != routeRuleKeyLen {
		return false
	}
	for _, c := range k {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// normalizeRulesOff 校验关掉的规则键：必须是所选路由组当前启用规则的键；去重、排序后拼成逗号分隔。
// groupID 为空（没选路由组）时只接受空列表。
func (s *Service) normalizeRulesOff(ctx context.Context, groupID *uuid.UUID, keys []string) (string, error) {
	if len(keys) == 0 {
		return "", nil
	}
	if groupID == nil {
		return "", inventoryInvalid("route_rules_off", "没选路由组，不能关规则")
	}
	if len(keys) > maxRulesOff {
		return "", inventoryInvalid("route_rules_off", "关掉的规则太多")
	}
	_, routes, err := s.repo.RouteGroupsEnabledRouting(ctx, []uuid.UUID{*groupID})
	if err != nil {
		return "", err
	}
	valid := make(map[string]bool, len(routes))
	for _, r := range routes {
		valid[RouteRuleKey(r.OutboundTag, []byte(r.Matcher))] = true
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if !isRouteRuleKey(k) || !valid[k] {
			return "", inventoryInvalid("route_rules_off", "规则已变化，请刷新后重新勾选")
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return strings.Join(out, ","), nil
}
