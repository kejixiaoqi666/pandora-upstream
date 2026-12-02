package service

// 出站绑定源 IP（升级计划批 3c）：出站 settings.send_through 是本机的一个 IP，direct 出站的 socket 绑在它上面，
// 代理类出站（socks / http / shadowsocks）连上游那一跳从它发出；多 IP 机器配合节点的监听 IP 做源进源出。
// 节点端报 send_through_v1 才认；旧节点端不认这个键会照常从默认 IP 出（不报错），所以与出站组同口径设门：
// 服务器全部在线机器都报了才下发用了它的节点，否则跳过并写原因（存储不变）。

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
)

// FeatureSendThrough 是节点端认出站 send_through 的能力名，与 pdnd `panel/types.go` 同值。
const FeatureSendThrough = "send_through_v1"

// sendThroughKey 是出站 settings 里的源 IP 键。
const sendThroughKey = "send_through"

// nodeSendThroughUnsupportedMsg 是服务器不支持出站源 IP 时给后台看的原因。
const nodeSendThroughUnsupportedMsg = "这台服务器的节点端版本不支持出站「源 IP」（要求服务器上所有在线机器都升级到支持它的版本）"

// normalizeSendThrough 校验并规范化出站 settings 里的 send_through：IP 字面量（IPv4 映射地址按 IPv4 写回），
// 不收通配、组播、带 zone；空串去掉这个键。拦截出站不连网，出站组只认自己的键，两者都不能带。
// 口径与节点端 outbound.SendThrough 一致，前端 outboundProxy.ts 的 sendThroughProblem 同口径。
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
	if !ok {
		return nil, fmt.Errorf("出站 %s 的源 IP 要填 IP 地址", tag)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		delete(m, sendThroughKey)
	} else {
		addr, err := netip.ParseAddr(text)
		if err != nil || addr.Zone() != "" {
			return nil, fmt.Errorf("出站 %s 的源 IP 要填本机的 IPv4 或 IPv6 地址", tag)
		}
		addr = addr.Unmap()
		if addr.IsUnspecified() || addr.IsMulticast() {
			return nil, fmt.Errorf("出站 %s 的源 IP 不能是通配或组播地址（不绑就留空）", tag)
		}
		m[sendThroughKey] = addr.String()
	}
	return json.Marshal(m)
}

// FeatureListenIP 是节点端认配置文档顶层 listen_ip 的能力名，与 pdnd `panel/types.go` 同值。
const FeatureListenIP = "listen_ip_v1"

// nodeListenIPUnsupportedMsg 是服务器不支持监听 IP 时给后台看的原因。
const nodeListenIPUnsupportedMsg = "这台服务器的节点端版本不支持「监听 IP」（要求服务器上所有在线机器都升级到支持它的版本）"

// docUsesListenIP 报告配置文档顶层有没有非空的 listen_ip（下发前设门用）。解析不了按没有算。
func docUsesListenIP(doc []byte) bool {
	var probe struct {
		ListenIP string `json:"listen_ip"`
	}
	return json.Unmarshal(doc, &probe) == nil && strings.TrimSpace(probe.ListenIP) != ""
}

// docUsesSendThrough 报告配置文档里有没有出站带了 send_through（下发前设门用）。解析不了按没有算。
func docUsesSendThrough(doc []byte) bool {
	var probe struct {
		Outbounds []struct {
			Settings map[string]json.RawMessage `json:"settings"`
		} `json:"outbounds"`
	}
	if json.Unmarshal(doc, &probe) != nil {
		return false
	}
	for _, o := range probe.Outbounds {
		if _, ok := o.Settings[sendThroughKey]; ok {
			return true
		}
	}
	return false
}
