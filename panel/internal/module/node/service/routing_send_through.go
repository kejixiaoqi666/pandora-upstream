package service

// 出站绑定源 IP 与入站监听 IP。
// 出站 settings.send_through 是本机的一个 IP：direct 出站的 socket 绑在它上面，代理类出站（socks / http / shadowsocks）
// 连上游那一跳从它发出；配合入站的 listen_ip（protocol/listen_ip.go）在多 IP 机器上做到哪个 IP 进、哪个 IP 出。
// 节点端报 send_through_v1 / listen_ip_v1 才认。旧节点端对这两个键不报错，会照常从默认 IP 出、在全部地址上听，
// 管理员配的效果悄悄没了（fless、fraw 的严格入站则整份拒收 listen_ip），所以和出站组同样设门：服务器不是每台在线机器
// 都支持时跳过用了它们的节点并写原因（存储不变）。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/aegispanel/aegis/internal/module/node/protocol"
	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/google/uuid"
)

// 能力名，与 pdnd `panel/types.go` 同值。
const (
	FeatureSendThrough = "send_through_v1"
	FeatureListenIP    = "listen_ip_v1"
)

// sendThroughKey 是出站 settings 里的源 IP 键。
const sendThroughKey = "send_through"

const (
	nodeSendThroughUnsupportedMsg = "这台服务器的节点端版本不支持出站「源 IP」（要求服务器上所有在线机器都升级到支持它的版本）"
	nodeListenIPUnsupportedMsg    = "这台服务器的节点端版本不支持「监听 IP」（要求服务器上所有在线机器都升级到支持它的版本）"
)

// normalizeSendThrough 校验并规范化出站 settings 里的 send_through：IP 字面量（IPv4 映射地址按 IPv4 写回），
// 不收通配、组播、带 zone；空串或 null 去掉这个键。拦截出站不连网，出站组按成员出，两者都不能带。
// 口径与节点端 outbound.SendThrough 一致，前端 outboundProxy.ts 的 sendThroughProblem 同口径（三处各一张用例表）。
func normalizeSendThrough(tag, typ string, settings json.RawMessage) (json.RawMessage, error) {
	var m map[string]any
	if json.Unmarshal(settings, &m) != nil {
		return settings, nil // 形状由 settingsObject 把过，到这里只会是对象
	}
	raw, present := m[sendThroughKey]
	if !present {
		return settings, nil
	}
	if typ == "block" || typ == outboundGroupType {
		return nil, fmt.Errorf("出站 %s 不能设源 IP（拦截不连网，出站组按成员的源 IP 出）", tag)
	}
	text, ok := raw.(string)
	if raw != nil && !ok {
		return nil, fmt.Errorf("出站 %s 的源 IP 要填 IP 地址", tag)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		delete(m, sendThroughKey)
		return json.Marshal(m)
	}
	addr, err := netip.ParseAddr(text)
	if err != nil || addr.Zone() != "" {
		return nil, fmt.Errorf("出站 %s 的源 IP 要填本机的 IPv4 或 IPv6 地址", tag)
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() || addr.IsMulticast() {
		return nil, fmt.Errorf("出站 %s 的源 IP 不能是通配或组播地址（不绑就留空）", tag)
	}
	if addr.Is6() && addr.IsLinkLocalUnicast() {
		return nil, fmt.Errorf("出站 %s 的源 IP 不能是 IPv6 链路本地地址（fe80::/10，不带网卡名绑不上）", tag)
	}
	m[sendThroughKey] = addr.String()
	return json.Marshal(m)
}

// docUsesListenIP 报告配置文档顶层有没有非空的 listen_ip。文档是面板自己组装的，解析不了按没有算。
func docUsesListenIP(doc []byte) bool {
	var probe map[string]json.RawMessage
	if json.Unmarshal(doc, &probe) != nil {
		return false
	}
	var ip string
	return json.Unmarshal(probe[protocol.ListenIPKey], &ip) == nil && strings.TrimSpace(ip) != ""
}

// docUsesSendThrough 报告配置文档里有没有「用得到」的出站带了 send_through（存储时空值已去掉键）：被规则、final 引用的，
// 以及被引用的出站组的成员。没人引用的出站带了源 IP 不算：旧节点端照样建它、不认这个键，但没有流量走它，
// 不然一个闲置的全局出站就让所有没升级服务器上的节点都被跳过。面板能存的出站类型（routingOutboundTypes）都不严格解析 settings。
func docUsesSendThrough(doc []byte) bool {
	var probe struct {
		Outbounds []struct {
			Tag      string                     `json:"tag"`
			Type     string                     `json:"type"`
			Settings map[string]json.RawMessage `json:"settings"`
		} `json:"outbounds"`
		Routes []struct {
			Outbound string `json:"outbound"`
		} `json:"routes"`
		Final string `json:"final"`
	}
	if json.Unmarshal(doc, &probe) != nil {
		return false
	}
	used := map[string]bool{probe.Final: true}
	for _, r := range probe.Routes {
		used[r.Outbound] = true
	}
	for _, o := range probe.Outbounds {
		if o.Type != outboundGroupType || !used[o.Tag] {
			continue
		}
		var members []string
		if json.Unmarshal(o.Settings["members"], &members) == nil {
			for _, m := range members {
				used[m] = true
			}
		}
	}
	for _, o := range probe.Outbounds {
		if _, ok := o.Settings[sendThroughKey]; ok && used[o.Tag] {
			return true
		}
	}
	return false
}

// dropFeatureSkipped 去掉下发时会被 docFeatureProblem 跳过的候选节点（节点端不起这个入站），与三协议门一样不进订阅。
// app_protocol 的嗅探门也在 docFeatureProblem 里，看的是合并后的分流（下面的 doc）。
// 判断直接调下发门同一个 docFeatureProblem：组与源 IP 看合并后的分流（节点私有、各组、全局三层，对全部候选节点批量读一次
// nodeRoutingLayers，按下发同一份写法 routingDocPart 组装），监听 IP 看节点自己的协议配置。组成员不可用（合并后成员被删、
// 几个范围给同一成员配了不同检查地址）与能力无关，所以不能只读缺能力的服务器上的节点。
// 规则集（geoip / geosite）的能力门在下发时由 applyRuleSets 在改写之前判（withRuleSets），这里用同一个 routesUseRuleSets；
// 只拿掉「不支持」的，规则集数据还没备好的（暂缓下发）节点照旧跑现有配置，留在订阅里，所以不取规则集数据。
// 不现算整份配置文档（serverConfigsWithSkips 还要读 ECH、自签证书、派生密钥，那些出错不该连累订阅）；订阅本身有短缓存。
func (s *Service) dropFeatureSkipped(ctx context.Context, rows []repo.DeliveryNodeRow) ([]repo.DeliveryNodeRow, error) {
	if len(rows) == 0 {
		return rows, nil
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	layers, _, err := s.nodeRoutingLayers(ctx, ids)
	if err != nil {
		return nil, err
	}
	skip := make(map[uuid.UUID]bool, len(rows))
	for _, r := range rows {
		part, err := routingDocPart(r.ID, layers[r.ID])
		if err != nil {
			return nil, err
		}
		doc, err := json.Marshal(part)
		if err != nil {
			return nil, err
		}
		routes, _ := part["routes"].([]any)
		skip[r.ID] = s.docFeatureProblem(r.ServerID, doc) != "" || s.docFeatureProblem(r.ServerID, []byte(r.ProtocolConfig)) != "" ||
			(routesUseRuleSets(routes) && !s.featureSupported(r.ServerID, FeatureRuleSets))
	}
	return slices.DeleteFunc(rows, func(r repo.DeliveryNodeRow) bool { return skip[r.ID] }), nil
}

// docFeatureProblem 是下发前对出站组、源 IP、监听 IP、app_protocol（sniff_gate.go）的门：文档用了服务器不是每台在线机器都支持的功能，
// 或合并后的出站组成员不可用，返回给后台看的原因；能发回空串。
func (s *Service) docFeatureProblem(serverID uuid.UUID, doc []byte) string {
	if uses, valid := docGroupState(doc); uses {
		if !valid {
			return nodeGroupInvalidMsg
		}
		if !s.featureSupported(serverID, FeatureOutboundGroup) {
			return nodeGroupUnsupportedMsg
		}
	}
	if docUsesSendThrough(doc) && !s.featureSupported(serverID, FeatureSendThrough) {
		return nodeSendThroughUnsupportedMsg
	}
	if docUsesListenIP(doc) && !s.featureSupported(serverID, FeatureListenIP) {
		return nodeListenIPUnsupportedMsg
	}
	if docUsesAppProtocol(doc) && !s.featureSupported(serverID, FeatureSniff) {
		return nodeSniffUnsupportedMsg
	}
	return ""
}
