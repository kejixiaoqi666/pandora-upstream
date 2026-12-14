package kernel

import (
	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/confnum"
)

// limiterSharer 由带按用户限速的适配器实现：NativeCore 装入站时把同一面板共用的
// 限速器交给它，用户同时连同一节点的多个入站也只有一个令牌桶（core/ratelimit.go）。
type limiterSharer interface {
	ShareLimiters(p *core.SpeedLimiters, nodeCapKbps int)
}

// tagScope 取入站 tag 的面板作用域：多面板时 tag 是 core.TagScopePrefix 的「8 位十六进制 + /」
// 前缀，单面板没有前缀（返回空串，同样共用一份）。不同面板的用户 ID 会重复，所以必须分开。
func tagScope(tag string) string {
	if len(tag) < 9 || tag[8] != '/' {
		return ""
	}
	for _, r := range tag[:8] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return ""
		}
	}
	return tag[:9]
}

// shareLimiters 把本面板作用域的共用限速器交给适配器；适配器没有限速能力时什么也不做。
func (c *NativeCore) shareLimiters(adapter Adapter, cfg *core.InboundConfig) {
	s, ok := adapter.(limiterSharer)
	if !ok {
		return
	}
	scope := tagScope(cfg.Tag)
	c.mu.Lock()
	if c.limiters == nil {
		c.limiters = make(map[string]*core.SpeedLimiters)
	}
	l := c.limiters[scope]
	if l == nil {
		l = &core.SpeedLimiters{}
		c.limiters[scope] = l
	}
	cap := nodeSpeedCapKbps(cfg)
	if cap > 0 {
		l = core.NewNodeSpeedLimiters(l, cap)
		c.limiters[nodePoolKey(cfg.Tag)] = l
	}
	c.mu.Unlock()
	s.ShareLimiters(l, cap)
}

// 面板键为空或十六进制前缀，节点键用完整标签另分区。
func nodePoolKey(tag string) string { return "node:" + tag }

// nodeSpeedCapKbps 取面板配置文档里的节点级限速 speed_limit_kbps（每用户上限，kbps）；
// 没给、不是 1 到 10000000 的整数都当不限（0），数字形态见 envelopeLimit。
func nodeSpeedCapKbps(cfg *core.InboundConfig) int {
	if cfg == nil {
		return 0
	}
	return envelopeLimit(cfg.Raw["speed_limit_kbps"], 10_000_000)
}

// envelopeLimit 读配置文档顶层的限速类整数（1 到 max），其余一律当不限（0）。
// gRPC 下发与冷启动读落盘缓存都按 UseNumber 解码，数字是 json.Number；装新配置失败、回滚重装的是
// activeConfig 快照（node/config_apply.go 的 cloneConfigMap 普通解码），数字是 float64；测试里是 int，都经 confnum 归一。面板只下发数字，字符串不认，免得把写错的配置当成生效。
func envelopeLimit(raw any, max int) int {
	if _, text := raw.(string); text {
		return 0
	}
	n, ok := confnum.Int(raw)
	if !ok || n < 1 || n > max {
		return 0
	}
	return n
}
