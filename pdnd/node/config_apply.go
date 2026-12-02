package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/confnum"
	"github.com/aegispanel/nodeagent/panel"
)

// applyRetryMax 是装失败重试的退避上限。
const applyRetryMax = 5 * time.Minute

// applyRetryDelay 是第 attempts 次装失败之后、下一次重试之前的等待：1、2、4 分钟，
// 之后封顶 5 分钟，各带 ±10% 抖动。只用于「旧配置仍在服务」：这时每次重试都可能
// 重建入站、断一次在线连接，不能频繁试；节点已停时没有可保的东西，按 stoppedRetryInterval 试。
func applyRetryDelay(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	d := applyRetryMax
	if attempts <= 3 {
		d = time.Minute << (attempts - 1)
	}
	return panel.Jitter(d)
}

// registerInboundOwner 告诉内核这个入站属于哪台服务器的哪个节点。
// 只影响端口冲突时能不能写出对方节点 id：同一台服务器（同一 scope）的节点之间才写，
// 别的一律「本机其他服务」。
func (n *Node) registerInboundOwner() {
	n.kernel.SetInboundOwner(n.tag, n.scope, n.id)
}

// applyConfig 装一份配置并记下结果：失败原因留给心跳上报，成功即清空。
// 证书没到（acme）不碰内核，旧配置（若有）继续服务，走坏版本台账。
// 主循环按 ServerConfig 的顺序逐个装，同机端口天然先到先得，不用另外排队。
func (n *Node) applyConfig(cfg map[string]any, nodeType string) error {
	if err := n.certPrecheck(cfg); err != nil {
		n.lastApplyErr = err
		return err
	}
	err := n.applyConfigOnce(cfg, nodeType)
	n.lastApplyErr = err
	if err == nil {
		n.fileCertNotAfter = fileCertNotAfter(cfg)
	}
	return err
}

func (n *Node) applyConfigOnce(cfg map[string]any, nodeType string) error {
	snapshot, err := cloneConfigMap(cfg)
	if err != nil {
		return fmt.Errorf("snapshot config: %w", err)
	}
	previous := n.activeConfig
	previousType := n.nodeType
	n.hotRouting = false
	previousUsers := make([]core.User, 0, len(n.known))
	for _, user := range n.known {
		previousUsers = append(previousUsers, user)
	}
	nextChain, err := parseChain(cfg)
	if err != nil {
		return err
	}
	previousChain := n.chain

	// 只有分流（outbounds、routes、final）变了、入站本身的参数一个字没变：只热换分流，不重建入站，
	// 在线连接不断、用户表不动。Build 在换之前整份校验，分流被拒时旧分流原样保留。
	if n.started && previous != nil && previousType == strings.TrimSpace(nodeType) && routingOnlyChange(previous, snapshot) {
		routing, err := parseRouting(cfg, n.ruleSets)
		if err != nil {
			return err
		}
		if err := n.kernel.SetRouting(n.tag, routing); err != nil {
			return err
		}
		// 链式成员有增减：只增删别名账号，本人与在线连接不动
		if err := n.switchChain(nextChain, previousUsers); err != nil {
			return err
		}
		n.activeConfig = snapshot
		n.hotRouting = true
		return nil
	}

	prepared := n.prepareInstallUsers()
	n.chain = nextChain
	if err := n.installConfig(cfg, nodeType, prepared); err != nil {
		n.chain = previousChain
		var applyErr *core.ConfigApplyError
		if errors.As(err, &applyErr) && applyErr.PreviousPreserved {
			if len(previousUsers) > 0 {
				if restoreErr := n.kernel.AddUsers(n.tag, n.chain.expand(previousUsers)); restoreErr != nil {
					n.markInboundLost()
					return errors.Join(err, fmt.Errorf("restore previous users: %w", restoreErr))
				}
			}
			return err
		}
		if previous == nil {
			return err
		}
		if restoreErr := n.installConfig(previous, previousType, nil); restoreErr != nil {
			n.markInboundLost()
			return errors.Join(err, fmt.Errorf("restore previous config: %w", restoreErr))
		}
		if len(previousUsers) > 0 {
			if restoreErr := n.kernel.AddUsers(n.tag, n.chain.expand(previousUsers)); restoreErr != nil {
				n.markInboundLost()
				return errors.Join(err, fmt.Errorf("restore previous users: %w", restoreErr))
			}
		}
		// 旧入站已装回、正在服务。节点此前可能因回滚失败被标成已停：不在这里
		// 恢复 started，名单就一直不装，下一次重试还会把同一份坏配置当成「节点
		// 已停」再重建两次入站。用户镜像若已作废，面板收到 resync 回执会发全量。
		n.started = true
		n.log.Warn("新配置应用失败，已恢复上一版本", "err", err)
		return err
	}

	n.activeConfig = snapshot
	n.nodeType = strings.TrimSpace(nodeType)
	// 入站重建会丢掉内核里的用户表：本地镜像对齐到随入站一起装的那份名单。
	n.adoptInstalledUsers(prepared)
	n.started = true
	return nil
}

// installConfig 装入站。prepared 为 nil 只出现在回滚装回旧配置时，旧名单由 applyConfigOnce 随后补回。
func (n *Node) installConfig(cfg map[string]any, nodeType string, prepared *preparedUsers) error {
	protocol := strings.TrimSpace(nodeType)
	if protocol == "" {
		return errors.New("面板没给 node_type")
	}
	port := intFrom(cfg, "server_port")
	if port <= 0 || port > 65535 {
		return errInvalidPort(port)
	}

	listen, err := listenIPFrom(cfg)
	if err != nil {
		return err
	}
	inbound := &core.InboundConfig{
		Tag:      n.tag,
		Listen:   listen,
		Protocol: protocol,
		Port:     port,
		Raw:      cfg,
	}
	routing, err := parseRouting(cfg, n.ruleSets)
	if err != nil {
		return err
	}
	n.registerInboundOwner()
	if prepared != nil {
		if err := n.kernel.ApplyInboundWithUsers(inbound, routing, n.chain.expand(prepared.users)); err != nil {
			if !isUsersPreloadError(err) {
				return err
			}
			// 入站已起、名单没装上：作废镜像，面板收到 resync 回执会发全量。
			n.log.Warn("入站已就绪，随入站一起装的用户名单失败，等面板发全量", "err", err)
			prepared.failed = true
		}
	} else if err := n.kernel.ApplyInbound(inbound, routing); err != nil {
		return err
	}
	return nil
}

func cloneConfigMap(cfg map[string]any) (map[string]any, error) {
	body, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// parseRouting 从面板下发的配置里取出出站与分流。
//
// 面板不下发这两个键时返回 nil，表示「这个节点没配分流」，
// 与「配了一份空的」不同：前者保持默认直出，后者会清掉已有规则。
func parseRouting(cfg map[string]any, sets *ruleSetStore) (*core.Routing, error) {
	outsRaw, outsPresent := cfg["outbounds"]
	routesRaw, routesPresent := cfg["routes"]
	_, finalPresent := cfg["final"]
	if !outsPresent && !routesPresent && !finalPresent {
		return nil, nil
	}
	var outs, routes []any
	if outsPresent {
		var ok bool
		outs, ok = outsRaw.([]any)
		if !ok {
			return nil, fmt.Errorf("outbounds 必须是数组")
		}
	}
	if routesPresent {
		var ok bool
		routes, ok = routesRaw.([]any)
		if !ok {
			return nil, fmt.Errorf("routes 必须是数组")
		}
	}

	r := &core.Routing{}
	ruleSets, err := parseRuleSets(cfg, sets)
	if err != nil {
		return nil, err
	}
	r.RuleSets = ruleSets
	if finalValue, present := cfg["final"]; present {
		final, ok := finalValue.(string)
		if !ok {
			return nil, fmt.Errorf("final 必须是字符串")
		}
		r.Final = strings.TrimSpace(final)
	}
	for index, item := range outs {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("outbounds[%d] 必须是对象", index)
		}
		o := core.Outbound{}
		var okTag, okType bool
		o.Tag, okTag = m["tag"].(string)
		o.Type, okType = m["type"].(string)
		if !okTag || strings.TrimSpace(o.Tag) == "" || !okType || strings.TrimSpace(o.Type) == "" {
			return nil, fmt.Errorf("outbounds[%d] 缺少 tag/type", index)
		}
		if rawSettings, present := m["settings"]; present {
			var okSettings bool
			o.Settings, okSettings = rawSettings.(map[string]any)
			if !okSettings {
				return nil, fmt.Errorf("outbounds[%d].settings 必须是对象", index)
			}
		}
		r.Outbounds = append(r.Outbounds, o)
	}
	for index, item := range routes {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("routes[%d] 必须是对象", index)
		}
		rt := core.Route{}
		var okOutbound bool
		rt.OutboundTag, okOutbound = m["outbound"].(string)
		if !okOutbound || strings.TrimSpace(rt.OutboundTag) == "" {
			return nil, fmt.Errorf("routes[%d] 缺少 outbound", index)
		}
		if rawMatcher, present := m["matcher"]; present {
			var okMatcher bool
			rt.Matcher, okMatcher = rawMatcher.(map[string]any)
			if !okMatcher {
				return nil, fmt.Errorf("routes[%d].matcher 必须是对象", index)
			}
		}
		// audit 是审计编号（批 1e）：面板给审计规则带上，旧节点不认这个键、直接忽略（只是不计数）。
		if rawAudit, present := m["audit"]; present {
			id, okAudit := confnum.Int64(rawAudit)
			if !okAudit || id <= 0 {
				return nil, fmt.Errorf("routes[%d].audit 必须是正整数", index)
			}
			rt.Audit = id
		}
		r.Routes = append(r.Routes, rt)
	}
	if len(r.Outbounds) == 0 && len(r.Routes) == 0 {
		return r, nil
	}
	return r, nil
}

func errInvalidPort(port int) error {
	return fmt.Errorf("面板下发的 server_port 非法: %d", port)
}

// listenIPFrom 读入站监听地址 listen_ip（批 3c）：IP 字面量，不收组播与带 zone 的地址；
// 不给、空串或 0.0.0.0 / :: 都是全部地址（返回空串）。
func listenIPFrom(cfg map[string]any) (string, error) {
	raw, present := cfg["listen_ip"]
	if !present || raw == nil {
		return "", nil
	}
	text, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("listen_ip 必须是字符串")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil
	}
	addr, err := netip.ParseAddr(text)
	if err != nil || addr.Zone() != "" || addr.IsMulticast() {
		return "", fmt.Errorf("listen_ip 不是可用的 IP 地址: %q", text)
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() {
		return "", nil
	}
	return addr.String(), nil
}

func intFrom(m map[string]any, key string) int {
	n, _ := confnum.Int(m[key])
	return n
}

// routingKeys 是配置里只属于分流的键（parseRouting 读的这些与链式组）；其余键都属于入站本身。
var routingKeys = map[string]bool{"outbounds": true, "routes": true, "final": true, "chain": true, "rule_sets": true}

// routingOnlyChange 报告 next 与 prev 是不是只在分流上不同。两份都是 cloneConfigMap 的结果（同一种数字类型），
// 去掉分流键后按 JSON 规范序列化（键有序）比较。
func routingOnlyChange(prev, next map[string]any) bool {
	a, errA := inboundPart(prev)
	b, errB := inboundPart(next)
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

func inboundPart(cfg map[string]any) ([]byte, error) {
	m := make(map[string]any, len(cfg))
	for k, v := range cfg {
		if !routingKeys[k] {
			m[k] = v
		}
	}
	return json.Marshal(m)
}
